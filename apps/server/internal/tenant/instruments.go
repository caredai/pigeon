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
	resultTruncated = "truncated"
	resultDropped   = "dropped"
	resultRejected  = "rejected"
)

// instruments are Pigeon's own metrics of the pipeline. They carry no
// project or endpoint attributes (architecture §1.3); per-project
// failures are in the logs.
type instruments struct {
	scrapes metric.Int64Counter
	exports metric.Int64Counter
	records metric.Int64Counter
	conns   metric.Int64Counter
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
		metric.WithDescription("OTLP export requests to tenant receivers, by signal and result"),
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
