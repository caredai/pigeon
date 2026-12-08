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

func TestArchiveBranches(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStorage()
	s := &sweepEnv{computeEnv: newComputeEnv(t, func(c *control.ComputesConfig) { c.Archiver = st }), clock: time.Now().UTC()}
	s.sw = control.NewSweeper(s.svc, s.rt, control.SweeperConfig{Now: func() time.Time { return s.clock }})
	ops := control.NewStorageOps(s.store, st, control.StorageOpsConfig{})
	// create runs the create_timeline Operations in storage and finishes
	// the rest.
	create := func(list []core.Operation) {
		t.Helper()
		for _, op := range list {
			if op.Action == core.ActionCreateTimeline {
				if err := runStorageOp(t, ops, op); err != nil {
					t.Fatal(err)
				}
			}
		}
		s.store.FinishOperations()
	}
	branch := func(in control.CreateBranchInput) core.Branch {
		t.Helper()
		br, err := s.svc.CreateBranch(ctx, noIdem, in)
		if err != nil {
			t.Fatal(err)
		}
		create(br.Operations)
		return br.Branch
	}
	archiveOps := func(pid string) map[string]core.Operation {
		out := map[string]core.Operation{}
		for _, op := range s.store.Operations(pid) {
			if op.Action == core.ActionArchiveTimeline && !op.Status.IsTerminal() {
				out[op.BranchID] = op
			}
		}
		return out
	}
	archived := func(pid string, b core.Branch) bool {
		t.Helper()
		got, err := s.svc.GetBranch(ctx, pid, b.ID)
		if err != nil {
			t.Fatal(err)
		}
		tl, _ := s.store.Timeline(got.Branch.CurrentTimelineID)
		if got.Branch.Archived != tl.Archived || tl.Archived != st.Archived(tl.ID) {
			t.Fatalf("branch %s: store %v, timeline %v, storage %v", b.Name, got.Branch.Archived, tl.Archived, st.Archived(tl.ID))
		}
		return tl.Archived
	}

	res, err := s.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "p", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	create(res.Operations)
	pid := res.Project.ID
	dev := branch(control.CreateBranchInput{ProjectID: pid, Name: "dev"})
	branch(control.CreateBranchInput{ProjectID: pid, Name: "prot", Protected: true})
	used := branch(control.CreateBranchInput{ProjectID: pid, Name: "used", Endpoint: &control.ComputeSettings{}})
	usedEp, err := s.svc.GetBranch(ctx, pid, used.ID)
	if err != nil {
		t.Fatal(err)
	}
	epID := usedEp.Endpoints[0].ID

	if n, err := s.sw.ArchiveBranches(ctx); err != nil || n != 0 {
		t.Fatalf("young branches: %d %v", n, err)
	}

	// Fifteen days on: dev and used qualify; main has unarchived children,
	// prot is protected.
	s.clock = s.clock.Add(15 * 24 * time.Hour)
	if n, err := s.sw.ArchiveBranches(ctx); err != nil || n != 2 {
		t.Fatalf("archive: %d %v", n, err)
	}
	pending := archiveOps(pid)
	if len(pending) != 2 {
		t.Fatalf("operations %v", pending)
	}
	// used gets a compute before its Operation runs: skipped.
	s.wake(t, epID)
	if err := runStorageOp(t, ops, pending[used.ID]); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("used branch: %v", err)
	}
	if err := runStorageOp(t, ops, pending[dev.ID]); err != nil {
		t.Fatal(err)
	}
	if !archived(pid, dev) || archived(pid, used) {
		t.Fatal("dev not archived, or used archived")
	}
	s.store.FinishOperations()

	// used's compute stops; the next sweep archives it.
	s.setState(t, epID, core.ComputeIdle, "")
	if n, err := s.sw.ArchiveBranches(ctx); err != nil || n != 1 {
		t.Fatalf("archive used: %d %v", n, err)
	}
	if err := runStorageOp(t, ops, archiveOps(pid)[used.ID]); err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()
	if !archived(pid, used) {
		t.Fatal("used not archived")
	}

	// A wake-up unarchives used before it starts the compute.
	if ep := s.wake(t, epID); ep.State != core.ComputeActive {
		t.Fatalf("wake: %+v", ep)
	}
	if archived(pid, used) {
		t.Fatal("used still archived after wake-up")
	}

	// Branching from dev unarchives it first.
	child := branch(control.CreateBranchInput{ProjectID: pid, ParentID: dev.ID, Name: "child"})
	if archived(pid, dev) {
		t.Fatal("dev still archived after branching")
	}
	if _, ok := st.Timeline(res.Project.TenantID, child.CurrentTimelineID); !ok {
		t.Fatal("child timeline not created")
	}
}

// Storage refuses to unarchive a timeline whose ancestor is archived, so
// unarchiving goes root first.
func TestUnarchiveAncestors(t *testing.T) {
	ctx := context.Background()
	st := controltest.NewStorage()
	s := &sweepEnv{computeEnv: newComputeEnv(t, func(c *control.ComputesConfig) { c.Archiver = st }), clock: time.Now().UTC()}
	s.sw = control.NewSweeper(s.svc, s.rt, control.SweeperConfig{Now: func() time.Time { return s.clock }})
	ops := control.NewStorageOps(s.store, st, control.StorageOpsConfig{})
	run := func(list []core.Operation) {
		t.Helper()
		for _, op := range list {
			if !op.Status.IsTerminal() && (op.Action == core.ActionCreateTimeline || op.Action == core.ActionArchiveTimeline) {
				if err := runStorageOp(t, ops, op); err != nil {
					t.Fatal(err)
				}
			}
		}
		s.store.FinishOperations()
	}
	res, err := s.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "p", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	run(res.Operations)
	pid := res.Project.ID
	a, err := s.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "a"})
	if err != nil {
		t.Fatal(err)
	}
	run(a.Operations)
	b, err := s.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "b", ParentID: a.Branch.ID})
	if err != nil {
		t.Fatal(err)
	}
	run(b.Operations)

	// b first, then a once its child is archived, then main.
	s.clock = s.clock.Add(15 * 24 * time.Hour)
	for range 3 {
		if _, err := s.sw.ArchiveBranches(ctx); err != nil {
			t.Fatal(err)
		}
		run(s.store.Operations(pid))
	}
	for _, id := range []string{res.Branch.ID, a.Branch.ID, b.Branch.ID} {
		got, _ := s.svc.GetBranch(ctx, pid, id)
		if !got.Branch.Archived || !st.Archived(got.Branch.CurrentTimelineID) {
			t.Fatalf("branch %s not archived", got.Branch.Name)
		}
	}

	// A wake-up on b unarchives main, a and b.
	ep, err := s.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: b.Branch.ID, Type: core.EndpointReadWrite})
	if err != nil {
		t.Fatal(err)
	}
	s.store.FinishOperations()
	s.wake(t, ep.Endpoint.ID)
	for _, id := range []string{res.Branch.ID, a.Branch.ID, b.Branch.ID} {
		got, _ := s.svc.GetBranch(ctx, pid, id)
		if got.Branch.Archived || st.Archived(got.Branch.CurrentTimelineID) {
			t.Fatalf("branch %s still archived", got.Branch.Name)
		}
	}
}
