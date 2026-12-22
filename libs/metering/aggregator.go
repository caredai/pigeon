package metering

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
	"uuid"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/caredai/pigeon/libs/core"
	meteringv1 "github.com/caredai/pigeon/libs/proto/gen/pigeon/metering/v1"
)

// TypeUsageBatch is the webhook type of a usage batch.
const TypeUsageBatch = "usage.batch"

// Defaults for the zero fields of AggregatorConfig.
const (
	DefaultBatchSize = 10000
	DefaultRetention = 7 * 24 * time.Hour
)

// AggregatorConfig configures an Aggregator.
type AggregatorConfig struct {
	Store core.Store
	// BatchSize caps the samples one transaction counts; a run goes on
	// until fewer are left.
	BatchSize int
	// Retention is how long counted samples and finished webhook messages
	// are kept; a negative value keeps them forever.
	Retention time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

// Aggregator counts stored usage samples into usage.batch webhook
// messages. Runs may overlap: each transaction claims samples no other
// holds, so every sample is counted once.
type Aggregator struct {
	cfg AggregatorConfig
}

// NewAggregator checks cfg and returns an Aggregator.
func NewAggregator(cfg AggregatorConfig) (*Aggregator, error) {
	if cfg.Store == nil {
		return nil, errors.New("metering: Store is required")
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.Retention == 0 {
		cfg.Retention = DefaultRetention
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Aggregator{cfg: cfg}, nil
}

// Run counts the samples received before it started, then purges what
// the retention lets go. It returns how many batches it wrote.
func (a *Aggregator) Run(ctx context.Context) (int, error) {
	cutoff := a.cfg.Now()
	batches := 0
	for {
		n, claimed, err := a.once(ctx, cutoff)
		batches += n
		if err != nil {
			return batches, err
		}
		if claimed < a.cfg.BatchSize {
			break
		}
	}
	if a.cfg.Retention > 0 {
		err := a.cfg.Store.InTx(ctx, func(tx core.Tx) error {
			_, err := tx.PurgeUsage(ctx, cutoff.Add(-a.cfg.Retention))
			return err
		})
		if err != nil {
			return batches, err
		}
	}
	return batches, nil
}

// once counts one claim of samples in one transaction.
func (a *Aggregator) once(ctx context.Context, cutoff time.Time) (batches, claimed int, err error) {
	err = a.cfg.Store.InTx(ctx, func(tx core.Tx) error {
		samples, err := tx.ClaimUsageSamples(ctx, cutoff, a.cfg.BatchSize)
		if err != nil {
			return err
		}
		claimed = len(samples)
		if claimed == 0 {
			return nil
		}
		now := a.cfg.Now()
		perProject := Aggregate(samples)
		sizes, err := tx.ListSnapshotSizes(ctx, slices.Collect(maps.Keys(perProject)))
		if err != nil {
			return err
		}
		AddSnapshotStorage(perProject, sizes, now)
		msgs := make([]core.WebhookMessage, 0, len(perProject))
		for _, project := range slices.Sorted(maps.Keys(perProject)) {
			events := perProject[project]
			if total, ok := projectStorageTotal(events); ok {
				if err := tx.SetProjectStorageUsed(ctx, project, total); err != nil {
					return err
				}
			}
			m, err := UsageBatchMessage(project, events, now)
			if err != nil {
				return err
			}
			msgs = append(msgs, m)
		}
		if err := tx.EnqueueWebhookMessages(ctx, msgs); err != nil {
			return err
		}
		ids := make([]int64, len(samples))
		for i, s := range samples {
			ids[i] = s.ID
		}
		batches = len(msgs)
		return tx.MarkUsageSamplesAggregated(ctx, ids, now)
	})
	if err != nil {
		return 0, claimed, fmt.Errorf("metering: aggregate: %w", err)
	}
	return batches, claimed, nil
}

// projectStorageTotal sums a project's storage gauge events (root, child,
// history and snapshot storage) when the batch carries at least one
// pageserver storage gauge.
func projectStorageTotal(events []*meteringv1.UsageEvent) (int64, bool) {
	var total int64
	hasPageserver := false
	for _, e := range events {
		switch e.GetMetric() {
		case meteringv1.Metric_METRIC_ROOT_STORAGE_BYTES,
			meteringv1.Metric_METRIC_CHILD_STORAGE_BYTES,
			meteringv1.Metric_METRIC_HISTORY_BYTES:
			hasPageserver = true
			if v := int64(e.GetValue()); v > 0 {
				total += v
			}
		case meteringv1.Metric_METRIC_SNAPSHOT_STORAGE_BYTES:
			if v := int64(e.GetValue()); v > 0 {
				total += v
			}
		}
	}
	return total, hasPageserver
}

// UsageBatchMessage wraps a project's events in a usage.batch webhook
// message whose ID is the batch ID.
func UsageBatchMessage(projectID string, events []*meteringv1.UsageEvent, now time.Time) (core.WebhookMessage, error) {
	id := uuid.NewV7().String()
	b := &meteringv1.UsageBatch{}
	b.SetBatchId(id)
	b.SetProjectId(projectID)
	b.SetCreateTime(timestamppb.New(now))
	b.SetEvents(events)
	body, err := Envelope(TypeUsageBatch, now, b)
	if err != nil {
		return core.WebhookMessage{}, err
	}
	return core.WebhookMessage{ID: id, Type: TypeUsageBatch, Body: body, CreatedAt: now}, nil
}

// TypeOperationStatus is the webhook type of an Operation status change.
// Its data is the pigeon.operation.v1.Operation as written.
const TypeOperationStatus = "operation.status"

// OperationStatusMessage is the webhook for op having moved to its current
// status. Each change gets its own message ID; receivers order the changes
// of one Operation by update_time.
func OperationStatusMessage(op proto.Message, now time.Time) (core.WebhookMessage, error) {
	id := uuid.NewV7().String()
	body, err := Envelope(TypeOperationStatus, now, op)
	if err != nil {
		return core.WebhookMessage{}, err
	}
	return core.WebhookMessage{ID: id, Type: TypeOperationStatus, Body: body, CreatedAt: now}, nil
}

// TypeMaintenanceScheduled is the webhook type of a maintenance notice.
// Its data is a pigeon.metering.v1.MaintenanceScheduled.
const TypeMaintenanceScheduled = "maintenance.scheduled"

// MaintenanceScheduledMessage is the notice that maintenance will restart
// the endpoints of a project in the window from start to end.
func MaintenanceScheduledMessage(projectID string, start, end time.Time, endpointIDs []string, now time.Time) (core.WebhookMessage, error) {
	return MaintenanceNoticeMessage(projectID, start, end, endpointIDs, false, false, now)
}

// MaintenanceNoticeMessage builds a maintenance.scheduled webhook with
// optional urgent and manual_restart_required flags.
func MaintenanceNoticeMessage(projectID string, start, end time.Time, endpointIDs []string, urgent, manualRestart bool, now time.Time) (core.WebhookMessage, error) {
	id := uuid.NewV7().String()
	m := &meteringv1.MaintenanceScheduled{}
	m.SetProjectId(projectID)
	m.SetScheduledFor(timestamppb.New(start))
	m.SetEndTime(timestamppb.New(end))
	m.SetEndpointIds(endpointIDs)
	if urgent {
		m.SetUrgent(true)
	}
	if manualRestart {
		m.SetManualRestartRequired(true)
	}
	body, err := Envelope(TypeMaintenanceScheduled, now, m)
	if err != nil {
		return core.WebhookMessage{}, err
	}
	return core.WebhookMessage{ID: id, Type: TypeMaintenanceScheduled, Body: body, CreatedAt: now}, nil
}

// TypeMaintenanceCancelled is the webhook type of a withdrawn
// maintenance schedule.
const TypeMaintenanceCancelled = "maintenance.cancelled"

// MaintenanceCancelledMessage is the notice that the maintenance of a
// project scheduled for scheduledFor was withdrawn, for reason.
func MaintenanceCancelledMessage(projectID string, scheduledFor time.Time, reason meteringv1.MaintenanceCancelled_Reason, now time.Time) (core.WebhookMessage, error) {
	id := uuid.NewV7().String()
	m := &meteringv1.MaintenanceCancelled{}
	m.SetProjectId(projectID)
	m.SetScheduledFor(timestamppb.New(scheduledFor))
	m.SetReason(reason)
	body, err := Envelope(TypeMaintenanceCancelled, now, m)
	if err != nil {
		return core.WebhookMessage{}, err
	}
	return core.WebhookMessage{ID: id, Type: TypeMaintenanceCancelled, Body: body, CreatedAt: now}, nil
}

// Envelope is the Standard Webhooks payload {"type", "timestamp", "data"}
// with data in protobuf JSON.
func Envelope(typ string, at time.Time, data proto.Message) ([]byte, error) {
	raw, err := protojson.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("metering: %s payload: %w", typ, err)
	}
	return json.Marshal(struct {
		Type      string          `json:"type"`
		Timestamp time.Time       `json:"timestamp"`
		Data      json.RawMessage `json:"data"`
	}{typ, at.UTC(), raw})
}
