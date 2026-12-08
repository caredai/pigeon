package controltest

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// usageRow is a stored sample with its bookkeeping.
type usageRow struct {
	core.UsageSample
	received, aggregated time.Time
}

var ttSuffix = regexp.MustCompile(`-tt-[0-9a-f]{12}$`)

// InsertUsageSamples implements core.Tx, resolving samples like the store.
func (tx *Tx) InsertUsageSamples(_ context.Context, samples []core.UsageSample, receivedAt time.Time) (int, error) {
	if err := tx.write(); err != nil {
		return 0, err
	}
	n := 0
	for _, s := range samples {
		if slices.ContainsFunc(tx.st.usage, func(r usageRow) bool {
			return r.Source == s.Source && r.IdempotencyKey == s.IdempotencyKey
		}) {
			continue
		}
		r := usageRow{UsageSample: s, received: receivedAt}
		r.ProjectID, r.BranchID, r.EndpointID = "", "", ""
		if !s.Tenant.IsZero() {
			for _, p := range tx.st.projects {
				if p.TenantID == s.Tenant {
					r.ProjectID = p.ID
				}
			}
			if r.ProjectID != "" && !s.Timeline.IsZero() {
				for _, b := range tx.st.branches {
					if b.ProjectID == r.ProjectID && b.CurrentTimelineID == s.Timeline {
						r.BranchID = b.ID
					}
				}
			}
		}
		if s.EndpointID != "" {
			if e, ok := tx.st.endpoints[ttSuffix.ReplaceAllString(s.EndpointID, "")]; ok {
				r.EndpointID = e.ID
				if r.ProjectID == "" {
					r.ProjectID = e.ProjectID
				}
				if r.BranchID == "" {
					r.BranchID = e.BranchID
				}
			}
		}
		if r.ProjectID == "" {
			continue
		}
		tx.st.usageID++
		r.ID = tx.st.usageID
		tx.st.usage = append(tx.st.usage, r)
		n++
	}
	return n, nil
}

// ClaimUsageSamples implements core.Tx. The fake serializes
// transactions, so there is nothing to skip.
func (tx *Tx) ClaimUsageSamples(_ context.Context, cutoff time.Time, limit int) ([]core.UsageSample, error) {
	var out []core.UsageSample
	for _, r := range tx.st.usage {
		if len(out) >= limit {
			break
		}
		if !r.aggregated.IsZero() || !r.received.Before(cutoff) {
			continue
		}
		s := r.UsageSample
		s.Tenant = pgident.TenantID{}
		if t, ok := tx.st.timelines[s.Timeline.String()]; ok && !s.Timeline.IsZero() {
			s.Root = t.AncestorTimelineID.IsZero()
		}
		out = append(out, s)
	}
	return out, nil
}

// MarkUsageSamplesAggregated implements core.Tx.
func (tx *Tx) MarkUsageSamplesAggregated(_ context.Context, ids []int64, at time.Time) error {
	if err := tx.write(); err != nil {
		return err
	}
	for i := range tx.st.usage {
		if slices.Contains(ids, tx.st.usage[i].ID) {
			tx.st.usage[i].aggregated = at
		}
	}
	return nil
}

// PurgeUsage implements core.Tx.
func (tx *Tx) PurgeUsage(_ context.Context, before time.Time) (int, error) {
	if err := tx.write(); err != nil {
		return 0, err
	}
	n := len(tx.st.usage)
	tx.st.usage = slices.DeleteFunc(tx.st.usage, func(r usageRow) bool {
		return !r.aggregated.IsZero() && r.aggregated.Before(before)
	})
	n -= len(tx.st.usage)
	for id, m := range tx.st.webhooks {
		if m.Status != core.WebhookPending && m.FinishedAt.Before(before) {
			delete(tx.st.webhooks, id)
			n++
		}
	}
	return n, nil
}

// Usage returns the stored samples, aggregated or not, in ID order.
func (s *Store) Usage() []core.UsageSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]core.UsageSample, len(s.state.usage))
	for i, r := range s.state.usage {
		out[i] = r.UsageSample
	}
	return out
}

// EnqueueWebhookMessages implements core.Tx.
func (tx *Tx) EnqueueWebhookMessages(_ context.Context, msgs []core.WebhookMessage) error {
	if err := tx.write(); err != nil {
		return err
	}
	for _, m := range msgs {
		if _, ok := tx.st.webhooks[m.ID]; ok {
			return fmt.Errorf("%w: webhook message %s", core.ErrAlreadyExists, m.ID)
		}
		m.Status, m.Attempts, m.NextAttemptAt = core.WebhookPending, 0, m.CreatedAt
		m.Body = slices.Clone(m.Body)
		tx.st.webhooks[m.ID] = m
	}
	return nil
}

// ClaimWebhookMessages implements core.Tx.
func (tx *Tx) ClaimWebhookMessages(_ context.Context, now time.Time, lease time.Duration, limit int) ([]core.WebhookMessage, error) {
	if err := tx.write(); err != nil {
		return nil, err
	}
	var due []core.WebhookMessage
	for _, m := range tx.st.webhooks {
		if m.Status == core.WebhookPending && !m.NextAttemptAt.After(now) {
			due = append(due, m)
		}
	}
	slices.SortFunc(due, compareWebhooks)
	due = due[:min(len(due), limit)]
	for i := range due {
		m := tx.st.webhooks[due[i].ID]
		m.NextAttemptAt = now.Add(lease)
		tx.st.webhooks[m.ID] = m
		due[i] = m
	}
	return due, nil
}

// RecordWebhookAttempt implements core.Tx.
func (tx *Tx) RecordWebhookAttempt(_ context.Context, a core.WebhookAttempt) error {
	if err := tx.write(); err != nil {
		return err
	}
	m, ok := tx.st.webhooks[a.ID]
	if !ok || m.Status != core.WebhookPending {
		return notFound("pending webhook message", a.ID)
	}
	m.Attempts++
	switch {
	case a.Err == "":
		m.Status, m.FinishedAt, m.LastError = core.WebhookDelivered, a.At, ""
	case a.NextAttemptAt.IsZero():
		m.Status, m.LastError, m.FinishedAt = core.WebhookAbandoned, a.Err, a.At
	default:
		m.LastError, m.NextAttemptAt = a.Err, a.NextAttemptAt
	}
	tx.st.webhooks[a.ID] = m
	return nil
}

// GetWebhookMessage implements core.Tx.
func (tx *Tx) GetWebhookMessage(_ context.Context, id string) (core.WebhookMessage, error) {
	m, ok := tx.st.webhooks[id]
	if !ok {
		return core.WebhookMessage{}, notFound("webhook message", id)
	}
	return m, nil
}

// WebhookMessages returns every stored message, oldest first.
func (s *Store) WebhookMessages() []core.WebhookMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Collect(maps.Values(s.state.webhooks))
	slices.SortFunc(out, compareWebhooks)
	return out
}

// compareWebhooks orders oldest first.
func compareWebhooks(a, b core.WebhookMessage) int {
	if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}
