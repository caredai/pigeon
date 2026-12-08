package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func TestCoreStoreUsage(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "usage", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	root := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	child := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, AncestorLsn: 0x1000000, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: root.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	ep := core.Endpoint{
		ID: "ep-usage", ProjectID: p.ID, BranchID: main.ID, Type: core.EndpointReadWrite,
		Bounds: computeplan.Bounds{Min: 0.25, Max: 1}, State: core.ComputeInit, CreatedAt: now, UpdatedAt: now,
	}
	err := s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		for _, tl := range []*core.Timeline{&root, &child} {
			if err := tx.CreateTimeline(ctx, tl); err != nil {
				return err
			}
		}
		if err := tx.CreateBranch(ctx, &main); err != nil {
			return err
		}
		return tx.CreateEndpoint(ctx, &ep)
	})
	if err != nil {
		t.Fatal(err)
	}

	start := now.Add(-time.Minute)
	samples := []core.UsageSample{
		{Source: core.UsageSourcePageserver, IdempotencyKey: "a", Metric: core.MetricTimelineLogicalSize, Tenant: p.TenantID, Timeline: root.ID, At: now, Value: 10},
		{Source: core.UsageSourcePageserver, IdempotencyKey: "b", Metric: core.MetricWrittenSizeSinceParent, Tenant: p.TenantID, Timeline: child.ID, At: now, Value: 5},
		{Source: core.UsageSourceProxy, IdempotencyKey: "a", Metric: core.MetricProxyIOBytes, EndpointID: ep.ID, StartTime: start, At: now, Value: 7},
		{Source: core.UsageSourceAutoscaler, IdempotencyKey: "c", Metric: core.MetricEffectiveComputeSeconds, EndpointID: ep.ID + "-tt-0123456789ab", StartTime: start, At: now, Value: 3},
		// Unknown tenant and endpoint: dropped.
		{Source: core.UsageSourcePageserver, IdempotencyKey: "d", Metric: core.MetricTimelineLogicalSize, Tenant: pgident.NewTenantID(), Timeline: root.ID, At: now, Value: 1},
		{Source: core.UsageSourceProxy, IdempotencyKey: "e", Metric: core.MetricProxyIOBytes, EndpointID: "ep-nope", StartTime: start, At: now, Value: 1},
		// A repeat within the push.
		{Source: core.UsageSourceProxy, IdempotencyKey: "a", Metric: core.MetricProxyIOBytes, EndpointID: ep.ID, StartTime: start, At: now, Value: 7},
	}
	insert := func(at time.Time) int {
		t.Helper()
		var n int
		if err := s.InTx(ctx, func(tx core.Tx) error {
			var err error
			n, err = tx.InsertUsageSamples(ctx, samples, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := insert(now); n != 4 {
		t.Fatalf("inserted %d, want 4", n)
	}
	if n := insert(now.Add(time.Second)); n != 0 {
		t.Fatalf("repeat inserted %d", n)
	}

	var claimed []core.UsageSample
	err = s.InTx(ctx, func(tx core.Tx) error {
		// Received at now: not before a cutoff of now.
		if got, err := tx.ClaimUsageSamples(ctx, now, 10); err != nil || len(got) != 0 {
			return errors.Join(err, errors.New("claimed samples at the cutoff"))
		}
		var err error
		claimed, err = tx.ClaimUsageSamples(ctx, now.Add(time.Second), 10)
		if err != nil {
			return err
		}
		ids := make([]int64, len(claimed))
		for i, c := range claimed {
			ids[i] = c.ID
		}
		return tx.MarkUsageSamplesAggregated(ctx, ids, now)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 4 || !slices.IsSortedFunc(claimed, func(a, b core.UsageSample) int { return int(a.ID - b.ID) }) {
		t.Fatalf("claimed %+v", claimed)
	}
	got := map[string]core.UsageSample{}
	for _, c := range claimed {
		got[string(c.Source)+"/"+c.IdempotencyKey] = c
		if c.ProjectID != p.ID {
			t.Errorf("%s: project %s", c.IdempotencyKey, c.ProjectID)
		}
	}
	if r := got["pageserver/a"]; !r.Root || r.BranchID != main.ID || r.Timeline != root.ID || r.Incremental() || !r.At.Equal(now) || r.Value != 10 {
		t.Errorf("root sample %+v", r)
	}
	if r := got["pageserver/b"]; r.Root || r.BranchID != "" || r.Timeline != child.ID {
		t.Errorf("child sample %+v", r)
	}
	if r := got["proxy/a"]; r.EndpointID != ep.ID || r.BranchID != main.ID || !r.StartTime.Equal(start) || r.Value != 7 {
		t.Errorf("proxy sample %+v", r)
	}
	if r := got["autoscaler/c"]; r.EndpointID != ep.ID || r.Value != 3 {
		t.Errorf("time travel sample %+v", r)
	}
	err = s.InTx(ctx, func(tx core.Tx) error {
		if got, err := tx.ClaimUsageSamples(ctx, now.Add(time.Hour), 10); err != nil || len(got) != 0 {
			return errors.Join(err, errors.New("claimed aggregated samples"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The outbox.
	m1 := core.WebhookMessage{ID: uuid.Must(uuid.NewV7()).String(), Type: "usage.batch", Body: []byte(`{"a":1}`), CreatedAt: now}
	m2 := core.WebhookMessage{ID: uuid.Must(uuid.NewV7()).String(), Type: "usage.batch", Body: []byte(`{"a":2}`), CreatedAt: now.Add(time.Second)}
	var first, second []core.WebhookMessage
	err = s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.EnqueueWebhookMessages(ctx, []core.WebhookMessage{m2, m1}); err != nil {
			return err
		}
		var err error
		first, err = tx.ClaimWebhookMessages(ctx, now.Add(time.Second), time.Minute, 10)
		if err != nil {
			return err
		}
		// Leased: nothing due until the lease ends.
		second, err = tx.ClaimWebhookMessages(ctx, now.Add(2*time.Second), time.Minute, 10)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID != m1.ID || first[1].ID != m2.ID || string(first[0].Body) != `{"a":1}` ||
		first[0].Status != core.WebhookPending || !first[0].NextAttemptAt.Equal(now.Add(time.Second+time.Minute)) || len(second) != 0 {
		t.Fatalf("claims %+v, %+v", first, second)
	}
	at := now.Add(5 * time.Second)
	err = s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.RecordWebhookAttempt(ctx, core.WebhookAttempt{ID: m1.ID, At: at}); err != nil {
			return err
		}
		if err := tx.RecordWebhookAttempt(ctx, core.WebhookAttempt{ID: m2.ID, At: at, Err: "503", NextAttemptAt: at.Add(time.Minute)}); err != nil {
			return err
		}
		// m1 is no longer pending.
		if err := tx.RecordWebhookAttempt(ctx, core.WebhookAttempt{ID: m1.ID, At: at}); !errors.Is(err, core.ErrNotFound) {
			return errors.Join(err, errors.New("recorded a finished message"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func(id string) core.WebhookMessage {
		t.Helper()
		var m core.WebhookMessage
		if err := s.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			m, err = tx.GetWebhookMessage(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := read(m1.ID); m.Status != core.WebhookDelivered || m.Attempts != 1 || !m.FinishedAt.Equal(at) {
		t.Fatalf("m1 %+v", m)
	}
	if m := read(m2.ID); m.Status != core.WebhookPending || m.Attempts != 1 || m.LastError != "503" || !m.NextAttemptAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("m2 %+v", m)
	}
	err = s.InTx(ctx, func(tx core.Tx) error {
		return tx.RecordWebhookAttempt(ctx, core.WebhookAttempt{ID: m2.ID, At: at, Err: "gone"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if m := read(m2.ID); m.Status != core.WebhookAbandoned || m.Attempts != 2 || !m.FinishedAt.Equal(at) {
		t.Fatalf("m2 %+v", m)
	}

	// Purge: the four aggregated samples and both finished messages.
	var purged int
	err = s.InTx(ctx, func(tx core.Tx) error {
		var err error
		purged, err = tx.PurgeUsage(ctx, at.Add(time.Second))
		return err
	})
	if err != nil || purged != 6 {
		t.Fatalf("purged %d, %v", purged, err)
	}
}
