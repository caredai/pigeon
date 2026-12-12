package control_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

// recordingInvalidator records Invalidations; committed checks that each
// one is sent after its change is visible in the store.
type recordingInvalidator struct {
	mu   sync.Mutex
	got  []core.Invalidation
	seen func(core.Invalidation) bool
}

func (r *recordingInvalidator) Invalidate(_ context.Context, invs ...core.Invalidation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, inv := range invs {
		if r.seen != nil && !r.seen(inv) {
			inv.Kind = "uncommitted"
		}
		r.got = append(r.got, inv)
	}
}

func (r *recordingInvalidator) take() []core.Invalidation {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.got
	r.got = nil
	return out
}

func TestInvalidationsAfterCommit(t *testing.T) {
	inv := &recordingInvalidator{}
	st, jobs := controltest.NewStore(), &controltest.Jobs{}
	e := &env{store: st, jobs: jobs, svc: control.New(st, jobs, control.Config{RegionID: "local", Invalidator: inv, RoleSecret: controltest.RoleSecret()})}
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	if got := inv.take(); len(got) != 0 {
		t.Fatalf("create: %v", got)
	}

	// Suspension: the hook already refuses the project when the message
	// goes out.
	inv.seen = func(core.Invalidation) bool {
		p, err := e.svc.GetProject(ctx, pid)
		return err == nil && p.Limits.Suspended
	}
	l := res.Project.Limits
	l.Suspended = true
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: &l}); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.ProjectChanged(pid)}) {
		t.Fatalf("suspend: %v", got)
	}
	inv.seen = nil
	e.store.FinishOperations()
	l.Suspended = false
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: &l}); err != nil {
		t.Fatal(err)
	}
	inv.take()

	// Branch protection changes the allowlist; a rename does not.
	name := "renamed"
	if _, err := e.svc.UpdateBranch(ctx, noIdem, control.UpdateBranchInput{ProjectID: pid, BranchID: res.Branch.ID, Name: &name}); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); len(got) != 0 {
		t.Fatalf("rename: %v", got)
	}
	if _, err := e.svc.UpdateBranch(ctx, noIdem, control.UpdateBranchInput{ProjectID: pid, BranchID: res.Branch.ID, Protected: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.ProjectChanged(pid)}) {
		t.Fatalf("protect: %v", got)
	}

	// Endpoint deletion.
	if _, err := e.svc.DeleteEndpoint(ctx, noIdem, pid, res.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.EndpointChanged(res.Endpoint.ID)}) {
		t.Fatalf("delete endpoint: %v", got)
	}
	e.store.FinishOperations()

	// A failed mutation sends nothing.
	if _, err := e.svc.DeleteEndpoint(ctx, noIdem, pid, res.Endpoint.ID); err == nil {
		t.Fatal("deleted twice")
	}
	if got := inv.take(); len(got) != 0 {
		t.Fatalf("failed delete: %v", got)
	}

	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); !slices.Equal(got, []core.Invalidation{core.ProjectChanged(pid)}) {
		t.Fatalf("delete project: %v", got)
	}
}

// TestComputeGoneInvalidations checks that stopping or replacing a compute
// tells the proxies to drop its cached address: suspend_compute after the
// runtime stopped it, restart_compute once the old one is terminated.
func TestComputeGoneInvalidations(t *testing.T) {
	inv := &recordingInvalidator{}
	e := newComputeEnv(t, func(c *control.ComputesConfig) { c.Invalidator = inv })
	id := e.newProject(t).Endpoint.ID
	want := []core.Invalidation{core.EndpointChanged(id)}

	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); len(got) != 0 {
		t.Errorf("start: %v", got)
	}
	if err := runOp(t, e, core.ActionRestartCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); !slices.Equal(got, want) {
		t.Errorf("restart: %v, want %v", got, want)
	}
	if err := runOp(t, e, core.ActionSuspendCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := inv.take(); !slices.Equal(got, want) {
		t.Errorf("suspend: %v, want %v", got, want)
	}
	if _, err := e.rt.InspectCompute(context.Background(), id); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("compute after suspend: %v", err)
	}
}
