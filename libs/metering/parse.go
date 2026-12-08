// Package metering ingests the usage the Neon data plane pushes and turns
// it into the usage Pigeon delivers upstream (architecture §5.1 item 6,
// §5.2 item 4).
//
// The pageserver, the proxy and the autoscaler-agent POST
// {"events": [...]} in the consumption_metrics format and drop a batch
// they could not deliver, so ingestion stores each event once per
// idempotency key and answers 2xx to a repeat. The Aggregator then counts
// stored samples per project and writes one usage.batch webhook message
// per project, in the transaction that marks the samples counted.
package metering

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// event is one consumption_metrics event (neon libs/consumption_metrics
// Event, with the extra fields of each source flattened in).
type event struct {
	Type           string      `json:"type"`
	Time           *time.Time  `json:"time"`
	StartTime      *time.Time  `json:"start_time"`
	StopTime       *time.Time  `json:"stop_time"`
	Metric         string      `json:"metric"`
	IdempotencyKey string      `json:"idempotency_key"`
	Value          json.Number `json:"value"`
	TenantID       string      `json:"tenant_id"`
	TimelineID     string      `json:"timeline_id"`
	EndpointID     string      `json:"endpoint_id"`
	Direction      string      `json:"direction"`
}

// Parsed is the outcome of parsing one push.
type Parsed struct {
	Samples []core.UsageSample
	// Ignored counts events of metrics Pigeon does not use (for example
	// the proxy's ingress, or the pageserver's synthetic size).
	Ignored int
	// Invalid counts events that could not be read; the first error is
	// kept.
	Invalid  int
	FirstErr error
}

// kept lists the metrics Pigeon stores per source, and whether each is
// incremental.
var kept = map[core.UsageSource]map[string]bool{
	core.UsageSourcePageserver: {
		core.MetricTimelineLogicalSize:    false,
		core.MetricWrittenSizeSinceParent: false,
		core.MetricPitrHistorySinceParent: false,
	},
	core.UsageSourceProxy:      {core.MetricProxyIOBytes: true},
	core.UsageSourceAutoscaler: {core.MetricEffectiveComputeSeconds: true},
}

// Parse reads a {"events": [...]} body from source. It fails only when the
// body is not such an object; a malformed event is counted in Invalid and
// skipped, so one bad event does not lose a batch the sender will never
// resend.
func Parse(source core.UsageSource, body []byte) (Parsed, error) {
	metrics, ok := kept[source]
	if !ok {
		return Parsed{}, fmt.Errorf("metering: unknown source %q", source)
	}
	var batch struct {
		Events []json.RawMessage `json:"events"`
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if err := d.Decode(&batch); err != nil {
		return Parsed{}, fmt.Errorf("metering: body: %w", err)
	}
	if batch.Events == nil {
		return Parsed{}, errors.New(`metering: body has no "events" array`)
	}
	var p Parsed
	for _, raw := range batch.Events {
		s, use, err := parseEvent(source, metrics, raw)
		switch {
		case err != nil:
			p.Invalid++
			if p.FirstErr == nil {
				p.FirstErr = err
			}
		case !use:
			p.Ignored++
		default:
			p.Samples = append(p.Samples, s)
		}
	}
	return p, nil
}

func parseEvent(source core.UsageSource, metrics map[string]bool, raw json.RawMessage) (core.UsageSample, bool, error) {
	var e event
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&e); err != nil {
		return core.UsageSample{}, false, fmt.Errorf("metering: event: %w", err)
	}
	incremental, ok := metrics[e.Metric]
	if !ok || (source == core.UsageSourceProxy && e.Direction != "egress") {
		return core.UsageSample{}, false, nil
	}
	if e.IdempotencyKey == "" {
		return core.UsageSample{}, false, fmt.Errorf("metering: %s event without idempotency_key", e.Metric)
	}
	v, err := strconv.ParseUint(e.Value.String(), 10, 64)
	if err != nil || v > math.MaxInt64 {
		return core.UsageSample{}, false, fmt.Errorf("metering: %s event %s: value %q", e.Metric, e.IdempotencyKey, e.Value)
	}
	s := core.UsageSample{Source: source, IdempotencyKey: e.IdempotencyKey, Metric: e.Metric, Value: int64(v)}
	switch {
	case incremental && e.Type == "incremental" && e.StartTime != nil && e.StopTime != nil && !e.StopTime.Before(*e.StartTime):
		s.StartTime, s.At = *e.StartTime, *e.StopTime
		// A zero start would read as absolute.
		if s.StartTime.IsZero() {
			return core.UsageSample{}, false, fmt.Errorf("metering: %s event %s: zero start_time", e.Metric, e.IdempotencyKey)
		}
	case !incremental && e.Type == "absolute" && e.Time != nil:
		s.At = *e.Time
	default:
		return core.UsageSample{}, false, fmt.Errorf("metering: %s event %s: bad type %q or times", e.Metric, e.IdempotencyKey, e.Type)
	}
	switch source {
	case core.UsageSourcePageserver:
		if s.Tenant, err = pgident.ParseTenantID(e.TenantID); err != nil {
			return core.UsageSample{}, false, fmt.Errorf("metering: %s event %s: %w", e.Metric, e.IdempotencyKey, err)
		}
		// Every kept pageserver metric is per timeline.
		if s.Timeline, err = pgident.ParseTimelineID(e.TimelineID); err != nil {
			return core.UsageSample{}, false, fmt.Errorf("metering: %s event %s: %w", e.Metric, e.IdempotencyKey, err)
		}
	default:
		if e.EndpointID == "" {
			return core.UsageSample{}, false, fmt.Errorf("metering: %s event %s without endpoint_id", e.Metric, e.IdempotencyKey)
		}
		s.EndpointID = e.EndpointID
	}
	return s, true, nil
}
