package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// clearEnv unsets the variables New reads.
func clearEnv(t *testing.T) {
	for _, k := range []string{
		"OTEL_SDK_DISABLED", "OTEL_TRACES_EXPORTER", "OTEL_METRICS_EXPORTER", "OTEL_LOGS_EXPORTER",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
	} {
		t.Setenv(k, "")
	}
}

func TestNewFromEnv(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                  string
		env                   map[string]string
		traces, metrics, logs bool
	}{
		{name: "unset"},
		{name: "none", env: map[string]string{"OTEL_TRACES_EXPORTER": "none", "OTEL_METRICS_EXPORTER": "none", "OTEL_LOGS_EXPORTER": "none", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:1"}},
		{name: "logs only", env: map[string]string{"OTEL_LOGS_EXPORTER": "console"}, logs: true},
		{name: "logs endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "http://127.0.0.1:1"}, logs: true},
		{name: "disabled", env: map[string]string{"OTEL_SDK_DISABLED": "true", "OTEL_TRACES_EXPORTER": "console"}},
		{name: "traces only", env: map[string]string{"OTEL_TRACES_EXPORTER": "console"}, traces: true},
		{name: "metrics only", env: map[string]string{"OTEL_METRICS_EXPORTER": "console"}, metrics: true},
		{name: "signal endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:1", "OTEL_METRICS_EXPORTER": "console"}, traces: true, metrics: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			tel, err := New(ctx, Config{Version: "test", Role: "all"})
			if err != nil {
				t.Fatal(err)
			}
			if tel.Traces != tc.traces || tel.Metrics != tc.metrics || tel.Logs != tc.logs {
				t.Errorf("traces %v metrics %v logs %v, want %v %v %v", tel.Traces, tel.Metrics, tel.Logs, tc.traces, tc.metrics, tc.logs)
			}
			// Nothing was recorded, so shutting down exports nothing (the
			// OTLP endpoint above does not exist).
			if err := tel.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestDeniedMetricKeys checks that the view drops tenant identifiers from
// every metric, whatever the instrumentation records.
func TestDeniedMetricKeys(t *testing.T) {
	clearEnv(t)
	ctx := context.Background()
	reader := sdkmetric.NewManualReader()
	tel, err := New(ctx, Config{MetricReader: reader})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()
	c, err := tel.MeterProvider.Meter("test").Int64Counter("test.count")
	if err != nil {
		t.Fatal(err)
	}
	attrs := []attribute.KeyValue{attribute.String("kind", "operation")}
	for _, k := range DeniedMetricKeys {
		attrs = append(attrs, k.String("0193f0a0-0000-7000-8000-000000000000"))
	}
	c.Add(ctx, 1, metric.WithAttributes(attrs...))
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	sum := rm.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64])
	got := sum.DataPoints[0].Attributes
	if got.Len() != 1 {
		t.Fatalf("attributes %v, want only kind", got.ToSlice())
	}
	if v, ok := got.Value("kind"); !ok || v.AsString() != "operation" {
		t.Fatalf("attributes %v", got.ToSlice())
	}
	for _, res := range rm.Resource.Attributes() {
		if res.Key == "service.name" && res.Value.AsString() != ServiceName {
			t.Errorf("service.name %q", res.Value.AsString())
		}
	}
}

func TestChildSpansOnly(t *testing.T) {
	clearEnv(t)
	ctx := context.Background()
	exp := tracetest.NewInMemoryExporter()
	tel, err := New(ctx, Config{SpanExporter: exp})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()
	child := ChildSpansOnly(tel.TracerProvider).Tracer("db")
	_, orphan := child.Start(ctx, "orphan")
	orphan.End()
	pctx, parent := tel.TracerProvider.Tracer("api").Start(ctx, "request")
	_, span := child.Start(pctx, "query")
	span.End()
	parent.End()
	spans := exp.GetSpans()
	if len(spans) != 2 || spans[0].Name != "query" || spans[1].Name != "request" ||
		spans[0].Parent.SpanID() != spans[1].SpanContext.SpanID() {
		t.Fatalf("spans %v", spans.Snapshots())
	}
}

func TestMetricsRoute(t *testing.T) {
	clearEnv(t)
	ctx := context.Background()
	off, err := New(ctx, Config{})
	if err != nil || off.MetricsHandler != nil || off.Metrics {
		t.Fatalf("without the route: %v %v", off.MetricsHandler, err)
	}
	tel, err := New(ctx, Config{MetricsRoute: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()
	if !tel.Metrics || tel.MetricsHandler == nil {
		t.Fatal("metrics route not set up")
	}
	c, err := tel.MeterProvider.Meter("test").Int64Counter("test.count")
	if err != nil {
		t.Fatal(err)
	}
	c.Add(ctx, 3, metric.WithAttributes(attribute.String("kind", "operation"), attribute.String("project_id", "p-secret")))
	rec := httptest.NewRecorder()
	tel.MetricsHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `test_count_total{`) || !strings.Contains(body, `kind="operation"`) {
		t.Fatalf("scrape %d:\n%s", rec.Code, body)
	}
	if strings.Contains(body, "p-secret") || strings.Contains(body, "project_id") {
		t.Fatalf("scrape carries a denied key:\n%s", body)
	}
}
