package app

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/caredai/pigeon/apps/server/internal/telemetry"
)

// recorder keeps the spans and metrics of one process in memory.
type recorder struct {
	tel    *telemetry.Telemetry
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
}

func newRecorder(t *testing.T) *recorder {
	t.Helper()
	r := &recorder{spans: tracetest.NewInMemoryExporter(), reader: sdkmetric.NewManualReader()}
	tel, err := telemetry.New(context.Background(), telemetry.Config{Role: "all", SpanExporter: r.spans, MetricReader: r.reader})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	r.tel = tel
	return r
}

// telemetry returns nil for a nil recorder: no telemetry.
func (r *recorder) telemetry() *telemetry.Telemetry {
	if r == nil {
		return nil
	}
	return r.tel
}

// check runs after checkAPI and checkStorage. The API, the database pool
// and River must have recorded spans and metrics, and no metric may carry
// a tenant identifier (architecture §2), neither under a denied key nor
// as the value of any attribute.
func (r *recorder) check(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var ids []string
	rows, err := pool.Query(ctx, `
		SELECT id::text FROM projects UNION ALL SELECT tenant_id FROM projects
		UNION ALL SELECT id::text FROM branches UNION ALL SELECT id::text FROM endpoints
		UNION ALL SELECT id::text FROM operations UNION ALL SELECT timeline_id FROM timelines`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || len(ids) < 6 {
		t.Fatalf("%d identifiers: %v", len(ids), err)
	}

	var rm metricdata.ResourceMetrics
	if err := r.reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	var names []string
	checkAttrs := func(metric string, set attribute.Set) {
		for _, kv := range set.ToSlice() {
			if slices.Contains(telemetry.DeniedMetricKeys, kv.Key) || strings.HasSuffix(string(kv.Key), "project_id") || strings.HasSuffix(string(kv.Key), "branch_id") {
				t.Errorf("metric %s carries %s", metric, kv.Key)
			}
			v := kv.Value.String()
			for _, id := range ids {
				if strings.Contains(v, id) {
					t.Errorf("metric %s: %s=%s carries an identifier", metric, kv.Key, v)
				}
			}
		}
	}
	points := 0
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			names = append(names, m.Name)
			for _, set := range attributeSets(m.Data) {
				points++
				checkAttrs(m.Name, set)
			}
		}
	}
	for _, prefix := range []string{"rpc.server.", "http.server.", "db.client.operation.duration", "pgxpool.", "river.", "pigeon.operations.created", "pigeon.operations.ended", "pigeon.operation.duration"} {
		if !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, prefix) }) {
			t.Errorf("no %s* metric in %v", prefix, names)
		}
	}
	if points == 0 {
		t.Fatal("no data points")
	}
	t.Logf("%d metrics, %d data points, %d spans: %v", len(names), points, len(r.spans.GetSpans()), names)

	// The hook spans are named by route template; checkHooks put an
	// endpoint ID into their paths.
	for _, route := range []string{"GET /proxy/api/v1/endpoints/{endpoint_id}/jwks", "GET /proxy/api/v1/get_endpoint_access_control"} {
		if !slices.ContainsFunc(r.spans.GetSpans(), func(s tracetest.SpanStub) bool { return s.Name == route }) {
			t.Errorf("no %q span", route)
		}
	}
	for _, s := range r.spans.GetSpans() {
		for _, id := range ids {
			if strings.Contains(s.Name, id) {
				t.Errorf("span name %q carries an identifier", s.Name)
			}
		}
	}

	// The CreateProject span has database spans under it, and the
	// create_timeline job's span links back to the request that enqueued
	// it.
	spans := r.spans.GetSpans()
	i := slices.IndexFunc(spans, func(s tracetest.SpanStub) bool {
		return s.Name == "pigeon.project.v1.ProjectService/CreateProject"
	})
	if i < 0 {
		t.Fatalf("no CreateProject span among %d", len(spans))
	}
	create := spans[i].SpanContext
	if !slices.ContainsFunc(spans, func(s tracetest.SpanStub) bool {
		return s.Parent.TraceID() == create.TraceID() && strings.HasPrefix(s.InstrumentationScope.Name, "github.com/exaring/otelpgx")
	}) {
		t.Error("no database span in the CreateProject trace")
	}
	if !slices.ContainsFunc(spans, func(s tracetest.SpanStub) bool {
		return strings.HasPrefix(s.Name, "river.work") && slices.ContainsFunc(s.Links, func(l sdktrace.Link) bool {
			return l.SpanContext.TraceID() == create.TraceID()
		})
	}) {
		t.Error("no River work span linked to the CreateProject trace")
	}
}

// attributeSets returns the attribute sets of a metric's data points.
func attributeSets(data metricdata.Aggregation) []attribute.Set {
	var out []attribute.Set
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		for _, p := range d.DataPoints {
			out = append(out, p.Attributes)
		}
	case metricdata.Sum[float64]:
		for _, p := range d.DataPoints {
			out = append(out, p.Attributes)
		}
	case metricdata.Gauge[int64]:
		for _, p := range d.DataPoints {
			out = append(out, p.Attributes)
		}
	case metricdata.Gauge[float64]:
		for _, p := range d.DataPoints {
			out = append(out, p.Attributes)
		}
	case metricdata.Histogram[int64]:
		for _, p := range d.DataPoints {
			out = append(out, p.Attributes)
		}
	case metricdata.Histogram[float64]:
		for _, p := range d.DataPoints {
			out = append(out, p.Attributes)
		}
	}
	return out
}
