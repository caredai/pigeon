package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHTTPMiddleware(t *testing.T) {
	clearEnv(t)
	ctx := context.Background()
	spans, reader := tracetest.NewInMemoryExporter(), sdkmetric.NewManualReader()
	tel, err := New(ctx, Config{SpanExporter: spans, MetricReader: reader})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()

	mw := tel.HTTPMiddleware()
	mux := http.NewServeMux()
	mux.Handle("GET /proxy/api/v1/endpoints/{endpoint_id}/jwks", mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})))
	for _, id := range []string{"ep-cool-darkness-123456", "ep-quiet-river-654321"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/proxy/api/v1/endpoints/"+id+"/jwks?session_id="+id, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status %d", rec.Code)
		}
	}

	const route = "/proxy/api/v1/endpoints/{endpoint_id}/jwks"
	got := spans.GetSpans()
	if len(got) != 2 || got[0].Name != "GET "+route || got[1].Name != "GET "+route {
		t.Fatalf("spans %v", got)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			h, ok := m.Data.(metricdata.Histogram[float64])
			if !ok || m.Name != "http.server.request.duration" {
				continue
			}
			found = true
			// Two requests to two endpoints: one series.
			if len(h.DataPoints) != 1 || h.DataPoints[0].Count != 2 {
				t.Errorf("%d series: %+v", len(h.DataPoints), h.DataPoints)
			}
			for _, dp := range h.DataPoints {
				if r, _ := dp.Attributes.Value("http.route"); r.AsString() != route {
					t.Errorf("http.route = %q", r.AsString())
				}
				for _, kv := range dp.Attributes.ToSlice() {
					if strings.Contains(kv.Value.String(), "ep-") || kv.Key == attribute.Key("url.path") || kv.Key == attribute.Key("url.query") {
						t.Errorf("metric attribute %s=%s", kv.Key, kv.Value.String())
					}
				}
			}
		}
	}
	if !found {
		t.Fatalf("no http.server.request.duration in %+v", rm.ScopeMetrics)
	}
}
