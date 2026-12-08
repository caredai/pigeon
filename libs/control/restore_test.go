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

type restoreEnv struct {
	*computeEnv
	st  *controltest.Storage
	ops *control.StorageOps
	res control.CreateProjectResult
}

func newRestoreEnv(t *testing.T) *restoreEnv {
	t.Helper()
	e := &restoreEnv{computeEnv: newComputeEnv(t, nil), st: controltest.NewStorage()}
	e.ops = control.NewStorageOps(e.store, e.st, control.StorageOpsConfig{})
	e.res = e.newProject(t)
	if err := runStorageOp(t, e.ops, opFor(e.store.Operations(e.res.Project.ID), core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}
	return e
}

// branch creates a child of parentID (the default branch if empty) with
// an endpoint and creates its timeline in storage.
func (e *restoreEnv) branch(t *testing.T, name, parentID string, ttl time.Duration) control.BranchResult {
	t.Helper()
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{
		ProjectID: e.res.Project.ID, Name: name, ParentID: parentID, ExpiresIn: ttl, Endpoint: &control.ComputeSettings{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, opFor(br.Operations, core.ActionCreateTimeline)); err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	return br
}

// config wakes an endpoint and returns its compute's configuration.
func (e *restoreEnv) config(t *testing.T, endpointID string) control.ComputeConfig {
	t.Helper()
	w, err := e.cpu.WakeCompute(context.Background(), endpointID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(context.Background(), w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	return cc
}

func (e *restoreEnv) get(t *testing.T, id string) core.Branch {
	t.Helper()
	b, err := e.svc.GetBranch(context.Background(), e.res.Project.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return b.Branch
}

func TestResetBranch(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", time.Hour)
	old := dev.Branch.CurrentTimelineID

	// Root and unknown branches cannot be reset.
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, main.ID, ""); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("reset root: %v", err)
	}
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, "0193f0a0-0000-7000-8000-000000000000", ""); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("reset unknown: %v", err)
	}

	time.Sleep(2 * time.Millisecond) // the renewed expiry must move
	res, err := e.svc.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []core.OperationAction{core.ActionRestoreBranch, core.ActionRestartCompute, core.ActionDeleteTimeline}
	if got := actions(res.Operations); !slices.Equal(got, want) || res.Branch.CurrentTimelineID != old {
		t.Fatalf("reset: %v %+v", got, res.Branch)
	}
	if res.Operations[1].EndpointID != dev.Endpoints[0].ID {
		t.Fatalf("restart of %s", res.Operations[1].EndpointID)
	}
	// The follow-ups are skipped if restore_branch fails.
	for i, op := range res.Operations {
		if want := map[bool]string{true: "", false: res.Operations[0].ID}[i == 0]; op.DependsOn != want {
			t.Fatalf("%s depends on %q, want %q", op.Action, op.DependsOn, want)
		}
	}

	// While it runs, the branch and its endpoint are locked, and so is
	// the parent against replacement.
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, ""); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("second reset: %v", err)
	}
	if _, err := e.svc.RestartEndpoint(ctx, noIdem, pid, dev.Endpoints[0].ID); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("restart while resetting: %v", err)
	}
	if _, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: main.ID, SourceBranchID: main.ID, SourceLsn: 0x10, PreserveUnderName: "main_old",
	}); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("restore of the parent while resetting: %v", err)
	}

	// delete_timeline before the swap has nothing to delete.
	del := opFor(res.Operations, core.ActionDeleteTimeline)
	if err := runStorageOp(t, e.ops, del); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("delete before the swap: %v", err)
	}

	// restore_branch: a new timeline from the parent's head, then the swap
	// with the expiry renewed; a repeat changes nothing.
	restore := opFor(res.Operations, core.ActionRestoreBranch)
	for range 2 {
		if err := runStorageOp(t, e.ops, restore); err != nil {
			t.Fatal(err)
		}
	}
	got := e.get(t, dev.Branch.ID)
	if got.CurrentTimelineID == old || got.ParentID != main.ID || got.Name != "dev" ||
		!got.ExpiresAt.After(*dev.Branch.ExpiresAt) || got.TTL != time.Hour {
		t.Fatalf("after the swap: %+v", got)
	}
	spec, ok := e.st.Timeline(e.res.Project.TenantID, got.CurrentTimelineID)
	if !ok || spec.AncestorTimelineID != main.CurrentTimelineID {
		t.Fatalf("new timeline %+v %v", spec, ok)
	}
	if tl, _ := e.store.Timeline(got.CurrentTimelineID); tl.State != core.TimelineReady || tl.AncestorLsn != e.st.Head {
		t.Fatalf("new timeline state %+v", tl)
	}

	// delete_timeline: the replaced timeline goes; a repeat skips.
	if err := runStorageOp(t, e.ops, del); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.st.Timeline(e.res.Project.TenantID, old); ok {
		t.Fatal("old timeline still in storage")
	}
	if tl, _ := e.store.Timeline(old); tl.DeletedAt == nil {
		t.Fatalf("old timeline %+v", tl)
	}
	if err := runStorageOp(t, e.ops, del); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("delete again: %v", err)
	}
	if bs, _ := e.svc.ListBranches(ctx, pid); len(bs) != 2 {
		t.Fatalf("branches %+v", bs)
	}
	e.store.FinishOperations()

	// A protected branch is not reset from its parent.
	prot, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "prod", Protected: true})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, prot.Branch.ID, ""); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("reset protected: %v", err)
	}
}

