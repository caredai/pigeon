package telemetry

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/trace"
)

// Logger returns a logger that writes to base (Pigeon's JSON lines on
// stderr) and, if logs are exported, also to the OpenTelemetry log
// pipeline through the otelslog bridge. Inside a span, a record logged
// with its context (InfoContext and the like) carries trace_id and
// span_id in base, and the trace context in the exported record.
//
// Records keep their attributes, project, branch and endpoint IDs
// included: logs may carry them, metrics may not (DeniedMetricKeys). The
// bridge records no metrics.
func (t *Telemetry) Logger(base slog.Handler) *slog.Logger {
	var h slog.Handler = traceHandler{next: base}
	if t.Logs {
		h = slog.NewMultiHandler(h, otelslog.NewHandler(instrumentationName, otelslog.WithLoggerProvider(t.LoggerProvider)))
	}
	return slog.New(h)
}

// instrumentationName is the scope of Pigeon's own log records.
const instrumentationName = "github.com/caredai/pigeon/apps/server"

// traceHandler adds trace_id and span_id of the record's context, at the
// top level of the record (outside any group: Pigeon's loggers use none).
type traceHandler struct{ next slog.Handler }

func (h traceHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.next.Handle(ctx, r)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{next: h.next.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{next: h.next.WithGroup(name)}
}
