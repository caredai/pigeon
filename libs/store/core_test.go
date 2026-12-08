package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store"
)

func newCoreStore(t *testing.T) *store.CoreStore {
	t.Helper()
	return store.NewCoreStore(newStore(t).Pool())
}

func TestCoreStoreRoundTrip(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "demo", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, HistoryRetention: 24 * time.Hour,
		Limits: core.ProjectLimits{
			MinCU: 0.25, MaxCU: 8, SuspendTimeoutMin: time.Minute, MaxBranches: 10, HistoryRetentionMax: 7 * 24 * time.Hour,
		},
		Defaults:  core.ProjectDefaults{Bounds: computeplan.Bounds{Min: 0.25, Max: 2}, SuspendTimeoutSeconds: 600},
		CreatedAt: now, UpdatedAt: now,
	}
	root := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: root.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	childTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, CreatedAt: now}
	child := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "dev", Kind: core.BranchStandard,
		ParentID: main.ID, CurrentTimelineID: childTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	if err := child.SetExpiry(time.Hour, now, false); err != nil {
		t.Fatal(err)
	}
	ep := core.Endpoint{
		ID: "ep-roundtrip", ProjectID: p.ID, BranchID: main.ID, Type: core.EndpointReadWrite,
		Bounds: computeplan.Bounds{Min: 0.25, Max: 2}, SuspendTimeoutSeconds: -1, State: core.ComputeInit,
		CreatedAt: now, UpdatedAt: now,
	}
	op := core.Operation{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, BranchID: child.ID, Action: core.ActionCreateTimeline,
		Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
	}

	err := s.InTx(ctx, func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &root) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateTimeline(ctx, &childTL) },
			func() error { return tx.CreateBranch(ctx, &child) },
			func() error { return tx.CopyBranchAccess(ctx, main.ID, child.ID, now) },
			func() error { return tx.CreateEndpoint(ctx, &ep) },
			func() error { return tx.CreateOperation(ctx, &op) },
		} {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	err = s.InTx(ctx, func(tx core.Tx) error {
		got, err := tx.LockProject(ctx, p.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, p) {
			t.Errorf("project:\n got %+v\nwant %+v", got, p)
		}
		b, err := tx.GetBranch(ctx, child.ID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(b, child) {
			t.Errorf("branch:\n got %+v\nwant %+v", b, child)
		}
		if has, err := tx.HasChildBranches(ctx, main.ID); err != nil || !has {
			t.Errorf("children: %v %v", has, err)
		}
		if c, err := tx.CountBranches(ctx, p.ID); err != nil || c != (core.BranchCounts{Total: 2, Unarchived: 2, Roots: 1}) {
			t.Errorf("counts: %+v %v", c, err)
		}
		eps, err := tx.ListEndpoints(ctx, p.ID, child.ID)
		if err != nil || len(eps) != 0 {
			t.Errorf("child endpoints: %v %v", eps, err)
		}
		eps, err = tx.ListEndpoints(ctx, p.ID, "")
		if err != nil || len(eps) != 1 || !reflect.DeepEqual(eps[0], ep) {
			t.Errorf("endpoints: %+v %v", eps, err)
		}
		ops, err := tx.ListUnfinishedOperations(ctx, p.ID)
		if err != nil || len(ops) != 1 || !reflect.DeepEqual(ops[0], op) {
			t.Errorf("operations: %+v %v", ops, err)
		}

		// Uniqueness maps to ErrAlreadyExists.
		dup := child
		dup.ID = uuid.Must(uuid.NewV7()).String()
		if err := tx.CreateBranch(ctx, &dup); !errors.Is(err, core.ErrAlreadyExists) {
			t.Errorf("duplicate name: %v", err)
		}
		return errors.New("rollback")
	})
	if err == nil || err.Error() != "rollback" {
		t.Fatal(err)
	}

	err = s.InTx(ctx, func(tx core.Tx) error {
		p.Name, p.UpdatedAt = "renamed", now.Add(time.Second)
		p.Limits.Suspended = true
		if err := tx.UpdateProject(ctx, &p); err != nil {
			return err
		}
		ep.Bounds, ep.UpdatedAt = computeplan.Bounds{Min: 1, Max: 4}, now.Add(time.Second)
		if err := tx.UpdateEndpointSettings(ctx, &ep); err != nil {
			return err
		}
		child.Name, child.ExpiresAt, child.TTL = "feature", nil, 0
		if err := tx.UpdateBranch(ctx, &child); err != nil {
			return err
		}
		if err := tx.SoftDeleteEndpoint(ctx, ep.ID, now); err != nil {
			return err
		}
		if err := tx.SoftDeleteEndpoint(ctx, ep.ID, now); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("delete twice: %v", err)
		}
		return tx.SoftDeleteBranch(ctx, child.ID, now)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetProject(ctx, p.ID)
		if err != nil || got.Name != "renamed" || !got.Limits.Suspended {
			t.Errorf("updated project: %+v %v", got, err)
		}
		if _, err := tx.GetBranch(ctx, child.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("deleted branch: %v", err)
		}
		if _, err := tx.GetEndpoint(ctx, ep.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("deleted endpoint: %v", err)
		}
		if _, err := tx.GetProject(ctx, "not-a-uuid"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("malformed ID: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An expired idempotency record that was not purged yet is taken over.
func TestCoreStoreIdempotencyTakeover(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	rec := core.IdempotencyRecord{
		Principal: "p", Key: "k", RequestHash: []byte{1}, Response: []byte(`{}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	put := func(r core.IdempotencyRecord) bool {
		t.Helper()
		var ok bool
		if err := s.InTx(ctx, func(tx core.Tx) error {
			var err error
			ok, err = tx.PutIdempotencyRecord(ctx, &r)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !put(rec) || put(rec) {
		t.Fatal("live key")
	}
	later := rec
	later.RequestHash, later.CreatedAt, later.ExpiresAt = []byte{2}, now.Add(time.Hour), now.Add(2*time.Hour)
	if !put(later) {
		t.Fatal("expired key not taken over")
	}
	err := s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetIdempotencyRecord(ctx, "p", "k", now.Add(time.Hour))
		if err != nil || got.RequestHash[0] != 2 {
			t.Errorf("record %+v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