func TestResetBranchWithChildren(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	child := e.branch(t, "feature", dev.Branch.ID, 0)
	old := dev.Branch.CurrentTimelineID

	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, ""); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("without preserve_under_name: %v", err)
	}
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, "feature"); !errors.Is(err, core.ErrAlreadyExists) {
		t.Fatalf("taken name: %v", err)
	}
	res, err := e.svc.ResetBranch(ctx, noIdem, pid, dev.Branch.ID, "dev-backup")
	if err != nil {
		t.Fatal(err)
	}
	// The old timeline stays under the backup branch: no delete_timeline.
	if got := actions(res.Operations); !slices.Equal(got, []core.OperationAction{core.ActionRestoreBranch, core.ActionRestartCompute}) {
		t.Fatalf("operations %v", got)
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
		t.Fatal(err)
	}
	bs, err := e.svc.ListBranches(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(bs, func(b core.Branch) bool { return b.Name == "dev-backup" })
	if i < 0 {
		t.Fatalf("no backup branch in %+v", bs)
	}
	backup := bs[i]
	if backup.Kind != core.BranchBackup || backup.CurrentTimelineID != old || backup.ParentID != main.ID || backup.Default || backup.Protected {
		t.Fatalf("backup %+v", backup)
	}
	if got := e.get(t, child.Branch.ID); got.ParentID != backup.ID {
		t.Fatalf("child %+v", got)
	}
	if got := e.get(t, dev.Branch.ID); got.ParentID != main.ID || got.CurrentTimelineID == old {
		t.Fatalf("dev %+v", got)
	}
	if eps, _ := e.svc.ListEndpoints(ctx, pid, backup.ID); len(eps) != 0 {
		t.Fatalf("backup endpoints %+v", eps)
	}
	if roles, _ := e.store.BranchAccess(backup.ID); !slices.Equal(roles, func() []string { r, _ := e.store.BranchAccess(dev.Branch.ID); return r }()) {
		t.Fatalf("backup roles %v", roles)
	}
}

