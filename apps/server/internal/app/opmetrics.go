package app

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/caredai/pigeon/libs/core"
)

// operationMetrics are Pigeon's own control-plane metrics of Operations
// (architecture §2): how many were created and how many ended, by action
// and final status, and how long they took from creation to the end.
// They carry only the action and status, never an ID. They are recorded
// inside the transaction that writes the Operation, so the rare rollback
// of that transaction can count one twice; the job retries the change.
type operationMetrics struct {
	created           metric.Int64Counter
	ended             metric.Int64Counter
	duration          metric.Float64Histogram
	wakeDuration      metric.Float64Histogram
	webhookDeliveries metric.Int64Counter
	webhookDuration   metric.Float64Histogram
	sweepRuns         metric.Int64Counter
	sweepItems        metric.Int64Counter
	sweepDuration     metric.Float64Histogram
}

func newOperationMetrics(mp metric.MeterProvider) (*operationMetrics, error) {
	m := mp.Meter("github.com/caredai/pigeon/apps/server/internal/app")
	created, err := m.Int64Counter("pigeon.operations.created",
		metric.WithDescription("Operations created, by action."), metric.WithUnit("{operation}"))
	if err != nil {
		return nil, err
	}
	ended, err := m.Int64Counter("pigeon.operations.ended",
		metric.WithDescription("Operations that reached a final status, by action and status."), metric.WithUnit("{operation}"))
	if err != nil {
		return nil, err
	}
	duration, err := m.Float64Histogram("pigeon.operation.duration",
		metric.WithDescription("Time from an Operation's creation to its final status."), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 900, 3600))
	if err != nil {
		return nil, err
	}
	wakeDuration, err := m.Float64Histogram("pigeon.hook.wake_duration",
		metric.WithDescription("Latency of proxy wake_compute calls at the hook."), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 60))
	if err != nil {
		return nil, err
	}
	webhookDeliveries, err := m.Int64Counter("pigeon.webhooks.deliveries",
		metric.WithDescription("Outbound webhook delivery attempts, by type and result."), metric.WithUnit("{delivery}"))
	if err != nil {
		return nil, err
	}
	webhookDuration, err := m.Float64Histogram("pigeon.webhooks.duration",
		metric.WithDescription("Duration of outbound webhook delivery attempts."), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15))
	if err != nil {
		return nil, err
	}
	sweepRuns, err := m.Int64Counter("pigeon.sweeps.runs",
		metric.WithDescription("Periodic sweep executions, by task and result."), metric.WithUnit("{run}"))
	if err != nil {
		return nil, err
	}
	sweepItems, err := m.Int64Counter("pigeon.sweeps.items",
		metric.WithDescription("Items processed by periodic sweeps, by task."), metric.WithUnit("{item}"))
	if err != nil {
		return nil, err
	}
	sweepDuration, err := m.Float64Histogram("pigeon.sweeps.duration",
		metric.WithDescription("Duration of periodic sweep executions, by task and result."), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.01, 0.05, 0.1, 0.5, 1, 5, 15, 60))
	if err != nil {
		return nil, err
	}
	return &operationMetrics{
		created:           created,
		ended:             ended,
		duration:          duration,
		wakeDuration:      wakeDuration,
		webhookDeliveries: webhookDeliveries,
		webhookDuration:   webhookDuration,
		sweepRuns:         sweepRuns,
		sweepItems:        sweepItems,
		sweepDuration:     sweepDuration,
	}, nil
}

func (m *operationMetrics) onWake(ctx context.Context, kind string, cold bool, d time.Duration, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	m.wakeDuration.Record(ctx, max(d, 0).Seconds(), metric.WithAttributes(
		attribute.String("pigeon.wake.kind", kind),
		attribute.Bool("pigeon.wake.cold", cold),
		attribute.String("pigeon.wake.result", result),
	))
}

func (m *operationMetrics) onWebhookDelivery(ctx context.Context, msgType, result string, d time.Duration) {
	attrs := metric.WithAttributes(
		attribute.String("pigeon.webhook.type", msgType),
		attribute.String("pigeon.webhook.result", result),
	)
	m.webhookDeliveries.Add(ctx, 1, attrs)
	m.webhookDuration.Record(ctx, max(d, 0).Seconds(), attrs)
}

func (m *operationMetrics) onSweep(ctx context.Context, task string, count int, d time.Duration, err error) {
	result := "ok"
	if err != nil {
		result = "error"
	}
	attrs := metric.WithAttributes(
		attribute.String("pigeon.sweep.task", task),
		attribute.String("pigeon.sweep.result", result),
	)
	m.sweepRuns.Add(ctx, 1, attrs)
	m.sweepDuration.Record(ctx, max(d, 0).Seconds(), attrs)
	if count > 0 {
		m.sweepItems.Add(ctx, int64(count), metric.WithAttributes(attribute.String("pigeon.sweep.task", task)))
	}
}

// onCreated records a new Operation; its signature fits
// control.Config.OnOperationCreated.
func (m *operationMetrics) onCreated(ctx context.Context, _ core.Tx, op core.Operation) error {
	m.created.Add(ctx, 1, metric.WithAttributes(attribute.String("pigeon.operation.action", string(op.Action))))
	return nil
}

// onStatus records an Operation that reached a final status; its
// signature fits jobs.Config.OnOperationStatus.
func (m *operationMetrics) onStatus(ctx context.Context, _ core.Tx, op core.Operation) error {
	if !op.Status.IsTerminal() {
		return nil
	}
	attrs := metric.WithAttributes(
		attribute.String("pigeon.operation.action", string(op.Action)),
		attribute.String("pigeon.operation.status", string(op.Status)))
	m.ended.Add(ctx, 1, attrs)
	if !op.CreatedAt.IsZero() && !op.UpdatedAt.IsZero() {
		m.duration.Record(ctx, max(op.UpdatedAt.Sub(op.CreatedAt), 0).Seconds(), attrs)
	}
	return nil
}

// operationHook is the signature of the Operation hooks of control and
// jobs.
type operationHook = func(context.Context, core.Tx, core.Operation) error

// chainOperationHooks calls each non-nil hook in order and stops at the
// first error; nil if there is none.
func chainOperationHooks(hooks ...operationHook) operationHook {
	var hs []operationHook
	for _, h := range hooks {
		if h != nil {
			hs = append(hs, h)
		}
	}
	if len(hs) == 0 {
		return nil
	}
	return func(ctx context.Context, tx core.Tx, op core.Operation) error {
		for _, h := range hs {
			if err := h(ctx, tx, op); err != nil {
				return err
			}
		}
		return nil
	}
}
