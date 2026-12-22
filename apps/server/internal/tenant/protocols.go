package tenant

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

// OTLP/gRPC unary service methods.
const (
	grpcMetricsPath = "/opentelemetry.proto.collector.metrics.v1.MetricsService/Export"
	grpcLogsPath    = "/opentelemetry.proto.collector.logs.v1.LogsService/Export"
)

// Datadog Intake HTTP v2 paths.
const (
	datadogMetricsPath = "/api/v2/series"
	datadogLogsPath    = "/api/v2/logs"
)

// postGRPC sends an OTLP protobuf message using the standard gRPC-over-HTTP/2
// unary wire framing (5-byte length-prefixed frame, application/grpc+proto).
func (e *Exporter) postGRPC(ctx context.Context, base string, headers map[string]string, path string, body []byte) error {
	grpcPath := path
	switch path {
	case MetricsPath:
		grpcPath = grpcMetricsPath
	case LogsPath:
		grpcPath = grpcLogsPath
	}
	frame := make([]byte, 5+len(body))
	frame[0] = 0 // uncompressed
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(body)))
	copy(frame[5:], body)

	client := e.client
	if u, err := url.Parse(base); err == nil && u.Scheme == "http" {
		client = e.h2cClient
	}
	resp, err := e.postRaw(ctx, client, base, headers, grpcPath, "application/grpc+proto", map[string]string{
		"TE": "trailers",
	}, frame)
	if err != nil {
		return err
	}
	status := resp.Trailer.Get("Grpc-Status")
	if status == "" {
		status = resp.Header.Get("Grpc-Status")
	}
	if status == "" || status == "0" {
		return nil
	}
	msg := resp.Trailer.Get("Grpc-Message")
	if msg == "" {
		msg = resp.Header.Get("Grpc-Message")
	}
	u, _ := url.Parse(base)
	host := ""
	if u != nil {
		host = u.Host
	}
	retryable := status == "4" || status == "8" || status == "14" // DEADLINE_EXCEEDED, RESOURCE_EXHAUSTED, UNAVAILABLE
	if msg != "" {
		return &ExportError{Host: host, Path: grpcPath, Err: fmt.Errorf("gRPC status %s: %s", status, msg), retryable: retryable}
	}
	return &ExportError{Host: host, Path: grpcPath, Err: fmt.Errorf("gRPC status %s", status), retryable: retryable}
}

type ddSeriesPayload struct {
	Series []ddSeries `json:"series"`
}

type ddSeries struct {
	Metric string    `json:"metric"`
	Type   int       `json:"type"` // 1 = count, 3 = gauge
	Points []ddPoint `json:"points"`
	Tags   []string  `json:"tags,omitempty"`
}

type ddPoint struct {
	Timestamp int64   `json:"timestamp"`
	Value     float64 `json:"value"`
}

