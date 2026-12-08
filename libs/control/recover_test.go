package control_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

func TestRecoverProject(t *testing.T) {
	inv := &recordingInvalidator{}
	e := newAccessEnv(t, inv)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	dev, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	gone, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.DeleteBranch(ctx, noIdem, pid, gone.Branch.ID); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	e.setState(t, res.Endpoint.ID, core.ComputeActive, "compute-1")
	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); err != nil {
		t.Fatal(err)
	}
	inv.take()

	// suspend_project is still unfinished.
	if _, err := e.svc.RecoverProject(ctx, noIdem, pid); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("recover while suspending: %v", err)
	}
	e.store.FinishOperations()
	e.setState(t, res.Endpoint.ID, core.ComputeIdle, "")

	nops := len(e.store.Operations(pid))
	rec, err := e.svc.RecoverProject(ctx, noIdem, pid)
	if err != nil || rec.Project.IsDeleted() || len(rec.Operations) != 0 {
		t.Fatalf("recover: %+v %v", rec, err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.ProjectChanged(pid)}) {
		t.Errorf("invalidations: %v", got)
	}
	if got := len(e.store.Operations(pid)); got != nops {
		t.Errorf("recovery scheduled %d Operations", got-nops)
	}
	// Branches and endpoints are back as they were; the branch deleted
	// before the project stays deleted, and the compute stays suspended.
	bs, err := e.svc.ListBranches(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range bs {
		names = append(names, b.Name)
	}
	if !slices.Equal(names, []string{"main", "dev"}) {
		t.Errorf("branches: %v", names)
	}
	if _, err := e.svc.GetBranch(ctx, pid, dev.Branch.ID); err != nil {
		t.Errorf("dev branch: %v", err)
	}
	if ep := e.endpoint(t, res.Endpoint.ID); ep.State != core.ComputeIdle {
		t.Errorf("endpoint state %s", ep.State)
	}
	// Recovering a live project changes nothing.
	again, err := e.svc.RecoverProject(ctx, noIdem, pid)
	if err != nil || again.Project.UpdatedAt != rec.Project.UpdatedAt || len(inv.take()) != 0 {
		t.Errorf("recover twice: %+v %v", again, err)
	}

	// A delete_tenant already scheduled: the purge wins.
	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	err = e.store.InTx(ctx, func(tx core.Tx) error {
		return tx.CreateOperation(ctx, &core.Operation{
			ID: "01939a2c-0000-7000-8000-0000000000aa", ProjectID: pid, Action: core.ActionDeleteTenant,
			Status: core.OperationScheduling, CreatedAt: time.Now(), UpdatedAt: time.Now(),
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RecoverProject(ctx, noIdem, pid); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("recover during the purge: %v", err)
	}
	e.store.FinishOperations()

	// Past the retention, or purged: gone for good.
	old := time.Now().Add(-core.SoftDeleteRetention - time.Minute)
	err = e.store.InTx(ctx, func(tx core.Tx) error {
		if err := tx.RecoverProject(ctx, pid, old); err != nil {
			return err
		}
		return tx.SoftDeleteProject(ctx, pid, old)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RecoverProject(ctx, noIdem, pid); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("recover after the retention: %v", err)
	}
	other := e.newProject(t)
	if _, err := e.svc.DeleteProject(ctx, noIdem, other.Project.ID); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if err := e.store.InTx(ctx, func(tx core.Tx) error { return tx.PurgeProject(ctx, other.Project.ID, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RecoverProject(ctx, noIdem, other.Project.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("recover a purged project: %v", err)
	}
	if _, err := e.svc.RecoverProject(ctx, noIdem, "01939a2c-0000-7000-8000-000000000000"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("recover an unknown project: %v", err)
	}
}

func TestRestartEndpoint(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid, eid := res.Project.ID, res.Endpoint.ID

	r, err := e.svc.RestartEndpoint(ctx, noIdem, pid, eid)
	if err != nil || !slices.Equal(actions(r.Operations), []core.OperationAction{core.ActionRestartCompute}) ||
		r.Operations[0].EndpointID != eid || r.Endpoint.ID != eid {
		t.Fatalf("restart: %+v %v", r, err)
	}
	e.checkJobs(t, pid)
	// The endpoint is held until restart_compute finishes.
	if _, err := e.svc.RestartEndpoint(ctx, noIdem, pid, eid); !errors.Is(err, control.ErrLocked) {
		t.Errorf("restart twice: %v", err)
	}
	e.store.FinishOperations()
	key := control.Idempotency{Principal: "p", Key: "restart-1"}
	first, err := e.svc.RestartEndpoint(ctx, key, pid, eid)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := e.svc.RestartEndpoint(ctx, key, pid, eid)
	if err != nil || len(replay.Operations) != 1 || replay.Operations[0].ID != first.Operations[0].ID {
		t.Errorf("replay: %+v %v", replay, err)
	}
	for _, tc := range []struct{ pid, eid string }{
		{pid, "ep-unknown-123456"},
		{"01939a2c-0000-7000-8000-000000000000", eid},
	} {
		if _, err := e.svc.RestartEndpoint(ctx, noIdem, tc.pid, tc.eid); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
