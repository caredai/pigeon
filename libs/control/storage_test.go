package control_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

func runStorageOp(t *testing.T, ops *control.StorageOps, op core.Operation) error {
	t.Helper()
	h, ok := ops.OperationHandlers()[op.Action]
	if !ok {
		t.Fatalf("no handler for %s", op.Action)
	}
	return h.HandleOperation(context.Background(), op)
}

func opFor(ops []core.Operation, a core.OperationAction) core.Operation {
	i := slices.IndexFunc(ops, func(op core.Operation) bool { return op.Action == a })
	if i < 0 {
		panic("no " + string(a))
	}
	return ops[i]
}

func TestStorageCreateTimelines(t *testing.T) {
	e := newEnv(t)
	st := controltest.NewStorage()
	ops := control.NewStorageOps(e.store, st, control.StorageOpsConfig{})
	res := e.newProject(t)
	p := res.Project
	create := opFor(res.Operations, core.ActionCreateTimeline)

	// Root: tenant with the retention, bootstrap timeline; repeatable.
	for range 2 {
		if err := runStorageOp(t, ops, create); err != nil {
			t.Fatal(err)
		}
	}
	if cfg, ok := st.Tenant(p.TenantID); !ok || cfg.HistoryRetention != 24*time.Hour {
		t.Fatalf("tenant %+v %v", cfg, ok)
	}
	if tl, ok := st.Timeline(p.TenantID, res.Branch.CurrentTimelineID); !ok || tl.PgVersion != p.PgVersion || !tl.AncestorTimelineID.IsZero() {
		t.Fatalf("root timeline %+v %v", tl, ok)
	}
	if got, _ := e.store.Timeline(res.Branch.CurrentTimelineID); got.State != core.TimelineReady {
		t.Fatalf("root state %+v", got)
	}
	// The second run saw the timeline ready and did not call storage.
	if calls := st.Calls(); !slices.Equal(calls, []string{"CreateTenant", "CreateTimeline"}) {
		t.Fatalf("calls %v", calls)
	}

	// Child from head: the LSN storage chose is recorded.
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	// A crash after the storage call: storage has the timeline, the store
	// still says creating, and the head has moved on since. The retry
	// records the original branch point.
	branchedAt := st.Head
	_, err = st.CreateTimeline(context.Background(), p.TenantID, core.TimelineSpec{
		ID: br.Branch.CurrentTimelineID, AncestorTimelineID: res.Branch.CurrentTimelineID,
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Head = 0x2000000
	child := opFor(br.Operations, core.ActionCreateTimeline)
	if err := runStorageOp(t, ops, child); err != nil {
		t.Fatal(err)
	}
	got, _ := e.store.Timeline(br.Branch.CurrentTimelineID)
	if got.State != core.TimelineReady || got.AncestorLsn != branchedAt || got.AncestorTimelineID != res.Branch.CurrentTimelineID {
		t.Fatalf("child %+v", got)
	}

	// Child at an LSN beyond the history is rejected for good.
	e.store.FinishOperations()
	br2, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: p.ID, ParentLsn: st.Head + 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, ops, opFor(br2.Operations, core.ActionCreateTimeline)); !core.IsOperationFailure(err) {
		t.Fatalf("future LSN: %v", err)
	}
	if got, _ := e.store.Timeline(br2.Branch.CurrentTimelineID); got.State != core.TimelineCreating {
		t.Fatalf("rejected child %+v", got)
	}
	// The branch point was leased first; the branch from the head was not.
	if lsn, ok := st.Lease(res.Branch.CurrentTimelineID); !ok || lsn != 0x2000001 {
		t.Fatalf("lease %s %v", lsn, ok)
	}

	// Transient storage errors are retried, not failed.
	e.store.FinishOperations()
	br3, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	st.Err = func(string) error { return errors.New("503") }
	err = runStorageOp(t, ops, opFor(br3.Operations, core.ActionCreateTimeline))
	if err == nil || core.IsOperationFailure(err) || errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("transient: %v", err)
	}
	st.Err = nil
	if err := runStorageOp(t, ops, opFor(br3.Operations, core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}

	// Unknown branch: failed.
	bad := core.Operation{ID: "op-x", ProjectID: p.ID, BranchID: "00000000-0000-7000-8000-000000000000", Action: core.ActionCreateTimeline}
	if err := runStorageOp(t, ops, bad); !core.IsOperationFailure(err) {
		t.Fatalf("unknown branch: %v", err)
	}
}

func TestStorageCreateTimelineSafekeepers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	st := controltest.NewStorage()
	ops := control.NewStorageOps(e.store, st, control.StorageOpsConfig{})
	// Storage places timelines on safekeepers and answers with gen.
	gen := uint32(1)
	st.Safekeepers = func(tenant pgident.TenantID, tl pgident.TimelineID) *core.TimelineSafekeepers {
		ts := safekeepers(tenant, tl, gen, 1, 2, 3)
		return &ts
	}
	stored := func(tl pgident.TimelineID) (core.TimelineSafekeepers, error) {
		return control.NewPlacements(e.store).TimelineSafekeepers(ctx, tl)
	}

	// Project creation records the root timeline's safekeepers.
	res := e.newProject(t)
	p := res.Project
	if err := runStorageOp(t, ops, opFor(res.Operations, core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}
	got, err := stored(res.Branch.CurrentTimelineID)
	if err != nil || got.Generation != 1 || !slices.Equal(got.Addrs(), []string{"sk-1:5454", "sk-2:5454", "sk-3:5454"}) {
		t.Fatalf("root: %+v %v", got, err)
	}

	// A retry after a crash, when a migration has been notified in the
	// meantime: the newer generation stays.
	e.store.FinishOperations()
	br, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	tl := br.Branch.CurrentTimelineID
	if _, err := st.CreateTimeline(ctx, p.TenantID, core.TimelineSpec{ID: tl, AncestorTimelineID: res.Branch.CurrentTimelineID}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.NotifySafekeepers(ctx, safekeepers(p.TenantID, tl, 2, 2, 3, 4)); err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, ops, opFor(br.Operations, core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}
	got, err = stored(tl)
	if err != nil || got.Generation != 2 || !slices.Equal(got.Addrs(), []string{"sk-2:5454", "sk-3:5454", "sk-4:5454"}) {
		t.Fatalf("after retry: %+v %v", got, err)
	}
	if b, _ := e.store.Timeline(tl); b.State != core.TimelineReady {
		t.Fatalf("timeline %+v", b)
	}
	// A later notify-safekeepers still wins.
	if r, err := e.svc.NotifySafekeepers(ctx, safekeepers(p.TenantID, tl, 3, 4, 5, 6)); err != nil || !r.Changed {
		t.Fatalf("notify: %+v %v", r, err)
	}

	// A set storage should not have sent is retried, and the timeline is
	// not marked ready without it.
	e.store.FinishOperations()
	gen = 0
	br2, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	create := opFor(br2.Operations, core.ActionCreateTimeline)
	if err := runStorageOp(t, ops, create); err == nil || core.IsOperationFailure(err) {
		t.Fatalf("generation 0: %v", err)
	}
	if b, _ := e.store.Timeline(br2.Branch.CurrentTimelineID); b.State != core.TimelineCreating {
		t.Fatalf("timeline %+v", b)
	}

	// Storage without its own placement: nothing is recorded, and
	// computes keep the configured safekeepers.
	st.Safekeepers = nil
	if err := runStorageOp(t, ops, create); err != nil {
		t.Fatal(err)
	}
	if _, err := stored(br2.Branch.CurrentTimelineID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("no placement: %v", err)
	}
}

func TestStorageDeleteTimelineAndTenant(t *testing.T) {
	e := newComputeEnv(t, nil)
	st := controltest.NewStorage()
	ops := control.NewStorageOps(e.store, st, control.StorageOpsConfig{})
	ctx := context.Background()
	res := e.newProject(t)
	p := res.Project
	if err := runStorageOp(t, ops, opFor(res.Operations, core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}
	br, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, ops, opFor(br.Operations, core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()

	// delete_timeline on a live branch only deletes timelines restores
	// replaced; there are none.
	live := core.Operation{ID: "op-live", ProjectID: p.ID, BranchID: br.Branch.ID, Action: core.ActionDeleteTimeline}
	if err := runStorageOp(t, ops, live); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("live branch: %v", err)
	}

	del, err := e.svc.DeleteBranch(ctx, noIdem, p.ID, br.Branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	delOp := opFor(del.Operations, core.ActionDeleteTimeline)
	st.Err = func(m string) error {
		if m == "DeleteTimeline" {
			return errors.New("storcon: 409 deletion in progress")
		}
		return nil
	}
	if err := runStorageOp(t, ops, delOp); err == nil || core.IsOperationFailure(err) {
		t.Fatalf("busy delete: %v", err)
	}
	st.Err = nil
	for range 2 {
		if err := runStorageOp(t, ops, delOp); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := st.Timeline(p.TenantID, br.Branch.CurrentTimelineID); ok {
		t.Fatal("timeline left in storage")
	}
	if got, _ := e.store.Timeline(br.Branch.CurrentTimelineID); got.DeletedAt == nil {
		t.Fatalf("not marked deleted: %+v", got)
	}
	// Busy, deleted; the last retry saw the store and did not call.
	if n := countCalls(st, "DeleteTimeline"); n != 2 {
		t.Fatalf("%d DeleteTimeline calls", n)
	}

	// tenant_config pushes the current retention.
	e.store.FinishOperations()
	up, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: p.ID, HistoryRetention: ptr(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, ops, opFor(up.Operations, core.ActionTenantConfig)); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := st.Tenant(p.TenantID); cfg.HistoryRetention != time.Hour {
		t.Fatalf("retention %v", cfg.HistoryRetention)
	}

	// delete_tenant refuses a live project.
	purge := core.Operation{ID: "op-purge", ProjectID: p.ID, Action: core.ActionDeleteTenant}
	if err := runStorageOp(t, ops, purge); !core.IsOperationFailure(err) {
		t.Fatalf("live project: %v", err)
	}
	if _, ok := st.Tenant(p.TenantID); !ok {
		t.Fatal("tenant of a live project deleted")
	}
	e.store.FinishOperations()
	if _, err := e.svc.DeleteProject(ctx, noIdem, p.ID); err != nil {
		t.Fatal(err)
	}

	// It waits while an endpoint still has a compute.
	e.setState(t, res.Endpoint.ID, core.ComputeActive, "c-1")
	if err := runStorageOp(t, ops, purge); err == nil || core.IsOperationFailure(err) || errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("running compute: %v", err)
	}
	e.setState(t, res.Endpoint.ID, core.ComputeIdle, "")

	// A storage error is retried; when the retry finds the tenant gone
	// (storcon 404), the delete counts as done.
	st.Err = func(m string) error {
		if m == "DeleteTenant" {
			return errors.New("storcon: 503")
		}
		return nil
	}
	if err := runStorageOp(t, ops, purge); err == nil || core.IsOperationFailure(err) || errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("transient: %v", err)
	}
	if got, _ := e.store.Timeline(res.Branch.CurrentTimelineID); got.DeletedAt != nil {
		t.Fatalf("marked deleted before the tenant went: %+v", got)
	}
	st.Err = nil
	if err := st.DeleteTenant(ctx, p.TenantID); err != nil {
		t.Fatal(err)
	}
	st.Err = func(m string) error {
		if m == "DeleteTenant" {
			return fmt.Errorf("%w: storcon: 404", core.ErrNotFound)
		}
		return nil
	}
	if err := runStorageOp(t, ops, purge); err != nil {
		t.Fatal(err)
	}
	st.Err = nil
	if _, ok := st.Tenant(p.TenantID); ok {
		t.Fatal("tenant left")
	}
	if got, _ := e.store.Timeline(res.Branch.CurrentTimelineID); got.DeletedAt == nil {
		t.Fatalf("root not marked deleted: %+v", got)
	}
	err = e.store.ReadTx(ctx, func(tx core.Tx) error {
		got, err := tx.GetProject(ctx, p.ID)
		if err != nil || !got.IsPurged() {
			t.Errorf("project: %+v %v", got, err)
		}
		if _, err := tx.GetEndpoint(ctx, res.Endpoint.ID); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("endpoint: %v", err)
		}
		if roles, err := tx.ListRoles(ctx, res.Branch.ID); err != nil || len(roles) != 0 {
			t.Errorf("roles: %v %v", roles, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Once purged, it is skipped without calling storage.
	calls := countCalls(st, "DeleteTenant")
	if err := runStorageOp(t, ops, purge); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("purged: %v", err)
	}
	if n := countCalls(st, "DeleteTenant"); n != calls {
		t.Fatalf("storage called again: %d → %d", calls, n)
	}
	// With the tenant gone, tenant_config is skipped.
	cfgOp := core.Operation{ID: "op-cfg", ProjectID: p.ID, Action: core.ActionTenantConfig}
	if err := runStorageOp(t, ops, cfgOp); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("config of a purged tenant: %v", err)
	}
	unknown := core.Operation{ID: "op-u", ProjectID: "00000000-0000-7000-8000-000000000000", Action: core.ActionDeleteTenant}
	if err := runStorageOp(t, ops, unknown); !core.IsOperationFailure(err) {
		t.Fatalf("unknown project: %v", err)
	}
}

func TestStorageSkipsDeletedProject(t *testing.T) {
	e := newEnv(t)
	st := controltest.NewStorage()
	ops := control.NewStorageOps(e.store, st, control.StorageOpsConfig{})
	res := e.newProject(t)
	if _, err := e.svc.DeleteProject(context.Background(), noIdem, res.Project.ID); err != nil {
		t.Fatal(err)
	}
	for _, a := range []core.OperationAction{core.ActionCreateTimeline, core.ActionTenantConfig} {
		op := core.Operation{ID: "op", ProjectID: res.Project.ID, BranchID: res.Branch.ID, Action: a}
		if err := runStorageOp(t, ops, op); !errors.Is(err, core.ErrOperationSkipped) {
			t.Errorf("%s: %v", a, err)
		}
	}
	if len(st.Calls()) != 0 {
		t.Fatalf("calls %v", st.Calls())
	}
}

func countCalls(st *controltest.Storage, method string) int {
	n := 0
	for _, c := range st.Calls() {
		if c == method {
			n++
		}
	}
	return n
}
