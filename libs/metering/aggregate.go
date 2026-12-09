package metering

import (
	"cmp"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	meteringv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/metering/v1"
)

// usageKey identifies one object's usage of one metric in a batch.
type usageKey struct {
	metric     meteringv1.Metric
	branchID   string
	endpointID string
	timeline   string
}

// usage accumulates an incremental metric.
type usage struct {
	start, end time.Time
	value      float64
}

// gaugeKey is one timeline's raw pageserver metric.
type gaugeKey struct {
	timeline string
	metric   string
}

// Aggregate turns samples into usage events per project, in a stable
// order: incremental metrics summed per endpoint, storage gauges per
// timeline (the latest sample of each). Samples of metrics it does not
// know are skipped.
func Aggregate(samples []core.UsageSample) map[string][]*meteringv1.UsageEvent {
	type project struct {
		incremental map[usageKey]*usage
		gauges      map[gaugeKey]core.UsageSample
	}
	projects := map[string]*project{}
	for _, s := range samples {
		p := projects[s.ProjectID]
		if p == nil {
			p = &project{incremental: map[usageKey]*usage{}, gauges: map[gaugeKey]core.UsageSample{}}
			projects[s.ProjectID] = p
		}
		var metric meteringv1.Metric
		value := float64(s.Value)
		switch s.Metric {
		case core.MetricEffectiveComputeSeconds:
			metric, value = meteringv1.Metric_METRIC_COMPUTE_CU_SECONDS, value/computeplan.VCPUsPerCU
		case core.MetricProxyIOBytes:
			metric = meteringv1.Metric_METRIC_DATA_TRANSFER_BYTES
		case core.MetricTimelineLogicalSize, core.MetricWrittenSizeSinceParent, core.MetricPitrHistorySinceParent:
			if s.Timeline.IsZero() {
				continue
			}
			k := gaugeKey{timeline: s.Timeline.String(), metric: s.Metric}
			if prev, ok := p.gauges[k]; !ok || s.At.After(prev.At) || (s.At.Equal(prev.At) && s.ID > prev.ID) {
				p.gauges[k] = s
			}
			continue
		default:
			continue
		}
		if !s.Incremental() {
			continue
		}
		k := usageKey{metric: metric, branchID: s.BranchID, endpointID: s.EndpointID}
		u := p.incremental[k]
		if u == nil {
			u = &usage{start: s.StartTime, end: s.At}
			p.incremental[k] = u
		}
		u.start, u.end = minTime(u.start, s.StartTime), maxTime(u.end, s.At)
		u.value += value
	}

	out := make(map[string][]*meteringv1.UsageEvent, len(projects))
	for id, p := range projects {
		var events []*meteringv1.UsageEvent
		for k, u := range p.incremental {
			events = append(events, newEvent(k, u.start, u.end, u.value))
		}
		events = append(events, storageEvents(p.gauges)...)
		if len(events) == 0 {
			continue
		}
		slices.SortFunc(events, compareEvents)
		out[id] = events
	}
	return out
}

// storageEvents derives the storage metrics of each timeline: history from
// pitr_history_size_since_parent; root storage from the logical size of a
// root timeline; child storage as min(written since parent, logical size),
// or the written size alone while the pageserver has not computed the
// logical size.
func storageEvents(gauges map[gaugeKey]core.UsageSample) []*meteringv1.UsageEvent {
	var events []*meteringv1.UsageEvent
	timelines := map[string]bool{}
	for k := range gauges {
		timelines[k.timeline] = true
	}
	for tl := range timelines {
		logical, hasLogical := gauges[gaugeKey{tl, core.MetricTimelineLogicalSize}]
		written, hasWritten := gauges[gaugeKey{tl, core.MetricWrittenSizeSinceParent}]
		if h, ok := gauges[gaugeKey{tl, core.MetricPitrHistorySinceParent}]; ok {
			events = append(events, gauge(meteringv1.Metric_METRIC_HISTORY_BYTES, h, float64(h.Value)))
		}
		switch {
		case hasLogical && logical.Root:
			events = append(events, gauge(meteringv1.Metric_METRIC_ROOT_STORAGE_BYTES, logical, float64(logical.Value)))
		case hasWritten && written.Root:
			// A root timeline's written size is its whole size; use it only
			// when the logical size is missing.
			events = append(events, gauge(meteringv1.Metric_METRIC_ROOT_STORAGE_BYTES, written, float64(written.Value)))
		case hasWritten && hasLogical:
			at := written
			if logical.At.After(written.At) {
				at = logical
			}
			events = append(events, gauge(meteringv1.Metric_METRIC_CHILD_STORAGE_BYTES, at, float64(min(written.Value, logical.Value))))
		case hasWritten:
			events = append(events, gauge(meteringv1.Metric_METRIC_CHILD_STORAGE_BYTES, written, float64(written.Value)))
		}
	}
	return events
}

// AddSnapshotStorage appends to each project's events a
// SNAPSHOT_STORAGE_BYTES gauge at time at for each of its snapshots in
// sizes, keeping the order of Aggregate. Projects without events get none:
// snapshot storage rides along in the batches a project gets anyway.
func AddSnapshotStorage(perProject map[string][]*meteringv1.UsageEvent, sizes []core.SnapshotSize, at time.Time) {
	touched := map[string]bool{}
	for _, sz := range sizes {
		events, ok := perProject[sz.ProjectID]
		if !ok {
			continue
		}
		e := newEvent(usageKey{metric: meteringv1.Metric_METRIC_SNAPSHOT_STORAGE_BYTES, timeline: sz.TimelineID.String()},
			time.Time{}, at, float64(sz.Bytes))
		e.SetSnapshotId(sz.SnapshotID)
		perProject[sz.ProjectID] = append(events, e)
		touched[sz.ProjectID] = true
	}
	for id := range touched {
		slices.SortFunc(perProject[id], compareEvents)
	}
}

func gauge(metric meteringv1.Metric, s core.UsageSample, value float64) *meteringv1.UsageEvent {
	return newEvent(usageKey{metric: metric, branchID: s.BranchID, timeline: s.Timeline.String()}, time.Time{}, s.At, value)
}

func newEvent(k usageKey, start, end time.Time, value float64) *meteringv1.UsageEvent {
	e := &meteringv1.UsageEvent{}
	e.SetMetric(k.metric)
	// Unset rather than empty, so protobuf JSON leaves them out.
	if k.branchID != "" {
		e.SetBranchId(k.branchID)
	}
	if k.endpointID != "" {
		e.SetEndpointId(k.endpointID)
	}
	if k.timeline != "" {
		e.SetTimelineId(k.timeline)
	}
	if !start.IsZero() {
		e.SetStartTime(timestamppb.New(start))
	}
	e.SetEndTime(timestamppb.New(end))
	e.SetValue(value)
	return e
}

func compareEvents(a, b *meteringv1.UsageEvent) int {
	return cmp.Or(
		cmp.Compare(a.GetMetric(), b.GetMetric()),
		cmp.Compare(a.GetBranchId(), b.GetBranchId()),
		cmp.Compare(a.GetEndpointId(), b.GetEndpointId()),
		cmp.Compare(a.GetTimelineId(), b.GetTimelineId()),
		cmp.Compare(a.GetSnapshotId(), b.GetSnapshotId()),
	)
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
