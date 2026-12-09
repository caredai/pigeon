package tenant

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// Attribute values of Pigeon's own pipeline metrics.
const (
	signalMetrics = "metrics"
	signalLogs    = "logs"

	resultOK        = "ok"
	resultError     = "error"
	resultRetry     = "retry"
	resultTruncated = "truncated"
	resultDropped   = "dropped"
	resultRejected  = "rejected"

	// Reasons a buffered batch is dropped.
	dropOverflow = "overflow" // the project's or the replica's buffer is full
	dropExpired  = "expired"  // older than the buffer's maximum age
	dropRejected = "rejected" // the receiver refused it for good
	dropDisabled = "disabled" // the project stopped exporting the signal
)

// instruments are Pigeon's own metrics of the pipeline. They carry no
// project or endpoint attributes (architecture §1.3); per-project
// failures are in the logs.
type instruments struct {
	scrapes  metric.Int64Counter
	exports  metric.Int64Counter
	records  metric.Int64Counter
	conns    metric.Int64Counter
	dropped  metric.Int64Counter
	buffered metric.Int64UpDownCounter
}

func newInstruments(mp metric.MeterProvider) (*instruments, error) {
	if mp == nil {
		mp = noop.NewMeterProvider()
	}
	m := mp.Meter("github.com/caredai/pigeon/apps/server/internal/tenant")
	var in instruments
	var err error
	if in.scrapes, err = m.Int64Counter("pigeon.tenant_telemetry.scrapes",
		metric.WithDescription("Exporter scrapes of tenant computes, by source and result"),
		metric.WithUnit("{scrape}")); err != nil {
		return nil, err
	}
	if in.exports, err = m.Int64Counter("pigeon.tenant_telemetry.exports",
		metric.WithDescription("OTLP export requests to tenant receivers, by signal and result (ok, retry, error)"),
		metric.WithUnit("{request}")); err != nil {
		return nil, err
	}
	if in.records, err = m.Int64Counter("pigeon.tenant_telemetry.log_records",
		metric.WithDescription("Postgres log records received from computes, by result"),
		metric.WithUnit("{record}")); err != nil {
		return nil, err
	}
	if in.conns, err = m.Int64Counter("pigeon.tenant_telemetry.log_connections",
		metric.WithDescription("Syslog connections from computes, by result"),
		metric.WithUnit("{connection}")); err != nil {
		return nil, err
	}
	if in.dropped, err = m.Int64Counter("pigeon.tenant_telemetry.dropped_batches",
		metric.WithDescription("Export batches dropped without delivery, by signal and reason (overflow, expired, rejected, disabled)"),
		metric.WithUnit("{batch}")); err != nil {
		return nil, err
	}
	if in.buffered, err = m.Int64UpDownCounter("pigeon.tenant_telemetry.buffered_batches",
		metric.WithDescription("Export batches waiting for a retry, by signal"),
		metric.WithUnit("{batch}")); err != nil {
		return nil, err
	}
	return &in, nil
}

func (in *instruments) scrape(ctx context.Context, source, result string) {
	in.scrapes.Add(ctx, 1, metric.WithAttributes(attribute.String("source", source), attribute.String("result", result)))
}

func (in *instruments) export(ctx context.Context, signal, result string) {
	in.exports.Add(ctx, 1, metric.WithAttributes(attribute.String("signal", signal), attribute.String("result", result)))
}

func (in *instruments) record(ctx context.Context, result string, n int) {
	in.records.Add(ctx, int64(n), metric.WithAttributes(attribute.String("result", result)))
}

func (in *instruments) conn(ctx context.Context, result string) {
	in.conns.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

func (in *instruments) drop(ctx context.Context, signal, reason string, n int) {
	if n > 0 {
		in.dropped.Add(ctx, int64(n), metric.WithAttributes(attribute.String("signal", signal), attribute.String("reason", reason)))
	}
}

func (in *instruments) buffer(ctx context.Context, signal string, delta int) {
	if delta != 0 {
		in.buffered.Add(ctx, int64(delta), metric.WithAttributes(attribute.String("signal", signal)))
	}
}
