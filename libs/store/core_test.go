package store_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store"
	"github.com/caredai/pigeon/libs/store/db"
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
		SnapshotRestoredAt: &now,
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
		p.LogicalReplication, p.ProtectedChildPasswords = true, true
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
		if !got.LogicalReplication || !got.ProtectedChildPasswords {
			t.Errorf("project flags: %+v", got)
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
		b, deleted, err := tx.GetBranchWithDeleted(ctx, child.ID)
		if err != nil || !deleted || b.Name != "feature" {
			t.Errorf("deleted branch with deleted: %+v %v %v", b, deleted, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Logical replication cannot be turned off.
	err = s.InTx(ctx, func(tx core.Tx) error {
		off := p
		off.LogicalReplication, off.ProtectedChildPasswords = false, false
		if err := tx.UpdateProject(ctx, &off); err != nil {
			return err
		}
		got, err := tx.GetProject(ctx, p.ID)
		if err != nil || !got.LogicalReplication || got.ProtectedChildPasswords {
			t.Errorf("flags after turning off: %+v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Timeline lifecycle: creating -> ready (with the resolved branch
	// point) -> deleted.
	later := now.Add(time.Minute)
	err = s.InTx(ctx, func(tx core.Tx) error {
		tl, err := tx.GetTimeline(ctx, childTL.ID)
		if err != nil {
			return err
		}
		want := childTL
		want.State = core.TimelineCreating
		if !reflect.DeepEqual(tl, want) {
			t.Errorf("timeline:\n got %+v\nwant %+v", tl, want)
		}
		if err := tx.MarkTimelineReady(ctx, childTL.ID, 0x2000000); err != nil {
			return err
		}
		if err := tx.MarkTimelineReady(ctx, root.ID, 0x2000000); err != nil {
			return err
		}
		if err := tx.MarkTimelineReady(ctx, pgident.NewTimelineID(), 0); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("ready unknown: %v", err)
		}
		// Detaching clears the ancestor; the child timeline stays.
		detachedTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, AncestorLsn: 0x10, CreatedAt: now}
		if err := tx.CreateTimeline(ctx, &detachedTL); err != nil {
			return err
		}
		if err := tx.DetachTimeline(ctx, detachedTL.ID); err != nil {
			return err
		}
		if tl, err := tx.GetTimeline(ctx, detachedTL.ID); err != nil || !tl.AncestorTimelineID.IsZero() || tl.AncestorLsn != 0 {
			t.Errorf("detached timeline: %+v %v", tl, err)
		}
		if err := tx.DetachTimeline(ctx, pgident.NewTimelineID()); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("detach unknown: %v", err)
		}
		if err := tx.MarkTimelineDeleted(ctx, childTL.ID, now); err != nil {
			return err
		}
		if err := tx.MarkTimelineDeleted(ctx, childTL.ID, later); err != nil {
			t.Errorf("delete twice: %v", err)
		}
		if err := tx.PurgeProject(ctx, p.ID, later); !errors.Is(err, core.ErrFailedPrecondition) {
			t.Errorf("purge a live project: %v", err)
		}
		if err := tx.SoftDeleteProject(ctx, p.ID, later); err != nil {
			return err
		}
		return tx.PurgeProject(ctx, p.ID, later)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		tl, err := tx.GetTimeline(ctx, childTL.ID)
		if err != nil || tl.State != core.TimelineReady || tl.AncestorLsn != 0x2000000 ||
			tl.DeletedAt == nil || !tl.DeletedAt.Equal(now) {
			t.Errorf("child timeline: %+v %v", tl, err)
		}
		tl, err = tx.GetTimeline(ctx, root.ID)
		if err != nil || tl.State != core.TimelineReady || tl.AncestorLsn != 0 ||
			tl.DeletedAt == nil || !tl.DeletedAt.Equal(later) {
			t.Errorf("root timeline: %+v %v", tl, err)
		}
		if _, err := tx.GetTimeline(ctx, pgident.NewTimelineID()); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("unknown timeline: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// PurgeProject leaves tombstones of the project, its branches, endpoints
// and timelines, deletes its credentials, and is repeatable.
func TestCoreStorePurgeProject(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	newProject := func(name string) (core.Project, core.Branch, core.Endpoint) {
		p := core.Project{
			ID: uuid.Must(uuid.NewV7()).String(), Name: name, RegionID: "local", TenantID: pgident.NewTenantID(),
			PgVersion: 19, CreatedAt: now, UpdatedAt: now,
		}
		tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
		b := core.Branch{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
			CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
		}
		snapTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: tl.ID, AncestorLsn: 0x100, CreatedAt: now}
		snapOp := core.Operation{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, BranchID: b.ID, Action: core.ActionCreateSnapshot,
			Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
		}
		snap := core.Snapshot{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "s", SourceBranchID: b.ID,
			TimelineID: snapTL.ID, OperationID: snapOp.ID, CreatedAt: now, UpdatedAt: now,
		}
		ep := core.Endpoint{
			ID: "ep-" + name, ProjectID: p.ID, BranchID: b.ID, Type: core.EndpointReadWrite,
			Bounds: computeplan.Bounds{Min: 0.25, Max: 2}, SuspendTimeoutSeconds: -1, State: core.ComputeIdle,
			CreatedAt: now, UpdatedAt: now,
		}
		err := s.InTx(ctx, func(tx core.Tx) error {
			for _, f := range []func() error{
				func() error { return tx.CreateProject(ctx, &p) },
				func() error { return tx.CreateTimeline(ctx, &tl) },
				func() error { return tx.CreateBranch(ctx, &b) },
				func() error { return tx.CreateEndpoint(ctx, &ep) },
				func() error { return tx.CreateTimeline(ctx, &snapTL) },
				func() error { return tx.CreateOperation(ctx, &snapOp) },
				func() error { return tx.CreateSnapshot(ctx, &snap) },
				func() error {
					return tx.ReplaceBackupSchedules(ctx, b.ID, []core.BackupSchedule{{
						BranchID: b.ID, ProjectID: p.ID, Frequency: core.BackupDaily, Retention: time.Hour,
						NextAt: now, CreatedAt: now, UpdatedAt: now,
					}})
				},
				func() error { return tx.PutRole(ctx, b.ID, "owner", "SCRAM-SHA-256$4096:c2FsdA==$a:b", now) },
				func() error { return tx.PutRole(ctx, b.ID, "gone", "SCRAM-SHA-256$4096:c2FsdA==$a:b", now) },
				func() error { return tx.DeleteRole(ctx, b.ID, "gone", now) },
				func() error {
					return tx.CreateDatabase(ctx, b.ID, &core.Database{Name: "app", Owner: "owner", CreatedAt: now})
				},
				func() error {
					return tx.ReplaceIPAllowRules(ctx, p.ID, []core.IPAllowRule{{Pattern: "10.0.0.0/8"}}, now)
				},
				func() error {
					return tx.PutTenantShards(ctx, &core.TenantShards{
						TenantID: p.TenantID, UpdatedAt: now,
						Shards: []core.TenantShard{{NodeID: 1, PageserverURL: "postgres://no_user@ps-1:6400"}},
					})
				},
				func() error {
					return tx.PutTimelineSafekeepers(ctx, &core.TimelineSafekeepers{
						TenantID: p.TenantID, TimelineID: tl.ID, Generation: 1, UpdatedAt: now,
						Safekeepers: []core.TimelineSafekeeper{{NodeID: 1, Addr: "sk-1:5454"}},
					})
				},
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
		return p, b, ep
	}
	p, b, ep := newProject("old")
	recent, recentBranch, _ := newProject("recent")
	newProject("live")

	deleted := now.Add(time.Hour)
	err := s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.SoftDeleteProject(ctx, p.ID, now); err != nil {
			return err
		}
		return tx.SoftDeleteProject(ctx, recent.ID, deleted)
	})
	if err != nil {
		t.Fatal(err)
	}
	toPurge := func(before time.Time) []string {
		var ids []string
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			ps, err := tx.ListProjectsToPurge(ctx, before, 10)
			for _, p := range ps {
				ids = append(ids, p.ID)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := toPurge(deleted); !reflect.DeepEqual(got, []string{p.ID}) {
		t.Fatalf("to purge: %v", got)
	}
	if got := toPurge(deleted.Add(time.Second)); !reflect.DeepEqual(got, []string{p.ID, recent.ID}) {
		t.Fatalf("to purge later: %v", got)
	}

	purged := now.Add(2 * time.Hour)
	for range 2 {
		if err := s.InTx(ctx, func(tx core.Tx) error { return tx.PurgeProject(ctx, p.ID, purged) }); err != nil {
			t.Fatal(err)
		}
	}
	if got := toPurge(deleted.Add(time.Second)); !reflect.DeepEqual(got, []string{recent.ID}) {
		t.Fatalf("to purge after the purge: %v", got)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetProject(ctx, p.ID)
		if err != nil || got.PurgedAt == nil || !got.PurgedAt.Equal(purged) || got.Recoverable(now) {
			t.Errorf("project: %+v %v", got, err)
		}
		tl, err := tx.GetTimeline(ctx, b.CurrentTimelineID)
		if err != nil || tl.DeletedAt == nil {
			t.Errorf("timeline: %+v %v", tl, err)
		}
		if _, deleted, err := tx.GetBranchWithDeleted(ctx, b.ID); err != nil || !deleted {
			t.Errorf("branch: %v %v", deleted, err)
		}
		if _, err := tx.GetEndpoint(ctx, ep.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("endpoint: %v", err)
		}
		roles, err := tx.ListRoles(ctx, b.ID)
		if err != nil || len(roles) != 0 {
			t.Errorf("roles: %v %v", roles, err)
		}
		if gone, err := tx.ListDeletedRoles(ctx, b.ID); err != nil || len(gone) != 0 {
			t.Errorf("role tombstones: %v %v", gone, err)
		}
		if dbs, err := tx.ListDatabases(ctx, b.ID); err != nil || len(dbs) != 0 {
			t.Errorf("databases: %v %v", dbs, err)
		}
		if snaps, err := tx.ListSnapshots(ctx, p.ID); err != nil || len(snaps) != 0 {
			t.Errorf("snapshots: %v %v", snaps, err)
		}
		if ss, err := tx.ListBackupSchedules(ctx, b.ID); err != nil || len(ss) != 0 {
			t.Errorf("backup schedule: %v %v", ss, err)
		}
		if rules, err := tx.ListIPAllowRules(ctx, p.ID); err != nil || len(rules) != 0 {
			t.Errorf("allowlist: %v %v", rules, err)
		}
		if _, err := tx.GetTenantShards(ctx, p.TenantID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("shards: %v", err)
		}
		if _, err := tx.GetTimelineSafekeepers(ctx, b.CurrentTimelineID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("safekeepers: %v", err)
		}
		// The other projects keep theirs.
		if snaps, err := tx.ListSnapshots(ctx, recent.ID); err != nil || len(snaps) != 1 {
			t.Errorf("other snapshots: %v %v", snaps, err)
		}
		if rules, err := tx.ListIPAllowRules(ctx, recent.ID); err != nil || len(rules) != 1 {
			t.Errorf("other allowlist: %v %v", rules, err)
		}
		if _, err := tx.GetTenantShards(ctx, recent.TenantID); err != nil {
			t.Errorf("other shards: %v", err)
		}
		if _, err := tx.GetTimelineSafekeepers(ctx, recentBranch.CurrentTimelineID); err != nil {
			t.Errorf("other safekeepers: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// ListStaleOperations returns unfinished Operations of every project by
// age.
func TestCoreStoreStaleOperations(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "ops", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	newOp := func(at time.Time) core.Operation {
		return core.Operation{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Action: core.ActionTenantConfig,
			Status: core.OperationScheduling, CreatedAt: at, UpdatedAt: at,
		}
	}
	old, oldest, fresh, done := newOp(now.Add(-time.Hour)), newOp(now.Add(-2*time.Hour)), newOp(now), newOp(now.Add(-3*time.Hour))
	err := s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		for _, op := range []*core.Operation{&old, &oldest, &fresh, &done} {
			if err := tx.CreateOperation(ctx, op); err != nil {
				return err
			}
		}
		next := done
		if err := next.Transition(core.OperationSkipped, done.UpdatedAt); err != nil {
			return err
		}
		_, err := tx.UpdateOperationStatus(ctx, &next, core.OperationScheduling)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.ListStaleOperations(ctx, now.Add(-time.Minute), 10)
		if err != nil {
			return err
		}
		if len(got) != 2 || got[0].ID != oldest.ID || got[1].ID != old.ID {
			t.Errorf("stale: %+v", got)
		}
		if got, err := tx.ListStaleOperations(ctx, now.Add(-time.Minute), 1); err != nil || len(got) != 1 {
			t.Errorf("limit: %+v %v", got, err)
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

// Operations wait for earlier unfinished ones of their branch and for
// project-level ones; project-level ones wait for everything earlier.
func TestCoreStoreOperationOrdering(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "order", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	b1, b2 := uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
	newOp := func(branch string) core.Operation {
		return core.Operation{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, BranchID: branch, Action: core.ActionStartCompute,
			Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
		}
	}
	a, b, c, d := newOp(b1), newOp(b2), newOp(""), newOp(b1)
	d.DependsOn = a.ID
	err := s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		for _, op := range []*core.Operation{&a, &b, &c, &d} {
			if err := tx.CreateOperation(ctx, op); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(want map[*core.Operation]bool) {
		t.Helper()
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			for op, w := range want {
				got, err := tx.HasEarlierUnfinishedOperation(ctx, op)
				if err != nil {
					return err
				}
				if got != w {
					t.Errorf("operation on branch %q: waits %v, want %v", op.BranchID, got, w)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	move := func(op *core.Operation, to core.OperationStatus) bool {
		t.Helper()
		var ok bool
		err := s.InTx(ctx, func(tx core.Tx) error {
			from := op.Status
			next := *op
			if err := next.Transition(to, now.Add(time.Second)); err != nil {
				return err
			}
			var err error
			if ok, err = tx.UpdateOperationStatus(ctx, &next, from); err == nil && ok {
				*op = next
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	check(map[*core.Operation]bool{&a: false, &b: false, &c: true, &d: true})
	if !move(&a, core.OperationRunning) || !move(&a, core.OperationFinished) {
		t.Fatal("a did not finish")
	}
	// A stale compare-and-set loses.
	stale := a
	stale.Status = core.OperationRunning
	if move(&stale, core.OperationFailed) {
		t.Fatal("stale update applied")
	}
	check(map[*core.Operation]bool{&b: false, &c: true, &d: true})
	if !move(&b, core.OperationCancelled) {
		t.Fatal("b")
	}
	check(map[*core.Operation]bool{&c: false, &d: true})
	if !move(&c, core.OperationSkipped) {
		t.Fatal("c")
	}
	check(map[*core.Operation]bool{&d: false})

	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetOperation(ctx, p.ID, a.ID)
		if err != nil || got.Status != core.OperationFinished || !got.UpdatedAt.Equal(now.Add(time.Second)) || got.DependsOn != "" {
			t.Errorf("a: %+v %v", got, err)
		}
		if got, err := tx.GetOperation(ctx, p.ID, d.ID); err != nil || got.DependsOn != a.ID {
			t.Errorf("d depends on %q, want %s (%v)", got.DependsOn, a.ID, err)
		}
		// The state machine guards the write.
		bad := got
		bad.Status = core.OperationRunning
		if _, err := tx.UpdateOperationStatus(ctx, &bad, core.OperationFinished); err == nil {
			t.Error("finished → running accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The proxy and spec-pull lookups: endpoint by compute ID, the generation
// compare-and-set, admission counting, and branch access.
func TestCoreStoreComputeAccess(t *testing.T) {
	st := newStore(t)
	s := store.NewCoreStore(st.Pool())
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "access", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	devTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: tl.ID, CreatedAt: now}
	dev := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "dev", Kind: core.BranchStandard,
		ParentID: main.ID, CurrentTimelineID: devTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	bounds := computeplan.Bounds{Min: 0.25, Max: 1}
	epMain := core.Endpoint{ID: "ep-main", ProjectID: p.ID, BranchID: main.ID, Type: core.EndpointReadWrite, Bounds: bounds, State: core.ComputeInit, CreatedAt: now, UpdatedAt: now}
	epDev := core.Endpoint{ID: "ep-dev", ProjectID: p.ID, BranchID: dev.ID, Type: core.EndpointReadWrite, Bounds: bounds, State: core.ComputeInit, CreatedAt: now, UpdatedAt: now}
	err := s.InTx(ctx, func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &tl) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateTimeline(ctx, &devTL) },
			func() error { return tx.CreateBranch(ctx, &dev) },
			func() error { return tx.CreateEndpoint(ctx, &epMain) },
			func() error { return tx.CreateEndpoint(ctx, &epDev) },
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
	err = st.InTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		bid := uuid.MustParse(main.ID)
		if err := q.UpsertRole(ctx, db.UpsertRoleParams{BranchID: bid, Name: "owner", ScramVerifier: "SCRAM-SHA-256$4096:c2FsdA==$a:b", Now: now}); err != nil {
			return err
		}
		if _, err := q.UpsertDatabase(ctx, db.UpsertDatabaseParams{BranchID: bid, Name: "app", OwnerName: "owner", Now: now}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO ip_allow_rules (project_id, pattern, protected_branches_only, created_at)
			VALUES ($1, '10.0.0.0/8', false, $2), ($1, '192.168.1.1', true, $2)`, uuid.MustParse(p.ID), now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	err = s.InTx(ctx, func(tx core.Tx) error {
		for _, e := range []*core.Endpoint{&epMain, &epDev} {
			from := e.Generation
			if _, err := e.Transition(core.ComputeStarting, "c-"+e.ID, now); err != nil {
				return err
			}
			if ok, err := tx.TransitionEndpoint(ctx, e, from); err != nil || !ok {
				t.Errorf("transition %s: %v %v", e.ID, ok, err)
			}
		}
		// A stale generation loses.
		stale := epMain
		if ok, err := tx.TransitionEndpoint(ctx, &stale, 0); err != nil || ok {
			t.Errorf("stale transition: %v %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetEndpointByComputeID(ctx, "c-ep-main")
		if err != nil || !reflect.DeepEqual(got, epMain) {
			t.Errorf("by compute ID:\n got %+v %v\nwant %+v", got, err, epMain)
		}
		for _, id := range []string{"", "c-unknown"} {
			if _, err := tx.GetEndpointByComputeID(ctx, id); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("compute %q: %v", id, err)
			}
		}
		// Only the dev branch's compute counts.
		if n, err := tx.CountActiveComputes(ctx, p.ID); err != nil || n != 1 {
			t.Errorf("active computes: %d %v", n, err)
		}
		roles, err := tx.ListRoles(ctx, main.ID)
		if err != nil || len(roles) != 1 || roles[0].Name != "owner" || roles[0].SCRAMVerifier == "" {
			t.Errorf("roles: %+v %v", roles, err)
		}
		if r, err := tx.GetRole(ctx, main.ID, "owner"); err != nil || r != roles[0] {
			t.Errorf("role: %+v %v", r, err)
		}
		if _, err := tx.GetRole(ctx, main.ID, "nobody"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("missing role: %v", err)
		}
		dbs, err := tx.ListDatabases(ctx, main.ID)
		if err != nil || !reflect.DeepEqual(dbs, []core.Database{{Name: "app", Owner: "owner", CreatedAt: now}}) {
			t.Errorf("databases: %+v %v", dbs, err)
		}
		rules, err := tx.ListIPAllowRules(ctx, p.ID)
		want := []core.IPAllowRule{{Pattern: "10.0.0.0/8"}, {Pattern: "192.168.1.1", ProtectedBranchesOnly: true}}
		if err != nil || !reflect.DeepEqual(rules, want) {
			t.Errorf("rules: %+v %v", rules, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The sweeps list endpoints by state across projects.
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.ListEndpointsByState(ctx, []core.ComputeState{core.ComputeStarting, core.ComputeFailed}, 10)
		if err != nil || len(got) != 2 {
			t.Errorf("by state: %+v %v", got, err)
		}
		if got, err := tx.ListEndpointsByState(ctx, []core.ComputeState{core.ComputeStarting}, 1); err != nil || len(got) != 1 {
			t.Errorf("limit: %+v %v", got, err)
		}
		if got, err := tx.ListEndpointsByState(ctx, []core.ComputeState{core.ComputeIdle}, 10); err != nil || len(got) != 0 {
			t.Errorf("idle: %+v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The compute event log: a failed compute is suspended when a wake-up
	// replaces it, a suspended one when it reaches idle.
	err = s.InTx(ctx, func(tx core.Tx) error {
		for _, step := range []struct {
			to core.ComputeState
			id string
		}{
			{core.ComputeActive, "c-ep-main"},
			{core.ComputeFailed, "c-ep-main"},
			{core.ComputeStarting, "c2"},
			{core.ComputeActive, "c2"},
			{core.ComputeSuspending, "c2"},
			{core.ComputeIdle, ""},
		} {
			from := epMain.Generation
			if _, err := epMain.Transition(step.to, step.id, now); err != nil {
				return err
			}
			if ok, err := tx.TransitionEndpoint(ctx, &epMain, from); err != nil || !ok {
				return fmt.Errorf("to %s: %v %w", step.to, ok, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.Pool().Query(ctx, `SELECT compute_id, kind, coalesce(cu, 0) FROM compute_events
		WHERE endpoint_id = 'ep-main' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	for rows.Next() {
		var id, kind string
		var cu float64
		if err := rows.Scan(&id, &kind, &cu); err != nil {
			t.Fatal(err)
		}
		events = append(events, fmt.Sprintf("%s %s %g", kind, id, cu))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"start c-ep-main 0.25", "suspend c-ep-main 0", "start c2 0.25", "suspend c2 0"}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("events %v, want %v", events, want)
	}

	// A deleted endpoint is not found by its compute ID.
	err = s.InTx(ctx, func(tx core.Tx) error { return tx.SoftDeleteEndpoint(ctx, epDev.ID, now) })
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		if _, err := tx.GetEndpointByComputeID(ctx, "c-ep-dev"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("deleted endpoint: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Roles and databases are tombstoned, inherited with their tombstones, and
// come back when created again; the IP allowlist is replaced as a whole.
func TestCoreStoreRolesDatabasesAllowlist(t *testing.T) {
	st := newStore(t)
	s := store.NewCoreStore(st.Pool())
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	later := now.Add(time.Hour)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "roles", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	childTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: tl.ID, CreatedAt: now}
	child := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "child", Kind: core.BranchStandard,
		ParentID: main.ID, CurrentTimelineID: childTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	const v1, v2 = "SCRAM-SHA-256$4096:c2FsdA==$a:b", "SCRAM-SHA-256$4096:c2FsdA==$c:d"
	err := s.InTx(ctx, func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &tl) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.PutRole(ctx, main.ID, "alice", v1, now) },
			func() error { return tx.PutRole(ctx, main.ID, "bob", v1, now) },
			func() error {
				return tx.CreateDatabase(ctx, main.ID, &core.Database{Name: "app", Owner: "alice", CreatedAt: now})
			},
			func() error {
				return tx.CreateDatabase(ctx, main.ID, &core.Database{Name: "old", Owner: "bob", CreatedAt: now})
			},
			// A password reset keeps created_at.
			func() error { return tx.PutRole(ctx, main.ID, "alice", v2, later) },
			func() error { return tx.DeleteDatabase(ctx, main.ID, "old", later) },
			func() error { return tx.DeleteRole(ctx, main.ID, "bob", later) },
		} {
			if err := f(); err != nil {
				return err
			}
		}
		if err := tx.CreateDatabase(ctx, main.ID, &core.Database{Name: "app", Owner: "alice", CreatedAt: later}); !errors.Is(err, core.ErrAlreadyExists) {
			t.Errorf("duplicate database: %v", err)
		}
		if err := tx.DeleteRole(ctx, main.ID, "bob", later); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("delete deleted role: %v", err)
		}
		if err := tx.DeleteDatabase(ctx, main.ID, "nothing", later); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("delete missing database: %v", err)
		}
		if err := tx.CreateTimeline(ctx, &childTL); err != nil {
			return err
		}
		if err := tx.CreateBranch(ctx, &child); err != nil {
			return err
		}
		if err := tx.CopyBranchAccess(ctx, main.ID, child.ID, later); err != nil {
			return err
		}
		return tx.ReplaceIPAllowRules(ctx, p.ID, []core.IPAllowRule{{Pattern: "10.0.0.0/8"}, {Pattern: "1.2.3.4-1.2.3.9", ProtectedBranchesOnly: true}}, now)
	})
	if err != nil {
		t.Fatal(err)
	}

	check := func(branchID string, wantRoles []core.Role, wantDBs []core.Database) {
		t.Helper()
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			roles, err := tx.ListRoles(ctx, branchID)
			if err != nil || !reflect.DeepEqual(roles, wantRoles) {
				t.Errorf("roles of %s:\n got %+v %v\nwant %+v", branchID, roles, err, wantRoles)
			}
			if n, err := tx.CountRoles(ctx, branchID); err != nil || n != len(wantRoles) {
				t.Errorf("count roles of %s: %d %v", branchID, n, err)
			}
			if _, err := tx.GetRole(ctx, branchID, "bob"); !errors.Is(err, core.ErrNotFound) {
				t.Errorf("deleted role: %v", err)
			}
			if gone, err := tx.ListDeletedRoles(ctx, branchID); err != nil || !reflect.DeepEqual(gone, []string{"bob"}) {
				t.Errorf("deleted roles of %s: %v %v", branchID, gone, err)
			}
			dbs, err := tx.ListDatabases(ctx, branchID)
			if err != nil || !reflect.DeepEqual(dbs, wantDBs) {
				t.Errorf("databases of %s:\n got %+v %v\nwant %+v", branchID, dbs, err, wantDBs)
			}
			if d, err := tx.GetDatabase(ctx, branchID, "app"); err != nil || d != wantDBs[0] {
				t.Errorf("database app of %s: %+v %v", branchID, d, err)
			}
			if gone, err := tx.ListDeletedDatabases(ctx, branchID); err != nil || !reflect.DeepEqual(gone, []string{"old"}) {
				t.Errorf("deleted databases of %s: %v %v", branchID, gone, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(main.ID, []core.Role{{Name: "alice", SCRAMVerifier: v2, CreatedAt: now, UpdatedAt: later}},
		[]core.Database{{Name: "app", Owner: "alice", CreatedAt: now}})
	check(child.ID, []core.Role{{Name: "alice", SCRAMVerifier: v2, CreatedAt: later, UpdatedAt: later}},
		[]core.Database{{Name: "app", Owner: "alice", CreatedAt: later}})

	// Creating a deleted name again clears its tombstone.
	err = s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.PutRole(ctx, main.ID, "bob", v1, later); err != nil {
			return err
		}
		if err := tx.CreateDatabase(ctx, main.ID, &core.Database{Name: "old", Owner: "bob", CreatedAt: later}); err != nil {
			return err
		}
		r, err := tx.GetRole(ctx, main.ID, "bob")
		if err != nil || r.CreatedAt != later {
			t.Errorf("recreated role: %+v %v", r, err)
		}
		if gone, err := tx.ListDeletedRoles(ctx, main.ID); err != nil || len(gone) != 0 {
			t.Errorf("deleted roles after recreate: %v %v", gone, err)
		}
		if gone, err := tx.ListDeletedDatabases(ctx, main.ID); err != nil || len(gone) != 0 {
			t.Errorf("deleted databases after recreate: %v %v", gone, err)
		}
		rules, err := tx.ListIPAllowRules(ctx, p.ID)
		want := []core.IPAllowRule{{Pattern: "1.2.3.4-1.2.3.9", ProtectedBranchesOnly: true}, {Pattern: "10.0.0.0/8"}}
		if err != nil || !reflect.DeepEqual(rules, want) {
			t.Errorf("rules: %+v %v", rules, err)
		}
		if err := tx.ReplaceIPAllowRules(ctx, p.ID, nil, later); err != nil {
			return err
		}
		if rules, err := tx.ListIPAllowRules(ctx, p.ID); err != nil || len(rules) != 0 {
			t.Errorf("cleared rules: %+v %v", rules, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreStoreRecoverProject(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "r", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	if err := in(func(tx core.Tx) error { return tx.CreateProject(ctx, &p) }); err != nil {
		t.Fatal(err)
	}
	if err := in(func(tx core.Tx) error { return tx.RecoverProject(ctx, p.ID, now) }); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("recover a live project: %v", err)
	}
	later := now.Add(time.Hour)
	err := in(func(tx core.Tx) error {
		if err := tx.SoftDeleteProject(ctx, p.ID, now); err != nil {
			return err
		}
		if err := tx.RecoverProject(ctx, p.ID, later); err != nil {
			return err
		}
		got, err := tx.GetProject(ctx, p.ID)
		if err != nil || got.IsDeleted() || !got.UpdatedAt.Equal(later) {
			t.Errorf("recovered: %+v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = in(func(tx core.Tx) error {
		if err := tx.SoftDeleteProject(ctx, p.ID, later); err != nil {
			return err
		}
		return tx.PurgeProject(ctx, p.ID, later)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := in(func(tx core.Tx) error { return tx.RecoverProject(ctx, p.ID, later) }); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("recover a purged project: %v", err)
	}
}

func TestCoreStoreExpiredBranches(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "x", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	branch := func(name, parent string, ttl time.Duration) core.Branch {
		b := core.Branch{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: name, Kind: core.BranchStandard,
			ParentID: parent, CurrentTimelineID: pgident.NewTimelineID(), Default: parent == "", CreatedAt: now, UpdatedAt: now,
		}
		if err := b.SetExpiry(ttl, now, false); err != nil {
			t.Fatal(err)
		}
		return b
	}
	main := branch("main", "", 0)
	a := branch("a", main.ID, time.Hour)
	b := branch("b", main.ID, time.Hour)
	c := branch("c", b.ID, 0) // makes b a parent, which the sweep skips
	d := branch("d", main.ID, 3*time.Hour)
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	err := in(func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		for _, br := range []*core.Branch{&main, &a, &b, &c, &d} {
			tl := core.Timeline{ID: br.CurrentTimelineID, ProjectID: p.ID, CreatedAt: now}
			if err := tx.CreateTimeline(ctx, &tl); err != nil {
				return err
			}
			if err := tx.CreateBranch(ctx, br); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	expired := func(limit int) []string {
		t.Helper()
		var ids []string
		err := in(func(tx core.Tx) error {
			bs, err := tx.ListExpiredBranches(ctx, now.Add(2*time.Hour), limit)
			for _, br := range bs {
				ids = append(ids, br.ID)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := expired(10); !slices.Equal(got, []string{a.ID}) {
		t.Errorf("with a child: %v", got)
	}
	if err := in(func(tx core.Tx) error { return tx.SoftDeleteBranch(ctx, c.ID, now) }); err != nil {
		t.Fatal(err)
	}
	if got := expired(10); !slices.Equal(got, []string{a.ID, b.ID}) {
		t.Errorf("without the child: %v", got)
	}
	if got := expired(1); !slices.Equal(got, []string{a.ID}) {
		t.Errorf("limit: %v", got)
	}
	if err := in(func(tx core.Tx) error { return tx.SoftDeleteProject(ctx, p.ID, now) }); err != nil {
		t.Fatal(err)
	}
	if got := expired(10); len(got) != 0 {
		t.Errorf("deleted project: %v", got)
	}
}

func TestCoreStoreBranchRestore(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "r", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	root := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	oldTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, AncestorLsn: 0x100, CreatedAt: now}
	newTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, CreatedAt: now.Add(time.Second)}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: root.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	dev := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "dev", Kind: core.BranchStandard,
		ParentID: main.ID, CurrentTimelineID: oldTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	childTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: oldTL.ID, AncestorLsn: 0x200, CreatedAt: now}
	child := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "child", Kind: core.BranchStandard,
		ParentID: dev.ID, CurrentTimelineID: childTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	op := core.Operation{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, BranchID: dev.ID, Action: core.ActionRestoreBranch,
		Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
	}
	r := core.BranchRestore{
		OperationID: op.ID, ProjectID: p.ID, BranchID: dev.ID, SourceBranchID: main.ID,
		OldTimelineID: oldTL.ID, NewTimelineID: newTL.ID, CreatedAt: now,
	}
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	err := in(func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &root) },
			func() error { return tx.CreateTimeline(ctx, &oldTL) },
			func() error { return tx.CreateTimeline(ctx, &newTL) },
			func() error { return tx.CreateTimeline(ctx, &childTL) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateBranch(ctx, &dev) },
			func() error { return tx.CreateBranch(ctx, &child) },
			func() error { return tx.CreateOperation(ctx, &op) },
			func() error { return tx.CreateBranchRestore(ctx, &r) },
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

	err = in(func(tx core.Tx) error {
		got, err := tx.GetBranchRestore(ctx, op.ID)
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Errorf("restore:\n got %+v %v\nwant %+v", got, err, r)
		}
		if _, err := tx.GetBranchRestore(ctx, uuid.Must(uuid.NewV7()).String()); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("unknown restore: %v", err)
		}
		if ok, err := tx.IsRestoredTimeline(ctx, r.NewTimelineID); err != nil || !ok {
			t.Errorf("restored timeline: %v %v", ok, err)
		}
		if ok, err := tx.IsRestoredTimeline(ctx, r.OldTimelineID); err != nil || ok {
			t.Errorf("replaced timeline: %v %v", ok, err)
		}
		// orphans checks both orphan queries: the timelines dev owns, and
		// the sweep's list with its owners.
		later := now.Add(time.Hour)
		orphans := func(step string, before time.Time, devOwns []pgident.TimelineID, sweep map[pgident.TimelineID]string) {
			t.Helper()
			tls, err := tx.ListBranchOrphanedTimelines(ctx, dev.ID)
			var ids []pgident.TimelineID
			for _, tl := range tls {
				ids = append(ids, tl.ID)
			}
			if err != nil || !slices.Equal(ids, devOwns) {
				t.Errorf("%s: dev owns %v %v, want %v", step, ids, err, devOwns)
			}
			all, err := tx.ListOrphanedTimelines(ctx, before, 10)
			got := map[pgident.TimelineID]string{}
			for _, o := range all {
				got[o.ID] = o.BranchID
			}
			if err != nil || !maps.Equal(got, sweep) {
				t.Errorf("%s: sweep %v %v, want %v", step, got, err, sweep)
			}
		}
		// The old timeline is still current; the new one belongs to an
		// unfinished restore.
		orphans("unfinished restore", later, nil, map[pgident.TimelineID]string{})
		// A failed restore leaves its timeline behind, owned by the
		// branch; the grace period hides it while it is young.
		failed := op
		if err := failed.Transition(core.OperationFailed, now); err != nil {
			return err
		}
		if _, err := tx.UpdateOperationStatus(ctx, &failed, core.OperationScheduling); err != nil {
			return err
		}
		orphans("failed restore", later, []pgident.TimelineID{newTL.ID}, map[pgident.TimelineID]string{newTL.ID: dev.ID})
		orphans("grace period", newTL.CreatedAt, []pgident.TimelineID{newTL.ID}, map[pgident.TimelineID]string{})

		swapped := dev
		swapped.CurrentTimelineID, swapped.UpdatedAt = newTL.ID, now.Add(time.Minute)
		// The swap of a restore from a snapshot records its time.
		restoredAt := now.Add(time.Minute)
		swapped.SnapshotRestoredAt = &restoredAt
		if err := tx.SwapBranchTimeline(ctx, &swapped, newTL.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("swap from the wrong timeline: %v", err)
		}
		if err := tx.SwapBranchTimeline(ctx, &swapped, oldTL.ID); err != nil {
			return err
		}
		if err := tx.MoveChildBranches(ctx, dev.ID, main.ID, now); err != nil {
			return err
		}
		if b, err := tx.GetBranch(ctx, dev.ID); err != nil || b.CurrentTimelineID != newTL.ID || b.ParentID != main.ID ||
			b.SnapshotRestoredAt == nil || !b.SnapshotRestoredAt.Equal(restoredAt) {
			t.Errorf("dev after the swap: %+v %v", b, err)
		}
		if b, err := tx.GetBranch(ctx, child.ID); err != nil || b.ParentID != main.ID {
			t.Errorf("moved child: %+v %v", b, err)
		}
		// The replaced timeline still has a child timeline.
		orphans("swapped", later, nil, map[pgident.TimelineID]string{})
		// Deleting the child branch orphans its timeline, owned by it;
		// once that is gone, the replaced timeline is dev's orphan.
		if err := tx.SoftDeleteBranch(ctx, child.ID, now); err != nil {
			return err
		}
		orphans("child deleted", later, nil, map[pgident.TimelineID]string{childTL.ID: child.ID})
		if err := tx.MarkTimelineDeleted(ctx, childTL.ID, now); err != nil {
			return err
		}
		orphans("child timeline deleted", later, []pgident.TimelineID{oldTL.ID}, map[pgident.TimelineID]string{oldTL.ID: dev.ID})
		tls, err := tx.ListBranchOrphanedTimelines(ctx, dev.ID)
		if err != nil || len(tls) != 1 || tls[0].AncestorLsn != 0x100 || tls[0].AncestorTimelineID != root.ID {
			t.Errorf("orphan: %+v %v", tls, err)
		}
		if err := tx.MarkTimelineDeleted(ctx, oldTL.ID, now); err != nil {
			return err
		}
		orphans("replaced timeline deleted", later, nil, map[pgident.TimelineID]string{})
		// A deleted branch's current timeline is its orphan, unless the
		// project is deleted too: the purge deletes the tenant.
		if err := tx.SoftDeleteBranch(ctx, dev.ID, now); err != nil {
			return err
		}
		orphans("dev deleted", later, []pgident.TimelineID{newTL.ID}, map[pgident.TimelineID]string{newTL.ID: dev.ID})
		if err := tx.SoftDeleteProject(ctx, p.ID, now); err != nil {
			return err
		}
		orphans("project deleted", later, nil, map[pgident.TimelineID]string{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreStoreTimeTravelComputes(t *testing.T) {
	st := newStore(t)
	s := store.NewCoreStore(st.Pool())
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "tt", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	ep := core.Endpoint{
		ID: "ep-tt", ProjectID: p.ID, BranchID: main.ID, Type: core.EndpointReadWrite,
		Bounds: computeplan.Bounds{Min: 0.25, Max: 1}, State: core.ComputeInit, CreatedAt: now, UpdatedAt: now,
	}
	mk := func(id string, lsn pgident.Lsn, at time.Time) core.TimeTravelCompute {
		return core.TimeTravelCompute{
			ComputeID: id, EndpointID: ep.ID, ProjectID: p.ID, BranchID: main.ID, TimelineID: tl.ID,
			Lsn: lsn, RuntimeKey: core.TimeTravelRuntimeKey(ep.ID, tl.ID, lsn), CreatedAt: at,
		}
	}
	a, b := mk("compute-a", 0x2000000, now.Add(time.Minute)), mk("compute-b", 0x3000000, now)
	err := s.InTx(ctx, func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &tl) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateEndpoint(ctx, &ep) },
			func() error { return tx.CreateTimeTravelCompute(ctx, &a) },
			func() error { return tx.CreateTimeTravelCompute(ctx, &b) },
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
	dup := mk("compute-c", a.Lsn, now)
	if err := s.InTx(ctx, func(tx core.Tx) error { return tx.CreateTimeTravelCompute(ctx, &dup) }); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate point: %v", err)
	}
	err = s.InTx(ctx, func(tx core.Tx) error {
		if got, err := tx.GetTimeTravelCompute(ctx, a.ComputeID); err != nil || !reflect.DeepEqual(got, a) {
			t.Errorf("get:\n got %+v %v\nwant %+v", got, err, a)
		}
		if got, err := tx.GetTimeTravelComputeAt(ctx, ep.ID, tl.ID, b.Lsn); err != nil || got.ComputeID != b.ComputeID {
			t.Errorf("get at: %+v %v", got, err)
		}
		if _, err := tx.GetTimeTravelComputeAt(ctx, ep.ID, tl.ID, 0x4000000); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("unknown point: %v", err)
		}
		list, err := tx.ListTimeTravelComputes(ctx, 10)
		if err != nil || len(list) != 2 || list[0].ComputeID != b.ComputeID {
			t.Errorf("list: %+v %v", list, err)
		}
		if list, err := tx.ListTimeTravelComputes(ctx, 1); err != nil || len(list) != 1 {
			t.Errorf("list limit: %+v %v", list, err)
		}
		if err := tx.DeleteTimeTravelCompute(ctx, a.ComputeID); err != nil {
			return err
		}
		if err := tx.DeleteTimeTravelCompute(ctx, a.ComputeID); err != nil {
			t.Errorf("repeated delete: %v", err)
		}
		if _, err := tx.GetTimeTravelCompute(ctx, a.ComputeID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("deleted: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Deleting the endpoint takes its computes' rows with it.
	err = st.InTx(ctx, func(tx pgx.Tx, _ *db.Queries) error {
		_, err := tx.Exec(ctx, `DELETE FROM endpoints WHERE id = $1`, ep.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		_, err := tx.GetTimeTravelCompute(ctx, b.ComputeID)
		return err
	})
	if !errors.Is(err, core.ErrNotFound) {
		t.Errorf("after endpoint delete: %v", err)
	}
}

func TestCoreStoreArchivableBranches(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "arch", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	root := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	var tls []*core.Timeline
	branch := func(name string, protected bool) core.Branch {
		tl := &root
		if name != "main" {
			tl = &core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, AncestorTimelineID: root.ID, AncestorLsn: 0x1000000, CreatedAt: now}
		}
		tls = append(tls, tl)
		return core.Branch{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: name, Kind: core.BranchStandard,
			CurrentTimelineID: tl.ID, Default: name == "main", Protected: protected, CreatedAt: now, UpdatedAt: now,
		}
	}
	main, a, prot, busy := branch("main", false), branch("a", false), branch("prot", true), branch("busy", false)
	for _, b := range []*core.Branch{&a, &prot, &busy} {
		b.ParentID = main.ID
	}
	ep := core.Endpoint{
		ID: "ep-busy", ProjectID: p.ID, BranchID: busy.ID, Type: core.EndpointReadWrite,
		Bounds: computeplan.Bounds{Min: 0.25, Max: 1}, State: core.ComputeInit, CreatedAt: now, UpdatedAt: now,
	}
	err := s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.CreateProject(ctx, &p); err != nil {
			return err
		}
		for i, b := range []*core.Branch{&main, &a, &prot, &busy} {
			if err := tx.CreateTimeline(ctx, tls[i]); err != nil {
				return err
			}
			if err := tx.MarkTimelineReady(ctx, tls[i].ID, tls[i].AncestorLsn); err != nil {
				return err
			}
			if err := tx.CreateBranch(ctx, b); err != nil {
				return err
			}
		}
		if err := tx.CreateEndpoint(ctx, &ep); err != nil {
			return err
		}
		from := ep.Generation
		if _, err := ep.Transition(core.ComputeStarting, "compute-busy", now); err != nil {
			return err
		}
		_, err := tx.TransitionEndpoint(ctx, &ep, from)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f := core.ArchivableFilter{CreatedBefore: now.Add(time.Hour), IdleSince: now.Add(time.Hour), Limit: 10}
	list := func(f core.ArchivableFilter) []string {
		t.Helper()
		var ids []string
		err := s.ReadTx(ctx, func(tx core.Tx) error {
			bs, err := tx.ListArchivableBranches(ctx, f)
			for _, b := range bs {
				ids = append(ids, b.Name)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	// main has unarchived children, prot is protected, busy runs a compute.
	if got := list(f); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("archivable %v", got)
	}
	if got := list(core.ArchivableFilter{CreatedBefore: now, IdleSince: now.Add(time.Hour), Limit: 10}); len(got) != 0 {
		t.Fatalf("too young: %v", got)
	}
	if got := list(core.ArchivableFilter{CreatedBefore: now.Add(time.Hour), IdleSince: now.Add(time.Hour), BranchID: busy.ID, Limit: 10}); len(got) != 0 {
		t.Fatalf("busy: %v", got)
	}

	err = s.InTx(ctx, func(tx core.Tx) error { return tx.SetTimelineArchived(ctx, a.CurrentTimelineID, true) })
	if err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		b, err := tx.GetBranch(ctx, a.ID)
		if err != nil {
			return err
		}
		tl, err := tx.GetTimeline(ctx, a.CurrentTimelineID)
		if !b.Archived || !tl.Archived {
			t.Errorf("archived: branch %v timeline %v", b.Archived, tl.Archived)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := list(f); len(got) != 0 {
		t.Fatalf("after archiving a: %v", got)
	}
	err = s.InTx(ctx, func(tx core.Tx) error { return tx.SetTimelineArchived(ctx, pgident.NewTimelineID(), true) })
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("unknown timeline: %v", err)
	}
}

func TestCoreStoreMaintenance(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	window := &core.MaintenanceWindow{Weekdays: []int{6, 7}, Start: 3 * time.Hour, End: 4*time.Hour + 30*time.Minute}
	project := func(name string, w *core.MaintenanceWindow) (core.Project, core.Branch) {
		p := core.Project{
			ID: uuid.Must(uuid.NewV7()).String(), Name: name, RegionID: "local", TenantID: pgident.NewTenantID(),
			PgVersion: 19, MaintenanceWindow: w, CreatedAt: now, UpdatedAt: now,
		}
		tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
		b := core.Branch{
			ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
			CurrentTimelineID: tl.ID, Default: true, CreatedAt: now, UpdatedAt: now,
		}
		err := s.InTx(ctx, func(tx core.Tx) error {
			return errors.Join(tx.CreateProject(ctx, &p), tx.CreateTimeline(ctx, &tl), tx.CreateBranch(ctx, &b))
		})
		if err != nil {
			t.Fatal(err)
		}
		return p, b
	}
	// started creates an endpoint of b and starts its compute from image
	// at the given time.
	started := func(p core.Project, b core.Branch, id string, maxCU computeplan.CU, image string, at time.Time) {
		ep := core.Endpoint{
			ID: id, ProjectID: p.ID, BranchID: b.ID, Type: core.EndpointReadOnly,
			Bounds: computeplan.Bounds{Min: 0.25, Max: maxCU}, State: core.ComputeInit, CreatedAt: now, UpdatedAt: now,
		}
		err := s.InTx(ctx, func(tx core.Tx) error {
			if err := tx.CreateEndpoint(ctx, &ep); err != nil {
				return err
			}
			for _, next := range []core.ComputeState{core.ComputeStarting, core.ComputeActive} {
				from := ep.Generation
				ep.ImageVersion = image
				if _, err := ep.Transition(next, "compute-"+id, at); err != nil {
					return err
				}
				if ok, err := tx.TransitionEndpoint(ctx, &ep, from); err != nil || !ok {
					return fmt.Errorf("transition %s: %v %w", next, ok, err)
				}
			}
			got, err := tx.GetEndpoint(ctx, id)
			if err != nil || got.ImageVersion != image || !got.LastStartedAt.Equal(at) {
				t.Errorf("endpoint %s: image %q started %v, %v", id, got.ImageVersion, got.LastStartedAt, err)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	pw, bw := project("windowed", window)
	pOld, bOld := project("old", nil)
	pNew, bNew := project("current", nil)
	pBig, bBig := project("big", nil)
	pIdle, _ := project("idle", nil)
	month := 30 * 24 * time.Hour
	started(pw, bw, "ep-windowed", 2, "compute:v1", now.Add(-month))
	started(pOld, bOld, "ep-old", 16, "", now.Add(-month))
	started(pNew, bNew, "ep-current", 2, "compute:v2", now.Add(-month))
	started(pBig, bBig, "ep-big", 32, "compute:v1", now.Add(-month))

	err := s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetProject(ctx, pw.ID)
		if err != nil || !reflect.DeepEqual(got.MaintenanceWindow, window) || got.MaintenanceScheduledFor != nil {
			t.Errorf("windowed project: %+v %v", got, err)
		}
		got, err = tx.GetProject(ctx, pOld.ID)
		if err != nil || got.MaintenanceWindow != nil {
			t.Errorf("project without a window: %+v %v", got, err)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	candidates := func(f core.MaintenanceFilter) []string {
		t.Helper()
		var ids []string
		if err := s.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			ids, err = tx.ListMaintenanceCandidates(ctx, f)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	f := core.MaintenanceFilter{Image: "compute:v2", MaxCU: core.MaintenanceMaxCU, StartedBefore: now.Add(-28 * 24 * time.Hour), Limit: 10}
	// The current image, a compute above 16 CU and a project without a
	// running compute are left out; an unrecorded image counts as old.
	if got, want := candidates(f), []string{pw.ID, pOld.ID}; !slices.Equal(got, want) {
		t.Fatalf("candidates %v, want %v", got, want)
	}
	if got := candidates(core.MaintenanceFilter{Image: "compute:v2", MaxCU: 16, StartedBefore: now.Add(-month - time.Second), Limit: 10}); len(got) != 0 {
		t.Fatalf("too recent: %v", got)
	}
	if got := candidates(core.MaintenanceFilter{Image: "compute:v2", MaxCU: 16, StartedBefore: now, Limit: 1}); len(got) != 1 {
		t.Fatalf("limit: %v", got)
	}

	// A scheduled project stays a candidate without eligible computes, and
	// setting the schedule leaves UpdatedAt alone.
	at := now.Add(4 * 24 * time.Hour)
	err = s.InTx(ctx, func(tx core.Tx) error {
		if err := tx.SetMaintenanceScheduledFor(ctx, pIdle.ID, &at); err != nil {
			return err
		}
		got, err := tx.GetProject(ctx, pIdle.ID)
		if err != nil || got.MaintenanceScheduledFor == nil || !got.MaintenanceScheduledFor.Equal(at) || !got.UpdatedAt.Equal(now) {
			t.Errorf("scheduled: %+v %v", got, err)
		}
		if err := tx.SetMaintenanceScheduledFor(ctx, uuid.Must(uuid.NewV7()).String(), &at); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("unknown project: %v", err)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := candidates(f); !slices.Equal(got, []string{pw.ID, pOld.ID, pIdle.ID}) {
		t.Fatalf("candidates with a schedule: %v", got)
	}

	// UpdateProject writes the window; nil goes back to the default.
	err = s.InTx(ctx, func(tx core.Tx) error {
		pw.MaintenanceWindow = nil
		if err := tx.UpdateProject(ctx, &pw); err != nil {
			return err
		}
		if err := tx.SetMaintenanceScheduledFor(ctx, pIdle.ID, nil); err != nil {
			return err
		}
		got, err := tx.GetProject(ctx, pw.ID)
		if err != nil || got.MaintenanceWindow != nil {
			t.Errorf("window cleared: %+v %v", got, err)
		}
		got, err = tx.GetProject(ctx, pIdle.ID)
		if err != nil || got.MaintenanceScheduledFor != nil {
			t.Errorf("schedule cleared: %+v %v", got, err)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreStoreSchemaCopies(t *testing.T) {
	s := newCoreStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p := core.Project{
		ID: uuid.Must(uuid.NewV7()).String(), Name: "so", RegionID: "local", TenantID: pgident.NewTenantID(),
		PgVersion: 19, CreatedAt: now, UpdatedAt: now,
	}
	mainTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	schemaTL := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: now}
	main := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "main", Kind: core.BranchStandard,
		CurrentTimelineID: mainTL.ID, Default: true, CreatedAt: now, UpdatedAt: now,
	}
	so := core.Branch{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, Name: "schema", Kind: core.BranchSchemaOnly,
		CurrentTimelineID: schemaTL.ID, CreatedAt: now, UpdatedAt: now,
	}
	op := core.Operation{
		ID: uuid.Must(uuid.NewV7()).String(), ProjectID: p.ID, BranchID: so.ID, Action: core.ActionCreateSchemaBranch,
		Status: core.OperationScheduling, CreatedAt: now, UpdatedAt: now,
	}
	cp := core.SchemaCopy{BranchID: so.ID, OperationID: op.ID, ProjectID: p.ID, SourceBranchID: main.ID, CreatedAt: now}
	in := func(fn func(tx core.Tx) error) error { return s.InTx(ctx, fn) }
	err := in(func(tx core.Tx) error {
		for _, f := range []func() error{
			func() error { return tx.CreateProject(ctx, &p) },
			func() error { return tx.CreateTimeline(ctx, &mainTL) },
			func() error { return tx.CreateTimeline(ctx, &schemaTL) },
			func() error { return tx.CreateBranch(ctx, &main) },
			func() error { return tx.CreateBranch(ctx, &so) },
			func() error { return tx.CreateOperation(ctx, &op) },
			func() error { return tx.CreateSchemaCopy(ctx, &cp) },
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
	if err := in(func(tx core.Tx) error { return tx.CreateSchemaCopy(ctx, &cp) }); !errors.Is(err, core.ErrAlreadyExists) {
		t.Errorf("duplicate: %v", err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetSchemaCopy(ctx, so.ID)
		if err != nil || !reflect.DeepEqual(got, cp) {
			t.Errorf("get: %+v %v", got, err)
		}
		if _, err := tx.GetSchemaCopyByCompute(ctx, "compute-x"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("by unknown compute: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	started, loaded := now.Add(time.Minute), now.Add(2*time.Minute)
	cp.SourceTimelineID, cp.SourceLsn = mainTL.ID, 0x3000000
	cp.SourceComputeID, cp.TargetComputeID, cp.RoleVerifier = "compute-src", "compute-dst", "SCRAM-SHA-256$x"
	cp.LoadStartedAt, cp.LoadedAt = &started, &loaded
	if err := in(func(tx core.Tx) error { return tx.UpdateSchemaCopy(ctx, &cp) }); err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		for _, id := range []string{"compute-src", "compute-dst"} {
			got, err := tx.GetSchemaCopyByCompute(ctx, id)
			if err != nil || !reflect.DeepEqual(got, cp) || !got.Initialized() {
				t.Errorf("by %s: %+v %v", id, got, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Updating a branch without a copy reports ErrNotFound.
	bad := cp
	bad.SourceLsn = 0
	bad.SourceTimelineID = pgident.TimelineID{}
	bad.BranchID = main.ID
	if err := in(func(tx core.Tx) error { return tx.UpdateSchemaCopy(ctx, &bad) }); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("update a missing copy: %v", err)
	}
	finished := now.Add(3 * time.Minute)
	cp.FinishedAt, cp.RoleVerifier = &finished, ""
	if err := in(func(tx core.Tx) error { return tx.UpdateSchemaCopy(ctx, &cp) }); err != nil {
		t.Fatal(err)
	}
	err = s.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetSchemaCopy(ctx, so.ID)
		if err != nil || !reflect.DeepEqual(got, cp) {
			t.Errorf("finished: %+v %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
