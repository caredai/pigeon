package neonvm

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// Read sources and resize results, the values of the metrics' attributes.
const (
	sourceCache = "cache"
	sourceAPI   = "api"

	resizeApplied         = "applied"
	resizeUnchanged       = "unchanged"
	resizeRestartRequired = "restart_required"
)

// metrics are the runtime's instruments. They carry no project or endpoint
// attributes (architecture §1.3).
type metrics struct {
	reads   metric.Int64Counter
	resizes metric.Int64Counter
}

func newMetrics(mp metric.MeterProvider) (*metrics, error) {
	if mp == nil {
		mp = noop.NewMeterProvider()
	}
	m := mp.Meter("github.com/caredai/pigeon/libs/runtime/neonvm")
	reads, err := m.Int64Counter("pigeon.neonvm.vm.reads",
		metric.WithDescription("VirtualMachine reads, by source: the informer cache or the API server"),
		metric.WithUnit("{read}"))
	if err != nil {
		return nil, err
	}
	resizes, err := m.Int64Counter("pigeon.neonvm.vm.resizes",
		metric.WithDescription("Live CU bounds changes of running computes, by result"),
		metric.WithUnit("{resize}"))
	if err != nil {
		return nil, err
	}
	return &metrics{reads: reads, resizes: resizes}, nil
}

func (m *metrics) read(ctx context.Context, source string) {
	m.reads.Add(ctx, 1, metric.WithAttributes(attribute.String("source", source)))
}

func (m *metrics) resize(ctx context.Context, result string) {
	m.resizes.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}