func TestRestoreBranchOwnHistory(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	old := dev.Branch.CurrentTimelineID
	in := control.RestoreBranchInput{ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: dev.Branch.ID}

	for name, mod := range map[string]func(*control.RestoreBranchInput){
		"no LSN":            func(in *control.RestoreBranchInput) { in.PreserveUnderName = "x" },
		"no preserve":       func(in *control.RestoreBranchInput) { in.SourceLsn = 0x10 },
		"no source":         func(in *control.RestoreBranchInput) { in.SourceBranchID = "" },
		"blank backup name": func(in *control.RestoreBranchInput) { in.SourceLsn, in.PreserveUnderName = 0x10, " " },
	} {
		bad := in
		mod(&bad)
		if _, err := e.svc.RestoreBranch(ctx, noIdem, bad); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}

	in.SourceLsn, in.PreserveUnderName = 0x800000, "dev_old"
	res, err := e.svc.RestoreBranch(ctx, noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res.Operations); !slices.Equal(got, []core.OperationAction{core.ActionRestoreBranch, core.ActionRestartCompute}) {
		t.Fatalf("operations %v", got)
	}
	// Storage places the new timeline on safekeepers.
	e.st.Safekeepers = func(tenant pgident.TenantID, tl pgident.TimelineID) *core.TimelineSafekeepers {
		ts := safekeepers(tenant, tl, 1, 1, 2, 3)
		return &ts
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
		t.Fatal(err)
	}
	got := e.get(t, dev.Branch.ID)
	if sks, err := control.NewPlacements(e.store).TimelineSafekeepers(ctx, got.CurrentTimelineID); err != nil || sks.Generation != 1 || len(sks.Safekeepers) != 3 {
		t.Fatalf("safekeepers %+v %v", sks, err)
	}
	bs, _ := e.svc.ListBranches(ctx, pid)
	i := slices.IndexFunc(bs, func(b core.Branch) bool { return b.Name == "dev_old" })
	if i < 0 {
		t.Fatalf("no backup in %+v", bs)
	}
	backup := bs[i]
	// The new timeline branches from the old one, which the backup keeps;
	// the backup becomes the branch's parent.
	if backup.CurrentTimelineID != old || backup.ParentID != main.ID || got.ParentID != backup.ID {
		t.Fatalf("backup %+v, branch %+v", backup, got)
	}
	tl, _ := e.store.Timeline(got.CurrentTimelineID)
	if tl.AncestorTimelineID != old || tl.AncestorLsn != 0x800000 || tl.State != core.TimelineReady {
		t.Fatalf("new timeline %+v", tl)
	}
	// The branch point was leased on every shard right before the create.
	if lsn, ok := e.st.Lease(old); !ok || lsn != 0x800000 {
		t.Fatalf("lease %s %v", lsn, ok)
	}
}

