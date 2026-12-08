package control_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

func TestCreateBranch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res, err := e.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "p", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	pid, main := res.Project.ID, res.Branch
	e.store.SetBranchAccess(main.ID, []string{"owner"}, []string{"app"})

	// The parent's timeline is still being created.
	_, err = e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "dev"})
	var locked *control.LockedError
	if !errors.As(err, &locked) || len(locked.Blocking) != 1 || locked.Blocking[0].Action != core.ActionCreateTimeline {
		t.Fatalf("branch while parent is created: %v", err)
	}
	e.store.FinishOperations()

	br, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{
		ProjectID: pid, Name: "dev", ExpiresIn: time.Hour,
		Endpoint: &control.ComputeSettings{Bounds: computeplan.Bounds{Min: 1, Max: 4}},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := br.Branch
	if b.ParentID != main.ID || b.Default || b.Kind != core.BranchStandard || !b.IsExpiring() || b.TTL != time.Hour {
		t.Errorf("branch %+v", b)
	}
	if b.CurrentTimelineID == main.CurrentTimelineID {
		t.Error("child shares the parent's timeline")
	}
	if len(br.Endpoints) != 1 || br.Endpoints[0].Bounds.Max != 4 || br.Endpoints[0].SuspendTimeoutSeconds != res.Project.Defaults.SuspendTimeoutSeconds {
		t.Errorf("endpoints %+v", br.Endpoints)
	}
	if got := actions(br.Operations); !slices.Equal(got, []core.OperationAction{core.ActionCreateTimeline, core.ActionStartCompute}) {
		t.Errorf("operations %v", got)
	}
	if roles, dbs := e.store.BranchAccess(b.ID); !slices.Equal(roles, []string{"owner"}) || !slices.Equal(dbs, []string{"app"}) {
		t.Errorf("access not copied: %v %v", roles, dbs)
	}

	// A sibling may be created while dev is still being created, but a
	// child of dev may not; nor may anything branch from an expiring
	// branch.
	sib, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid})
	if err != nil {
		t.Fatal(err)
	}
	if len(sib.Branch.Name) != len("br-")+12 || sib.Branch.ParentID != main.ID {
		t.Errorf("generated branch %+v", sib.Branch)
	}
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, ParentID: sib.Branch.ID}); !errors.Is(err, control.ErrLocked) {
		t.Errorf("child of a branch being created: %v", err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, ParentID: b.ID}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("child of an expiring branch: %v", err)
	}

	cases := []struct {
		name string
		in   control.CreateBranchInput
		want error
	}{
		{"name taken", control.CreateBranchInput{Name: "dev"}, core.ErrAlreadyExists},
		{"unknown parent", control.CreateBranchInput{ParentID: "0193a2b4-0000-7000-8000-000000000000"}, core.ErrNotFound},
		{"protected and expiring", control.CreateBranchInput{Protected: true, ExpiresIn: time.Hour}, core.ErrInvalidArgument},
		{"expiry too far", control.CreateBranchInput{ExpiresIn: 31 * 24 * time.Hour}, core.ErrInvalidArgument},
		{"endpoint too big", control.CreateBranchInput{Endpoint: &control.ComputeSettings{Bounds: computeplan.Bounds{Min: 8, Max: 16}}}, core.ErrLimitExceeded},
		{"long name", control.CreateBranchInput{Name: string(make([]rune, 257))}, core.ErrInvalidArgument},
	}
	for _, c := range cases {
		c.in.ProjectID = pid
		if _, err := e.svc.CreateBranch(ctx, noIdem, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	e.checkJobs(t, pid)
}

func TestBranchLimits(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t, func(in *control.CreateProjectInput) {
		in.Limits.MaxBranches = 3
	})
	for i := range 2 {
		if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID}); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Fatalf("fourth branch: %v", err)
	}
}

