package tenant

import (
	"math"
	"slices"
	"time"

	dto "github.com/prometheus/client_model/go"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"

	"github.com/caredai/pigeon/libs/core"
)

// Resource attributes of exported telemetry: which compute it comes from.
const (
	attrProjectID  = "project_id"
	attrBranchID   = "branch_id"
	attrEndpointID = "endpoint_id"
	attrComputeID  = "compute_id"
	serviceName    = "pigeon-compute"
)

// computeResource is the OTLP resource of one compute, with optional custom
// per-project resource attributes appended in sorted key order.
func computeResource(projectID, branchID, endpointID, computeID string, extra map[string]string) *resourcepb.Resource {
	attrs := make([]*commonpb.KeyValue, 0, 5+len(extra))
	attrs = append(attrs,
		strAttr("service.name", serviceName),
		strAttr(attrProjectID, projectID),
		strAttr(attrBranchID, branchID),
		strAttr(attrEndpointID, endpointID),
		strAttr(attrComputeID, computeID),
	)
	if len(extra) > 0 {
		keys := make([]string, 0, len(extra))
		for k := range extra {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			attrs = append(attrs, strAttr(k, extra[k]))
		}
	}
	return &resourcepb.Resource{Attributes: attrs}
}

func instanceResource(c *core.ComputeInstance, extra map[string]string) *resourcepb.Resource {
	return computeResource(c.ProjectID, c.BranchID, c.EndpointID, c.ComputeID, extra)
}

func strAttr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func unixNano(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return uint64(t.UnixNano()) //nolint:gosec // times after 1970
}

// convertFamily converts one Prometheus metric family to an OTLP metric:
// counters become cumulative monotonic sums starting at start (the
// compute's start), gauges and untyped metrics gauges, histograms
// explicit-bucket histograms and summaries summaries. Samples without a
// timestamp get now. It adds at most *budget data points and lowers the
// budget by as many; truncated reports that points were left out.
func convertFamily(mf *dto.MetricFamily, start, now uint64, budget *int) (m *metricspb.Metric, truncated bool) {
	m = &metricspb.Metric{Name: mf.GetName(), Description: mf.GetHelp()}
	ms := mf.GetMetric()
	if len(ms) > *budget {
		ms, truncated = ms[:*budget], true
	}
	if len(ms) == 0 {
		return nil, truncated
	}
	*budget -= len(ms)
	ts := func(p *dto.Metric) uint64 {
		if p.TimestampMs != nil {
			return uint64(p.GetTimestampMs()) * uint64(time.Millisecond) //nolint:gosec // times after 1970
		}
		return now
	}
	switch mf.GetType() {
	case dto.MetricType_COUNTER:
		pts := make([]*metricspb.NumberDataPoint, 0, len(ms))
		for _, p := range ms {
			pts = append(pts, &metricspb.NumberDataPoint{
				Attributes: labels(p), StartTimeUnixNano: start, TimeUnixNano: ts(p),
				Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: p.GetCounter().GetValue()},
			})
		}
		m.Data = &metricspb.Metric_Sum{Sum: &metricspb.Sum{
			DataPoints: pts, IsMonotonic: true,
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
		}}
	case dto.MetricType_GAUGE, dto.MetricType_UNTYPED:
		pts := make([]*metricspb.NumberDataPoint, 0, len(ms))
		for _, p := range ms {
			v := p.GetGauge().GetValue()
			if mf.GetType() == dto.MetricType_UNTYPED {
				v = p.GetUntyped().GetValue()
			}
			pts = append(pts, &metricspb.NumberDataPoint{
				Attributes: labels(p), TimeUnixNano: ts(p),
				Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v},
			})
		}
		m.Data = &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: pts}}
	case dto.MetricType_HISTOGRAM, dto.MetricType_GAUGE_HISTOGRAM:
		pts := make([]*metricspb.HistogramDataPoint, 0, len(ms))
		for _, p := range ms {
			pts = append(pts, histogramPoint(p.GetHistogram(), labels(p), start, ts(p)))
		}
		m.Data = &metricspb.Metric_Histogram{Histogram: &metricspb.Histogram{
			DataPoints:             pts,
			AggregationTemporality: metricspb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
		}}
	case dto.MetricType_SUMMARY:
		pts := make([]*metricspb.SummaryDataPoint, 0, len(ms))
		for _, p := range ms {
			s := p.GetSummary()
			pt := &metricspb.SummaryDataPoint{
				Attributes: labels(p), StartTimeUnixNano: start, TimeUnixNano: ts(p),
				Count: s.GetSampleCount(), Sum: s.GetSampleSum(),
			}
			for _, q := range s.GetQuantile() {
				pt.QuantileValues = append(pt.QuantileValues, &metricspb.SummaryDataPoint_ValueAtQuantile{
					Quantile: q.GetQuantile(), Value: q.GetValue(),
				})
			}
			pts = append(pts, pt)
		}
		m.Data = &metricspb.Metric_Summary{Summary: &metricspb.Summary{DataPoints: pts}}
	default:
		*budget += len(ms)
		return nil, truncated
	}
	return m, truncated
}

// histogramPoint converts Prometheus's cumulative buckets to OTLP's
// per-bucket counts. The +Inf bucket is implicit in OTLP: the last count
// is the samples above the highest finite bound.
func histogramPoint(h *dto.Histogram, attrs []*commonpb.KeyValue, start, ts uint64) *metricspb.HistogramDataPoint {
	buckets := slices.Clone(h.GetBucket())
	slices.SortFunc(buckets, func(a, b *dto.Bucket) int {
		switch {
		case a.GetUpperBound() < b.GetUpperBound():
			return -1
		case a.GetUpperBound() > b.GetUpperBound():
			return 1
		}
		return 0
	})
	pt := &metricspb.HistogramDataPoint{
		Attributes: attrs, StartTimeUnixNano: start, TimeUnixNano: ts,
		Count: h.GetSampleCount(), Sum: new(h.GetSampleSum()),
	}
	var prev uint64
	for _, b := range buckets {
		if math.IsInf(b.GetUpperBound(), +1) {
			continue
		}
		c := b.GetCumulativeCount()
		pt.ExplicitBounds = append(pt.ExplicitBounds, b.GetUpperBound())
		pt.BucketCounts = append(pt.BucketCounts, c-min(prev, c))
		prev = max(prev, c)
	}
	pt.BucketCounts = append(pt.BucketCounts, h.GetSampleCount()-min(prev, h.GetSampleCount()))
	return pt
}

func labels(p *dto.Metric) []*commonpb.KeyValue {
	out := make([]*commonpb.KeyValue, 0, len(p.GetLabel()))
	for _, l := range p.GetLabel() {
		out = append(out, strAttr(l.GetName(), l.GetValue()))
	}
	return out
}
