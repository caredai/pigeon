package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// memLogs is an in-memory sdklog.Exporter.
type memLogs struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (m *memLogs) Export(_ context.Context, rs []sdklog.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range rs {
		m.records = append(m.records, r.Clone())
	}
	return nil
}

func (*memLogs) Shutdown(context.Context) error   { return nil }
func (*memLogs) ForceFlush(context.Context) error { return nil }

func jsonLines(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(b.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func TestLoggerExportsWithTrace(t *testing.T) {
	clearEnv(t)
	ctx := context.Background()
	logs := &memLogs{}
	tel, err := New(ctx, Config{SpanExporter: tracetest.NewInMemoryExporter(), LogExporter: logs})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tel.Shutdown(ctx) }()
	var stderr bytes.Buffer
	log := tel.Logger(slog.NewJSONHandler(&stderr, nil)).With("role", "api")

	log.InfoContext(ctx, "outside")
	sctx, span := tel.TracerProvider.Tracer("test").Start(ctx, "request")
	log.WarnContext(sctx, "inside", "project_id", "p-1", "endpoint_id", "ep-1")
	span.End()
	sc := span.SpanContext()

	// stderr keeps the JSON lines, with the trace inside the span.
	lines := jsonLines(t, &stderr)
	if len(lines) != 2 {
		t.Fatalf("stderr: %s", stderr.String())
	}
	if _, ok := lines[0]["trace_id"]; ok {
		t.Errorf("outside a span: %v", lines[0])
	}
	in := lines[1]
	if in["trace_id"] != sc.TraceID().String() || in["span_id"] != sc.SpanID().String() || in["project_id"] != "p-1" || in["role"] != "api" {
		t.Errorf("inside a span: %v", in)
	}

	// The exported records carry the trace context and the attributes,
	// tenant IDs included.
	logs.mu.Lock()
	defer logs.mu.Unlock()
	if len(logs.records) != 2 {
		t.Fatalf("exported %d records", len(logs.records))
	}
	r := logs.records[1]
	attrs := map[string]string{}
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		attrs[string(kv.Key)] = kv.Value.AsString()
		return true
	})
	if r.Body().AsString() != "inside" || r.TraceID() != sc.TraceID() || r.SpanID() != sc.SpanID() ||
		attrs["project_id"] != "p-1" || attrs["endpoint_id"] != "ep-1" || attrs["role"] != "api" {
		t.Errorf("exported %v %s %s %v", r.Body(), r.TraceID(), r.SpanID(), attrs)
	}
	if logs.records[0].TraceID().IsValid() {
		t.Error("record outside a span has a trace")
	}
}

func TestLoggerWithoutExport(t *testing.T) {
	clearEnv(t)
	tel, err := New(context.Background(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	tel.Logger(slog.NewJSONHandler(&stderr, nil)).Info("hello", "k", "v")
	if lines := jsonLines(t, &stderr); len(lines) != 1 || lines[0]["k"] != "v" || tel.Logs {
		t.Fatalf("%v %v", lines, tel.Logs)
	}
}