func TestUpdateBranch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	dev, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}

	// Metadata changes need no Operation and ignore running ones.
	up, err := e.svc.UpdateBranch(ctx, noIdem, control.UpdateBranchInput{
		ProjectID: pid, BranchID: dev.Branch.ID, Name: ptr("feature"), ExpiresIn: ptr(2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if up.Branch.Name != "feature" || up.Branch.TTL != 2*time.Hour || len(up.Operations) != 0 {
		t.Errorf("update %+v", up)
	}
	got, err := e.svc.GetBranch(ctx, pid, dev.Branch.ID)
	if err != nil || got.Branch.Name != "feature" || !got.Branch.IsExpiring() {
		t.Fatalf("get %+v %v", got.Branch, err)
	}

	cases := []struct {
		name string
		in   control.UpdateBranchInput
		want error
	}{
		{"protect an expiring branch", control.UpdateBranchInput{BranchID: dev.Branch.ID, Protected: ptr(true)}, core.ErrInvalidArgument},
		{"expire the default branch", control.UpdateBranchInput{BranchID: res.Branch.ID, ExpiresIn: ptr(time.Hour)}, core.ErrInvalidArgument},
		{"take the default branch's name", control.UpdateBranchInput{BranchID: dev.Branch.ID, Name: ptr("main")}, core.ErrAlreadyExists},
		{"branch of another project", control.UpdateBranchInput{BranchID: e.newProject(t).Branch.ID, Name: ptr("x")}, core.ErrNotFound},
	}
	for _, c := range cases {
		c.in.ProjectID = pid
		if _, err := e.svc.UpdateBranch(ctx, noIdem, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}

	// Clearing the expiry allows protection.
	up, err = e.svc.UpdateBranch(ctx, noIdem, control.UpdateBranchInput{
		ProjectID: pid, BranchID: dev.Branch.ID, ExpiresIn: ptr(time.Duration(0)), Protected: ptr(true),
	})
	if err != nil || up.Branch.IsExpiring() || !up.Branch.Protected {
		t.Fatalf("protect: %+v %v", up.Branch, err)
	}
}

func TestDeleteBranch(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	dev, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "dev", Endpoint: &control.ComputeSettings{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.DeleteBranch(ctx, noIdem, pid, dev.Branch.ID); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("delete while creating: %v", err)
	}
	e.store.FinishOperations()
	child, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, ParentID: dev.Branch.ID})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()

	if _, err := e.svc.DeleteBranch(ctx, noIdem, pid, res.Branch.ID); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("delete default: %v", err)
	}
	if _, err := e.svc.DeleteBranch(ctx, noIdem, pid, dev.Branch.ID); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("delete parent: %v", err)
	}
	if _, err := e.svc.DeleteBranch(ctx, noIdem, pid, child.Branch.ID); err != nil {
		t.Fatal(err)
	}
	del, err := e.svc.DeleteBranch(ctx, noIdem, pid, dev.Branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []core.OperationAction{core.ActionSuspendCompute, core.ActionDeleteTimeline}
	if got := actions(del.Operations); !slices.Equal(got, want) || del.Operations[0].EndpointID != dev.Endpoints[0].ID {
		t.Errorf("operations %v", del.Operations)
	}
	if _, err := e.svc.GetBranch(ctx, pid, dev.Branch.ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("get deleted branch: %v", err)
	}
	if _, err := e.svc.GetEndpoint(ctx, pid, dev.Endpoints[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("get endpoint of deleted branch: %v", err)
	}
	// The name is free again.
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid, Name: "dev"}); err != nil {
		t.Errorf("reuse name: %v", err)
	}
	e.checkJobs(t, pid)
}

// A child of a protected branch gets new role passwords only when the
// project asks for them; other children keep the parent's.
func TestProtectedChildPasswords(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	pid, main := res.Project.ID, res.Branch
	verifier := func(branchID string) string {
		t.Helper()
		roles, err := e.svc.ListRoles(ctx, pid, branchID)
		if err != nil || len(roles) != 1 {
			t.Fatalf("roles %v %v", roles, err)
		}
		return roles[0].SCRAMVerifier
	}
	child := func() control.BranchResult {
		t.Helper()
		br, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid})
		if err != nil {
			t.Fatal(err)
		}
		e.store.FinishOperations()
		return br
	}
	parent := verifier(main.ID)

	// The setting is on but main is not protected.
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, ProtectedChildPasswords: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if br := child(); br.RolePasswords != nil || verifier(br.Branch.ID) != parent {
		t.Errorf("unprotected parent: %v", br.RolePasswords)
	}

	if _, err := e.svc.UpdateBranch(ctx, noIdem, control.UpdateBranchInput{ProjectID: pid, BranchID: main.ID, Protected: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	br := child()
	if len(br.RolePasswords) != 1 {
		t.Fatalf("passwords %v", br.RolePasswords)
	}
	if got := verifier(br.Branch.ID); got == parent {
		t.Error("child kept the parent's verifier")
	}
	if verifier(main.ID) != parent {
		t.Error("parent's verifier changed")
	}

	// Turned off again.
	upd, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, ProtectedChildPasswords: ptr(false)})
	if err != nil || upd.Project.ProtectedChildPasswords {
		t.Fatalf("turn off: %+v %v", upd.Project, err)
	}
	if br := child(); br.RolePasswords != nil || verifier(br.Branch.ID) != parent {
		t.Errorf("setting off: %v", br.RolePasswords)
	}
}