func TestRestoreBranchFromAnother(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	other := e.branch(t, "other", "", 0)
	expiring := e.branch(t, "tmp", "", time.Hour)
	old := dev.Branch.CurrentTimelineID

	for name, in := range map[string]control.RestoreBranchInput{
		"expiring source": {ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: expiring.Branch.ID},
		"unknown source":  {ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: "0193f0a0-0000-7000-8000-000000000000"},
	} {
		if _, err := e.svc.RestoreBranch(ctx, noIdem, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// From a sibling's LSN, without a backup: the sibling becomes the
	// parent and the replaced timeline is deleted.
	res, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: other.Branch.ID, SourceLsn: 0x800000,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []core.OperationAction{core.ActionRestoreBranch, core.ActionRestartCompute, core.ActionDeleteTimeline}
	if got := actions(res.Operations); !slices.Equal(got, want) {
		t.Fatalf("operations %v", got)
	}
	// The source is locked against replacement while the restore runs.
	if _, err := e.svc.ResetBranch(ctx, noIdem, pid, other.Branch.ID, ""); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("reset of the source while restoring: %v", err)
	}
	for _, action := range []core.OperationAction{core.ActionRestoreBranch, core.ActionDeleteTimeline} {
		if err := runStorageOp(t, e.ops, opFor(res.Operations, action)); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	got := e.get(t, dev.Branch.ID)
	if got.ParentID != other.Branch.ID || got.CurrentTimelineID == old {
		t.Fatalf("dev %+v", got)
	}
	tl, _ := e.store.Timeline(got.CurrentTimelineID)
	if tl.AncestorTimelineID != other.Branch.CurrentTimelineID || tl.AncestorLsn != 0x800000 {
		t.Fatalf("new timeline %+v", tl)
	}
	if _, ok := e.st.Timeline(e.res.Project.TenantID, old); ok {
		t.Fatal("replaced timeline still in storage")
	}
	e.store.FinishOperations()
	if cc := e.config(t, dev.Endpoints[0].ID); !cc.InheritedData {
		t.Fatal("child branch: subscriptions kept")
	}

	// The root from its child's head: the child moves to the backup,
	// which becomes the root, and the old root becomes the child's child.
	if _, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: main.ID, SourceBranchID: other.Branch.ID,
	}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("root with children, no backup: %v", err)
	}
	res, err = e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: main.ID, SourceBranchID: other.Branch.ID, PreserveUnderName: "main_old",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
		t.Fatal(err)
	}
	bs, _ := e.svc.ListBranches(ctx, pid)
	i := slices.IndexFunc(bs, func(b core.Branch) bool { return b.Name == "main_old" })
	if i < 0 {
		t.Fatalf("no backup in %+v", bs)
	}
	backup := bs[i]
	if backup.ParentID != "" || backup.CurrentTimelineID != main.CurrentTimelineID {
		t.Fatalf("backup %+v", backup)
	}
	if got := e.get(t, other.Branch.ID); got.ParentID != backup.ID {
		t.Fatalf("source %+v", got)
	}
	if got := e.get(t, main.ID); got.ParentID != other.Branch.ID || !got.Default {
		t.Fatalf("root %+v", got)
	}
	e.store.FinishOperations()

	// A protected branch needs a backup.
	prot, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "prod", ParentID: backup.ID, Protected: true})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: prot.Branch.ID, SourceBranchID: other.Branch.ID,
	}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Fatalf("protected without backup: %v", err)
	}
}

func TestRestoreRootOwnHistory(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject=%v", reject), func(t *testing.T) {
			e := newRestoreEnv(t)
			ctx := context.Background()
			pid, main := e.res.Project.ID, e.res.Branch
			if reject {
				e.st.Err = func(method string) error {
					if method == "DetachAncestor" {
						return fmt.Errorf("%w: cannot flatten", core.ErrStorageRejected)
					}
					return nil
				}
			}
			res, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
				ProjectID: pid, BranchID: main.ID, SourceBranchID: main.ID, SourceLsn: 0x800000, PreserveUnderName: "main_old",
			})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
					t.Fatal(err)
				}
			}
			bs, _ := e.svc.ListBranches(ctx, pid)
			backup := bs[slices.IndexFunc(bs, func(b core.Branch) bool { return b.Name == "main_old" })]
			got := e.get(t, main.ID)
			tl, _ := e.store.Timeline(got.CurrentTimelineID)
			spec, _ := e.st.Timeline(e.res.Project.TenantID, got.CurrentTimelineID)
			if backup.ParentID != "" || backup.CurrentTimelineID != main.CurrentTimelineID {
				t.Fatalf("backup %+v", backup)
			}
			if reject {
				// The backup keeps the history the branch reads.
				if got.ParentID != backup.ID || tl.AncestorTimelineID != main.CurrentTimelineID {
					t.Fatalf("branch %+v, timeline %+v", got, tl)
				}
				return
			}
			// Both stay roots: storage and the metadata forget the ancestor.
			if got.ParentID != "" || !tl.AncestorTimelineID.IsZero() || tl.AncestorLsn != 0 || !spec.AncestorTimelineID.IsZero() {
				t.Fatalf("branch %+v, timeline %+v, storage %+v", got, tl, spec)
			}
			// The data is still inherited: the compute drops the
			// subscriptions once.
			if cc := e.config(t, e.res.Endpoint.ID); !cc.InheritedData {
				t.Fatal("restored root: subscriptions kept")
			}
			// The backup has no child now, so it can be deleted.
			if _, err := e.svc.DeleteBranch(ctx, noIdem, pid, backup.ID); err != nil {
				t.Fatalf("delete backup: %v", err)
			}
		})
	}
}