type ddLogEntry struct {
	DDSource  string `json:"ddsource"`
	Service   string `json:"service,omitempty"`
	Hostname  string `json:"hostname,omitempty"`
	DDTags    string `json:"ddtags,omitempty"`
	Status    string `json:"status,omitempty"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// postDatadog converts an encoded OTLP metrics or logs request into Datadog
// Intake HTTP v2 JSON and posts it with the project's headers (e.g. DD-API-KEY).
func (e *Exporter) postDatadog(ctx context.Context, base string, headers map[string]string, path string, body []byte) error {
	switch path {
	case MetricsPath:
		var req collmetricspb.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			return fmt.Errorf("tenant: datadog metrics decode: %w", err)
		}
		series := otlpMetricsToDatadog(&req)
		if len(series) == 0 {
			return nil
		}
		payload, err := json.Marshal(ddSeriesPayload{Series: series})
		if err != nil {
			return err
		}
		_, err = e.postRaw(ctx, e.client, base, headers, datadogMetricsPath, "application/json", nil, payload)
		return err
	case LogsPath:
		var req collogspb.ExportLogsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			return fmt.Errorf("tenant: datadog logs decode: %w", err)
		}
		entries := otlpLogsToDatadog(&req)
		if len(entries) == 0 {
			return nil
		}
		payload, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		_, err = e.postRaw(ctx, e.client, base, headers, datadogLogsPath, "application/json", nil, payload)
		return err
	default:
		return fmt.Errorf("tenant: datadog unsupported signal path %q", path)
	}
}

func otlpMetricsToDatadog(req *collmetricspb.ExportMetricsServiceRequest) []ddSeries {
	var out []ddSeries
	for _, rm := range req.GetResourceMetrics() {
		resTags := kvToTags(rm.GetResource().GetAttributes())
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				name := m.GetName()
				switch d := m.GetData().(type) {
				case *metricspb.Metric_Gauge:
					for _, dp := range d.Gauge.GetDataPoints() {
						out = append(out, ddSeries{
							Metric: name,
							Type:   3, // gauge
							Points: []ddPoint{{Timestamp: int64(dp.GetTimeUnixNano() / 1e9), Value: numberValue(dp)}},
							Tags:   mergeTags(resTags, kvToTags(dp.GetAttributes())),
						})
					}
				case *metricspb.Metric_Sum:
					ddType := 3 // gauge
					if d.Sum.GetIsMonotonic() {
						ddType = 1 // count
					}
					for _, dp := range d.Sum.GetDataPoints() {
						out = append(out, ddSeries{
							Metric: name,
							Type:   ddType,
							Points: []ddPoint{{Timestamp: int64(dp.GetTimeUnixNano() / 1e9), Value: numberValue(dp)}},
							Tags:   mergeTags(resTags, kvToTags(dp.GetAttributes())),
						})
					}
				case *metricspb.Metric_Histogram:
					for _, dp := range d.Histogram.GetDataPoints() {
						ts := int64(dp.GetTimeUnixNano() / 1e9)
						tags := mergeTags(resTags, kvToTags(dp.GetAttributes()))
						out = append(out, ddSeries{
							Metric: name + ".count",
							Type:   1,
							Points: []ddPoint{{Timestamp: ts, Value: float64(dp.GetCount())}},
							Tags:   tags,
						})
						if dp.Sum != nil {
							out = append(out, ddSeries{
								Metric: name + ".sum",
								Type:   1,
								Points: []ddPoint{{Timestamp: ts, Value: dp.GetSum()}},
								Tags:   tags,
							})
						}
					}
				}
			}
		}
	}
	return out
}

func otlpLogsToDatadog(req *collogspb.ExportLogsServiceRequest) []ddLogEntry {
	var out []ddLogEntry
	for _, rl := range req.GetResourceLogs() {
		attrs := rl.GetResource().GetAttributes()
		resTags := kvToTags(attrs)
		service := attrString(attrs, "endpoint_id")
		host := attrString(attrs, "compute_id")
		for _, sl := range rl.GetScopeLogs() {
			for _, rec := range sl.GetLogRecords() {
				tags := mergeTags(resTags, kvToTags(rec.GetAttributes()))
				out = append(out, ddLogEntry{
					DDSource:  "postgresql",
					Service:   service,
					Hostname:  host,
					DDTags:    strings.Join(tags, ","),
					Status:    rec.GetSeverityText(),
					Message:   rec.GetBody().GetStringValue(),
					Timestamp: int64(rec.GetTimeUnixNano() / 1e6),
				})
			}
		}
	}
	return out
}

func numberValue(dp *metricspb.NumberDataPoint) float64 {
	switch v := dp.GetValue().(type) {
	case *metricspb.NumberDataPoint_AsDouble:
		return v.AsDouble
	case *metricspb.NumberDataPoint_AsInt:
		return float64(v.AsInt)
	default:
		return 0
	}
}

func kvToTags(kvs []*commonpb.KeyValue) []string {
	if len(kvs) == 0 {
		return nil
	}
	tags := make([]string, 0, len(kvs))
	for _, kv := range kvs {
		k := kv.GetKey()
		if k == "" {
			continue
		}
		v := anyValueString(kv.GetValue())
		tags = append(tags, k+":"+v)
	}
	return tags
}

func attrString(kvs []*commonpb.KeyValue, key string) string {
	for _, kv := range kvs {
		if kv.GetKey() == key {
			return anyValueString(kv.GetValue())
		}
	}
	return ""
}

func anyValueString(v *commonpb.AnyValue) string {
	if v == nil {
		return ""
	}
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(x.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(x.DoubleValue, 'f', -1, 64)
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(x.BoolValue)
	default:
		return ""
	}
}

func mergeTags(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}
