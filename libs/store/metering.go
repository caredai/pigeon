package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// usageRow is one element of InsertUsageSamples' JSON input; the field
// names are the columns of the query's jsonb_to_recordset.
type usageRow struct {
	Source         string     `json:"source"`
	IdempotencyKey string     `json:"idempotency_key"`
	Metric         string     `json:"metric"`
	TenantID       string     `json:"tenant_id"`
	TimelineID     string     `json:"timeline_id"`
	EndpointID     string     `json:"endpoint_id"`
	StartTime      *time.Time `json:"start_time"`
	At             time.Time  `json:"at"`
	Value          int64      `json:"value"`
}

// InsertUsageSamples implements core.Tx.
func (t *Tx) InsertUsageSamples(ctx context.Context, samples []core.UsageSample, receivedAt time.Time) (int, error) {
	if len(samples) == 0 {
		return 0, nil
	}
	rows := make([]usageRow, len(samples))
	for i, s := range samples {
		r := usageRow{
			Source: string(s.Source), IdempotencyKey: s.IdempotencyKey, Metric: s.Metric,
			EndpointID: s.EndpointID, At: s.At.UTC(), Value: s.Value,
		}
		if !s.Tenant.IsZero() {
			r.TenantID = s.Tenant.String()
		}
		if !s.Timeline.IsZero() {
			r.TimelineID = s.Timeline.String()
		}
		if s.Incremental() {
			st := s.StartTime.UTC()
			r.StartTime = &st
		}
		rows[i] = r
	}
	body, err := json.Marshal(rows)
	if err != nil {
		return 0, fmt.Errorf("store: usage samples: %w", err)
	}
	n, err := t.q.InsertUsageSamples(ctx, db.InsertUsageSamplesParams{ReceivedAt: receivedAt, Samples: body})
	if err != nil {
		return 0, mapErr(err, "insert usage samples")
	}
	return int(n), nil
}

// ClaimUsageSamples implements core.Tx.
func (t *Tx) ClaimUsageSamples(ctx context.Context, cutoff time.Time, limit int) ([]core.UsageSample, error) {
	rows, err := t.q.ClaimUsageSamples(ctx, db.ClaimUsageSamplesParams{Cutoff: cutoff, Batch: int32(min(limit, 1<<30))})
	if err != nil {
		return nil, mapErr(err, "claim usage samples")
	}
	out := make([]core.UsageSample, 0, len(rows))
	for _, r := range rows {
		s := core.UsageSample{
			ID: r.ID, Source: core.UsageSource(r.Source), IdempotencyKey: r.IdempotencyKey, Metric: r.Metric,
			ProjectID: r.ProjectID.String(), EndpointID: derefString(r.EndpointID), Root: r.Root,
			At: r.At, Value: r.Value,
		}
		if r.BranchID != nil {
			s.BranchID = r.BranchID.String()
		}
		if r.TimelineID != nil {
			id, err := pgident.ParseTimelineID(*r.TimelineID)
			if err != nil {
				return nil, fmt.Errorf("store: usage sample %d: %w", r.ID, err)
			}
			s.Timeline = id
		}
		if r.StartTime != nil {
			s.StartTime = *r.StartTime
		}
		out = append(out, s)
	}
	return out, nil
}

// MarkUsageSamplesAggregated implements core.Tx.
func (t *Tx) MarkUsageSamplesAggregated(ctx context.Context, ids []int64, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	return mapErr(t.q.MarkUsageSamplesAggregated(ctx, db.MarkUsageSamplesAggregatedParams{At: &at, Ids: ids}),
		"mark %d usage samples aggregated", len(ids))
}

// PurgeUsage implements core.Tx.
func (t *Tx) PurgeUsage(ctx context.Context, before time.Time) (int, error) {
	a, err := t.q.PurgeUsageSamples(ctx, &before)
	if err != nil {
		return 0, mapErr(err, "purge usage samples")
	}
	b, err := t.q.PurgeWebhookMessages(ctx, &before)
	if err != nil {
		return 0, mapErr(err, "purge webhook messages")
	}
	return int(a + b), nil
}

// EnqueueWebhookMessages implements core.Tx.
func (t *Tx) EnqueueWebhookMessages(ctx context.Context, msgs []core.WebhookMessage) error {
	for _, m := range msgs {
		id, err := parseID("webhook message", m.ID)
		if err != nil {
			return err
		}
		if err := t.q.EnqueueWebhookMessage(ctx, db.EnqueueWebhookMessageParams{
			ID: id, Type: m.Type, Body: m.Body, CreatedAt: m.CreatedAt,
		}); err != nil {
			return mapErr(err, "enqueue webhook message %s", m.ID)
		}
	}
	return nil
}

// ClaimWebhookMessages implements core.Tx.
func (t *Tx) ClaimWebhookMessages(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]core.WebhookMessage, error) {
	rows, err := t.q.ClaimWebhookMessages(ctx, db.ClaimWebhookMessagesParams{
		LeaseUntil: now.Add(lease), Now: now, Batch: int32(min(limit, 1<<30)),
	})
	if err != nil {
		return nil, mapErr(err, "claim webhook messages")
	}
	out := make([]core.WebhookMessage, len(rows))
	for i, r := range rows {
		out[i] = toWebhookMessage(r)
	}
	// UPDATE ... RETURNING does not keep the subquery's order.
	sortWebhookMessages(out)
	return out, nil
}

// RecordWebhookAttempt implements core.Tx.
func (t *Tx) RecordWebhookAttempt(ctx context.Context, a core.WebhookAttempt) error {
	id, err := parseID("webhook message", a.ID)
	if err != nil {
		return err
	}
	var n int64
	if a.Err == "" {
		n, err = t.q.RecordWebhookDelivered(ctx, db.RecordWebhookDeliveredParams{At: &a.At, ID: id})
	} else {
		p := db.RecordWebhookFailedParams{LastError: a.Err, At: a.At, ID: id}
		if !a.NextAttemptAt.IsZero() {
			p.NextAttemptAt = &a.NextAttemptAt
		}
		n, err = t.q.RecordWebhookFailed(ctx, p)
	}
	return affected(n, err, "pending webhook message %s", a.ID)
}

// GetWebhookMessage implements core.Tx.
func (t *Tx) GetWebhookMessage(ctx context.Context, id string) (core.WebhookMessage, error) {
	uid, err := parseID("webhook message", id)
	if err != nil {
		return core.WebhookMessage{}, err
	}
	r, err := t.q.GetWebhookMessage(ctx, uid)
	if err != nil {
		return core.WebhookMessage{}, mapErr(err, "webhook message %s", id)
	}
	return toWebhookMessage(r), nil
}

func toWebhookMessage(r db.WebhookMessage) core.WebhookMessage {
	m := core.WebhookMessage{
		ID: r.ID.String(), Type: r.Type, Body: r.Body, CreatedAt: r.CreatedAt,
		Status: core.WebhookStatus(r.Status), Attempts: int(r.Attempts), NextAttemptAt: r.NextAttemptAt,
		LastError: r.LastError,
	}
	if r.FinishedAt != nil {
		m.FinishedAt = *r.FinishedAt
	}
	return m
}

// sortWebhookMessages orders by creation, then ID (UUIDv7: creation
// order too).
func sortWebhookMessages(ms []core.WebhookMessage) {
	slices.SortFunc(ms, func(a, b core.WebhookMessage) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}