func TestRestoreBranchLease(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	res, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: main.ID, SourceLsn: 0x800000,
	})
	if err != nil {
		t.Fatal(err)
	}
	op := res.Operations[0]
	var r core.BranchRestore
	if err := e.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		r, err = tx.GetBranchRestore(ctx, op.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A lease storage cannot take now is retried, before anything is created.
	e.st.Err = func(m string) error {
		if m == "LeaseLsn" {
			return errors.New("shard 1 does not answer")
		}
		return nil
	}
	if err := runStorageOp(t, e.ops, op); err == nil || core.IsOperationFailure(err) {
		t.Fatalf("lease unavailable: %v", err)
	}
	if _, ok := e.st.Timeline(e.res.Project.TenantID, r.NewTimelineID); ok {
		t.Fatal("timeline created without a lease")
	}
	if tl, _ := e.store.Timeline(r.NewTimelineID); tl.DeletedAt != nil {
		t.Fatal("timeline marked deleted on a retryable error")
	}

	// A refused lease leaves the decision to the create, which may find
	// the timeline an earlier attempt created; here storage still has the
	// history, and the restore goes through.
	e.st.Err = func(m string) error {
		if m == "LeaseLsn" {
			return fmt.Errorf("%w: below the planned gc cutoff", core.ErrStorageRejected)
		}
		return nil
	}
	if err := runStorageOp(t, e.ops, op); err != nil {
		t.Fatalf("lease refused: %v", err)
	}
	if got := e.get(t, dev.Branch.ID); got.CurrentTimelineID != r.NewTimelineID {
		t.Fatalf("branch not restored: %+v", got)
	}
}

func TestRestoreBranchRejected(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	old := dev.Branch.CurrentTimelineID

	// From the parent at an LSN storage does not have yet.
	res, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: main.ID, SourceLsn: e.st.Head + 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runStorageOp(t, e.ops, res.Operations[0]); !core.IsOperationFailure(err) {
		t.Fatalf("future LSN: %v", err)
	}
	if got := e.get(t, dev.Branch.ID); got.CurrentTimelineID != old {
		t.Fatalf("branch moved: %+v", got)
	}
	// The restore's timeline never existed in storage and is marked gone.
	var r core.BranchRestore
	if err := e.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		r, err = tx.GetBranchRestore(ctx, res.Operations[0].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if tl, _ := e.store.Timeline(r.NewTimelineID); tl.DeletedAt == nil || r.OldTimelineID != old || r.SourceBranchID != main.ID {
		t.Fatalf("restore %+v, timeline %+v", r, tl)
	}
	if tl, _ := e.store.Timeline(old); tl.DeletedAt != nil {
		t.Fatal("old timeline deleted")
	}
	// delete_timeline finds nothing to delete.
	if err := runStorageOp(t, e.ops, opFor(res.Operations, core.ActionDeleteTimeline)); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("delete after a failed restore: %v", err)
	}
	if _, ok := e.st.Timeline(e.res.Project.TenantID, old); !ok {
		t.Fatal("old timeline gone from storage")
	}
}

