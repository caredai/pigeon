package control_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

type sweepEnv struct {
	*computeEnv
	sw         *control.Sweeper
	lastActive time.Time
	clock      time.Time
}

func newSweepEnv(t *testing.T) *sweepEnv {
	t.Helper()
	s := &sweepEnv{computeEnv: newComputeEnv(t, nil), clock: time.Now().UTC()}
	s.lastActive = s.clock
	s.sw = control.NewSweeper(s.svc, s.rt, control.SweeperConfig{
		Activity: func(context.Context, core.ComputeInstance) (time.Time, error) { return s.lastActive, nil },
		Now:      func() time.Time { return s.clock },
	})
	return s
}

func (s *sweepEnv) wake(t *testing.T, id string) core.Endpoint {
	t.Helper()
	w, err := s.cpu.WakeCompute(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w.Endpoint
}

// unfinished returns the unfinished Operations of a project by action.
func (s *sweepEnv) unfinished(projectID string) map[core.OperationAction]int {
	out := map[core.OperationAction]int{}
	for _, op := range s.store.Operations(projectID) {
		if !op.Status.IsTerminal() {
			out[op.Action]++
		}
	}
	return out
}

func TestSuspendIdle(t *testing.T) {
	s := newSweepEnv(t)
	ctx := context.Background()
	res := s.newProject(t)
	id := res.Endpoint.ID
	s.wake(t, id)

	// Recently active: nothing to do.
	if n, err := s.sw.SuspendIdle(ctx); err != nil || n != 0 {
		t.Fatalf("active: %d %v", n, err)
	}
	// Idle past the default timeout: suspending plus a suspend_compute
	// Operation, once.
	s.clock = s.clock.Add(time.Hour)
	if n, err := s.sw.SuspendIdle(ctx); err != nil || n != 1 {
		t.Fatalf("idle: %d %v", n, err)
	}
	if got := s.endpoint(t, id); got.State != core.ComputeSuspending {
		t.Fatalf("state %s", got.State)
	}
	if n, err := s.sw.SuspendIdle(ctx); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	if got := s.unfinished(res.Project.ID); got[core.ActionSuspendCompute] != 1 {
		t.Fatalf("operations %v", got)
	}
	// A wake-up meanwhile is refused as busy rather than racing.
	if _, err := s.cpu.WakeCompute(ctx, id); !errors.Is(err, control.ErrComputeBusy) {
		t.Fatalf("wake while suspending: %v", err)
	}
	if err := runOp(t, s.computeEnv, core.ActionSuspendCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := s.endpoint(t, id); got.State != core.ComputeIdle {
		t.Fatalf("after the Operation: %s", got.State)
	}
	s.store.FinishOperations()

	// Suspension disabled: never.
	s.wake(t, id)
	_, err := s.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{
		ProjectID: res.Project.ID, EndpointID: id, SuspendTimeoutSeconds: ptr(int64(-1)),
	})
	if err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()
	if n, err := s.sw.SuspendIdle(ctx); err != nil || n != 0 {
		t.Fatalf("disabled: %d %v", n, err)
	}

	// A conflicting unfinished Operation on the endpoint defers it.
	_, err = s.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{
		ProjectID: res.Project.ID, EndpointID: id, SuspendTimeoutSeconds: ptr(int64(0)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.sw.SuspendIdle(ctx); err != nil || n != 0 {
		t.Fatalf("locked: %d %v", n, err)
	}
	if got := s.endpoint(t, id); got.State != core.ComputeActive {
		t.Fatalf("locked state %s", got.State)
	}
	s.store.FinishOperations()
	if n, err := s.sw.SuspendIdle(ctx); err != nil || n != 1 {
		t.Fatalf("unlocked: %d %v", n, err)
	}
}

func TestReap(t *testing.T) {
	s := newSweepEnv(t)
	ctx := context.Background()
	res := s.newProject(t)
	id := res.Endpoint.ID
	s.wake(t, id)

	// A healthy compute is left alone.
	if n, err := s.sw.Reap(ctx); err != nil || n != 0 {
		t.Fatalf("healthy: %d %v", n, err)
	}
	// Its compute exited: reaped to idle through suspend_compute, and
	// the next wake-up starts a new one.
	s.rt.Exit(id, core.ComputePhaseFailed, "oom")
	if n, err := s.sw.Reap(ctx); err != nil || n != 1 {
		t.Fatalf("exited: %d %v", n, err)
	}
	if err := runOp(t, s.computeEnv, core.ActionSuspendCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := s.endpoint(t, id); got.State != core.ComputeIdle {
		t.Fatalf("after reap: %s", got.State)
	}
	s.store.FinishOperations()
	if ep := s.wake(t, id); ep.State != core.ComputeActive {
		t.Fatalf("rewake %s", ep.State)
	}

	// A failed endpoint is reaped as well.
	ep := s.endpoint(t, id)
	s.setState(t, id, core.ComputeFailed, ep.ComputeID)
	if n, err := s.sw.Reap(ctx); err != nil || n != 1 {
		t.Fatalf("failed: %d %v", n, err)
	}
	if err := runOp(t, s.computeEnv, core.ActionSuspendCompute, id); err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()
	if cs, _ := s.rt.ListComputes(ctx); len(cs) != 0 {
		t.Fatalf("computes left %+v", cs)
	}

	// Starting without a compute: left alone while a wake-up may be in
	// flight, reaped once stale.
	s.setState(t, id, core.ComputeStarting, "compute-lost")
	if n, err := s.sw.Reap(ctx); err != nil || n != 0 {
		t.Fatalf("fresh start: %d %v", n, err)
	}
	s.clock = s.clock.Add(time.Hour)
	if n, err := s.sw.Reap(ctx); err != nil || n != 1 {
		t.Fatalf("stale start: %d %v", n, err)
	}
	// Stuck suspending without an Operation: rescheduled once stale.
	s.store.FinishOperations()
	if n, err := s.sw.Reap(ctx); err != nil || n != 1 {
		t.Fatalf("stuck suspending: %d %v", n, err)
	}

	// A compute whose endpoint is gone is stopped.
	s.rt.Put(core.ComputeInstance{EndpointID: "ep-gone-123", ProjectID: res.Project.ID, ComputeID: "c", Phase: core.ComputePhaseRunning})
	if _, err := s.sw.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rt.InspectCompute(ctx, "ep-gone-123"); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("orphan: %v", err)
	}
}

func TestSuspendProjectOperation(t *testing.T) {
	s := newSweepEnv(t)
	ctx := context.Background()
	res := s.newProject(t)
	br, err := s.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, Endpoint: &control.ComputeSettings{}})
	if err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()
	s.wake(t, res.Endpoint.ID)
	s.wake(t, br.Endpoints[0].ID)
	s.rt.Put(core.ComputeInstance{EndpointID: "ep-orphan-123", ProjectID: res.Project.ID, ComputeID: "c", Phase: core.ComputePhaseRunning})
	s.rt.Put(core.ComputeInstance{EndpointID: "ep-other-123", ProjectID: "other", ComputeID: "c", Phase: core.ComputePhaseRunning})

	op := core.Operation{ID: "op-sp", ProjectID: res.Project.ID, Action: core.ActionSuspendProject}
	h := s.cpu.OperationHandlers()[core.ActionSuspendProject]
	if err := h.HandleOperation(ctx, op); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("active project: %v", err)
	}
	up, err := s.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: res.Project.ID, Limits: func() *core.ProjectLimits {
		l := res.Project.Limits
		l.Suspended = true
		return &l
	}()})
	if err != nil {
		t.Fatal(err)
	}
	op = up.Operations[0]
	for range 2 {
		if err := h.HandleOperation(ctx, op); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{res.Endpoint.ID, br.Endpoints[0].ID} {
		if got := s.endpoint(t, id); got.State != core.ComputeIdle {
			t.Errorf("%s: %s", id, got.State)
		}
	}
	cs, _ := s.rt.ListComputes(ctx)
	if len(cs) != 1 || cs[0].EndpointID != "ep-other-123" {
		t.Fatalf("computes left %+v", cs)
	}
	if err := h.HandleOperation(ctx, core.Operation{ID: "x", ProjectID: "missing", Action: core.ActionSuspendProject}); !core.IsOperationFailure(err) {
		t.Fatalf("unknown project: %v", err)
	}

	// Deleting a project suspends its computes too.
	other := s.newProject(t)
	s.wake(t, other.Endpoint.ID)
	del, err := s.svc.DeleteProject(ctx, noIdem, other.Project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.HandleOperation(ctx, del.Operations[0]); err != nil {
		t.Fatal(err)
	}
	if got := s.endpoint(t, other.Endpoint.ID); got.State != core.ComputeIdle {
		t.Fatalf("deleted project: %s", got.State)
	}
}

func TestPurge(t *testing.T) {
	s := newSweepEnv(t)
	ctx := context.Background()
	storage := controltest.NewStorage()
	deleteTenant := control.NewStorageOps(s.store, storage, control.StorageOpsConfig{}).OperationHandlers()[core.ActionDeleteTenant]
	suspendProject := s.cpu.OperationHandlers()[core.ActionSuspendProject]

	live := s.newProject(t)
	res := s.newProject(t)
	s.wake(t, res.Endpoint.ID)
	if _, err := s.svc.DeleteProject(ctx, noIdem, res.Project.ID); err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()

	// Still recoverable: nothing to do.
	if n, err := s.sw.Purge(ctx); err != nil || n != 0 {
		t.Fatalf("within retention: %d %v", n, err)
	}
	// Past the retention: suspend_project, then delete_tenant, once.
	s.clock = s.clock.Add(core.SoftDeleteRetention + time.Minute)
	if n, err := s.sw.Purge(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	ops := s.store.Operations(res.Project.ID)
	var pending []core.Operation
	for _, op := range ops {
		if !op.Status.IsTerminal() {
			pending = append(pending, op)
		}
	}
	if len(pending) != 2 || pending[0].Action != core.ActionSuspendProject || pending[1].Action != core.ActionDeleteTenant ||
		pending[0].ID >= pending[1].ID {
		t.Fatalf("operations %+v", pending)
	}
	if n, err := s.sw.Purge(ctx); err != nil || n != 0 {
		t.Fatalf("while scheduled: %d %v", n, err)
	}
	if got := s.unfinished(live.Project.ID); len(got) != 0 {
		t.Fatalf("live project: %v", got)
	}

	// The job runner runs them in order.
	for _, op := range pending {
		h := suspendProject
		if op.Action == core.ActionDeleteTenant {
			h = deleteTenant
		}
		if err := h.HandleOperation(ctx, op); err != nil {
			t.Fatalf("%s: %v", op.Action, err)
		}
	}
	s.store.FinishOperations()
	if cs, _ := s.rt.ListComputes(ctx); len(cs) != 0 {
		t.Fatalf("computes left %+v", cs)
	}
	if n, err := s.sw.Purge(ctx); err != nil || n != 0 {
		t.Fatalf("after the purge: %d %v", n, err)
	}
}

func TestExpireBranches(t *testing.T) {
	s := newSweepEnv(t)
	ctx := context.Background()
	branch := func(t *testing.T, pid, name string, ttl time.Duration) control.BranchResult {
		t.Helper()
		br, err := s.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{
			ProjectID: pid, Name: name, ExpiresIn: ttl, Endpoint: &control.ComputeSettings{},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.store.FinishOperations()
		return br
	}
	gone := func(t *testing.T, pid, id string) bool {
		t.Helper()
		_, err := s.svc.GetBranch(ctx, pid, id)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			t.Fatal(err)
		}
		return err != nil
	}

	res := s.newProject(t)
	pid := res.Project.ID
	dev := branch(t, pid, "dev", time.Hour)
	later := branch(t, pid, "later", 3*time.Hour)
	keep := branch(t, pid, "keep", 0)

	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 0 {
		t.Fatalf("nothing expired: %d %v", n, err)
	}

	// dev expired: deleted through DeleteBranch, once.
	s.clock = s.clock.Add(2 * time.Hour)
	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	if got := s.unfinished(pid); got[core.ActionSuspendCompute] != 1 || got[core.ActionDeleteTimeline] != 1 || len(got) != 2 {
		t.Fatalf("operations %v", got)
	}
	if !gone(t, pid, dev.Branch.ID) || gone(t, pid, later.Branch.ID) || gone(t, pid, keep.Branch.ID) || gone(t, pid, res.Branch.ID) {
		t.Fatal("wrong branches deleted")
	}
	if _, err := s.svc.GetEndpoint(ctx, pid, dev.Endpoints[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("endpoint of the expired branch: %v", err)
	}
	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	s.store.FinishOperations()

	// A conflicting Operation defers the deletion to the next sweep.
	s.clock = s.clock.Add(2 * time.Hour)
	if _, err := s.svc.RestartEndpoint(ctx, noIdem, pid, later.Endpoints[0].ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 0 {
		t.Fatalf("while locked: %d %v", n, err)
	}
	s.store.FinishOperations()
	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 1 || !gone(t, pid, later.Branch.ID) {
		t.Fatalf("after the lock: %d %v", n, err)
	}
	s.store.FinishOperations()

	// A deleted project keeps its expired branches until it is recovered;
	// then the next sweep deletes them.
	del := s.newProject(t)
	old := branch(t, del.Project.ID, "old", time.Hour)
	if _, err := s.svc.DeleteProject(ctx, noIdem, del.Project.ID); err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()
	s.clock = s.clock.Add(2 * time.Hour)
	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 0 {
		t.Fatalf("deleted project: %d %v", n, err)
	}
	if _, err := s.svc.RecoverProject(ctx, noIdem, del.Project.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.sw.ExpireBranches(ctx); err != nil || n != 1 || !gone(t, del.Project.ID, old.Branch.ID) {
		t.Fatalf("after recovery: %d %v", n, err)
	}
}