func TestRestoreBranchToTimestamp(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main := e.res.Project.ID, e.res.Branch
	dev := e.branch(t, "dev", "", 0)
	expiring := e.branch(t, "tmp", "", time.Hour)
	ts := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	in := control.RestoreBranchInput{ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: main.ID, SourceTimestamp: ts}

	// Without a HistoryReader the service cannot resolve timestamps.
	if _, err := e.svc.RestoreBranch(ctx, noIdem, in); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Fatalf("no history reader: %v", err)
	}
	svc := control.New(e.store, e.jobs, control.Config{RegionID: "local", History: e.st})

	var asked []pgident.TimelineID
	kind := core.LsnPast
	e.st.LsnAt = func(tl pgident.TimelineID, got time.Time) core.LsnAtTime {
		asked = append(asked, tl)
		if !got.Equal(ts) {
			t.Errorf("asked for %s, want %s", got, ts)
		}
		return core.LsnAtTime{Lsn: 0x800000, Kind: kind}
	}
	for name, tc := range map[string]struct {
		mod  func(*control.RestoreBranchInput)
		want error
	}{
		"future":       {func(in *control.RestoreBranchInput) { in.SourceTimestamp = time.Now().Add(time.Hour) }, core.ErrInvalidArgument},
		"LSN and time": {func(in *control.RestoreBranchInput) { in.SourceLsn = 0x10 }, core.ErrInvalidArgument},
		"expiring":     {func(in *control.RestoreBranchInput) { in.SourceBranchID = expiring.Branch.ID }, core.ErrInvalidArgument},
		"past":         {func(*control.RestoreBranchInput) {}, core.ErrInvalidArgument},
	} {
		bad := in
		tc.mod(&bad)
		if _, err := svc.RestoreBranch(ctx, noIdem, bad); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("storage asked %d times, want once (for past)", len(asked))
	}
	kind = core.LsnNoData
	if _, err := svc.RestoreBranch(ctx, noIdem, in); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Fatalf("nodata: %v", err)
	}
	e.st.Err = func(string) error { return core.ErrStorageUnavailable }
	if _, err := svc.RestoreBranch(ctx, noIdem, in); !errors.Is(err, core.ErrStorageUnavailable) {
		t.Fatalf("storage down: %v", err)
	}
	e.st.Err = nil

	// present and future both give the last commit at or before the time,
	// resolved on the source's current timeline.
	for _, k := range []core.LsnKind{core.LsnFuture, core.LsnPresent} {
		kind = k
		asked = nil
		idem := control.Idempotency{Principal: "p", Key: "restore-" + string(k)}
		res, err := svc.RestoreBranch(ctx, idem, in)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if len(asked) != 1 || asked[0] != main.CurrentTimelineID {
			t.Fatalf("%s: asked %v", k, asked)
		}
		var r core.BranchRestore
		if err := e.store.ReadTx(ctx, func(tx core.Tx) error {
			var err error
			r, err = tx.GetBranchRestore(ctx, res.Operations[0].ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if tl, _ := e.store.Timeline(r.NewTimelineID); tl.AncestorTimelineID != main.CurrentTimelineID || tl.AncestorLsn != 0x800000 {
			t.Fatalf("%s: new timeline %+v", k, tl)
		}
		// A replay answers from the stored response without asking
		// storage again, even if the time has left the history since.
		kind = core.LsnPast
		again, err := svc.RestoreBranch(ctx, idem, in)
		if err != nil || again.Operations[0].ID != res.Operations[0].ID || len(asked) != 1 {
			t.Fatalf("%s: replay %v, %d storage calls", k, err, len(asked))
		}
		if err := runStorageOp(t, e.ops, res.Operations[0]); err != nil {
			t.Fatal(err)
		}
		e.store.FinishOperations()
	}
}

// fail marks an unfinished Operation failed, as the job runner does when
// its attempts run out.
func (e *restoreEnv) fail(t *testing.T, op core.Operation) {
	t.Helper()
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		cur, err := tx.GetOperation(context.Background(), op.ProjectID, op.ID)
		if err != nil {
			return err
		}
		next := cur
		if err := next.Transition(core.OperationFailed, time.Now()); err != nil {
			return err
		}
		_, err = tx.UpdateOperationStatus(context.Background(), &next, cur.Status)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReapTimelines(t *testing.T) {
	e := newRestoreEnv(t)
	ctx := context.Background()
	pid, main, tenant := e.res.Project.ID, e.res.Branch, e.res.Project.TenantID
	dev := e.branch(t, "dev", "", 0)
	other := e.branch(t, "other", "", 0)
	clock := time.Now()
	sw := control.NewSweeper(e.svc, e.rt, control.SweeperConfig{Now: func() time.Time { return clock }})
	reap := func(step string, want int) {
		t.Helper()
		if n, err := sw.ReapTimelines(ctx); err != nil || n != want {
			t.Fatalf("%s: scheduled %d %v, want %d", step, n, err, want)
		}
	}
	scheduled := func() core.Operation {
		t.Helper()
		ops := e.store.Operations(pid)
		op := ops[len(ops)-1]
		if op.Action != core.ActionDeleteTimeline || op.Status.IsTerminal() {
			t.Fatalf("last operation %+v", op)
		}
		return op
	}

	// A restore whose job created the timeline in storage and then ran out
	// of attempts before it swapped the branch.
	res, err := e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{
		ProjectID: pid, BranchID: dev.Branch.ID, SourceBranchID: main.ID, SourceLsn: 0x800000,
	})
	if err != nil {
		t.Fatal(err)
	}
	var r core.BranchRestore
	if err := e.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		r, err = tx.GetBranchRestore(ctx, res.Operations[0].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reap("restore unfinished", 0)
	if _, err := e.st.CreateTimeline(ctx, tenant, core.TimelineSpec{ID: r.NewTimelineID, AncestorTimelineID: main.CurrentTimelineID, AncestorLsn: 0x800000}); err != nil {
		t.Fatal(err)
	}
	e.fail(t, res.Operations[0])
	// Its follow-ups were skipped; the restore's delete_timeline would
	// have found the orphan, but the job runner skips it after a failed
	// restore.
	e.store.FinishOperations()

	reap("within the grace period", 0)
	clock = clock.Add(2 * time.Hour)
	reap("failed restore", 1)
	del := scheduled()
	if del.BranchID != dev.Branch.ID {
		t.Fatalf("scheduled on %s, want dev", del.BranchID)
	}
	reap("while delete_timeline is unfinished", 0)
	if err := runStorageOp(t, e.ops, del); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.st.Timeline(tenant, r.NewTimelineID); ok {
		t.Fatal("orphan still in storage")
	}
	if tl, _ := e.store.Timeline(r.NewTimelineID); tl.DeletedAt == nil {
		t.Fatal("orphan not marked deleted")
	}
	if got := e.get(t, dev.Branch.ID); got.CurrentTimelineID != dev.Branch.CurrentTimelineID {
		t.Fatalf("dev moved: %+v", got)
	}
	if _, ok := e.st.Timeline(tenant, dev.Branch.CurrentTimelineID); !ok {
		t.Fatal("dev's timeline deleted")
	}
	e.store.FinishOperations()
	reap("after the deletion", 0)

	// A deleted branch whose delete_timeline ran out of attempts.
	dr, err := e.svc.DeleteBranch(ctx, noIdem, pid, other.Branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.st.Err = func(m string) error {
		if m == "DeleteTimeline" {
			return errors.New("storage down")
		}
		return nil
	}
	first := opFor(dr.Operations, core.ActionDeleteTimeline)
	if err := runStorageOp(t, e.ops, first); err == nil || core.IsOperationFailure(err) {
		t.Fatalf("delete while storage is down: %v", err)
	}
	e.st.Err = nil
	e.fail(t, first)
	e.store.FinishOperations()
	reap("exhausted delete_timeline", 1)
	if del := scheduled(); del.BranchID != other.Branch.ID {
		t.Fatalf("scheduled on %s, want other", del.BranchID)
	} else if err := runStorageOp(t, e.ops, del); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.st.Timeline(tenant, other.Branch.CurrentTimelineID); ok {
		t.Fatal("deleted branch's timeline still in storage")
	}
	e.store.FinishOperations()
	reap("all clean", 0)
}
