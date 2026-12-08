package control_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

type env struct {
	store *controltest.Store
	jobs  *controltest.Jobs
	svc   *control.Service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, jobs := controltest.NewStore(), &controltest.Jobs{}
	return &env{store: st, jobs: jobs, svc: control.New(st, jobs, control.Config{RegionID: "local", RoleSecret: controltest.RoleSecret()})}
}

var noIdem control.Idempotency

var testLimits = core.ProjectLimits{
	MinCU: 0.25, MaxCU: 8, AllowDisableSuspend: true,
	MaxBranches: 10, MaxReadReplicasPerBranch: 2, HistoryRetentionMax: 7 * 24 * time.Hour,
}

// newProject creates a project and finishes its Operations.
func (e *env) newProject(t *testing.T, mod ...func(*control.CreateProjectInput)) control.CreateProjectResult {
	t.Helper()
	in := control.CreateProjectInput{Name: "demo", HistoryRetention: 24 * time.Hour, Limits: testLimits}
	for _, m := range mod {
		m(&in)
	}
	res, err := e.svc.CreateProject(context.Background(), noIdem, in)
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	return res
}

func actions(ops []core.Operation) []core.OperationAction {
	out := make([]core.OperationAction, len(ops))
	for i, op := range ops {
		out[i] = op.Action
	}
	return out
}

func ptr[T any](v T) *T { return &v }

// checkJobs checks that every Operation has exactly one committed job.
func (e *env) checkJobs(t *testing.T, projectID string) {
	t.Helper()
	jobs := map[string]int{}
	for _, j := range e.store.Jobs() {
		jobs[j.OperationID]++
	}
	ops := e.store.Operations(projectID)
	for _, op := range ops {
		if jobs[op.ID] != 1 {
			t.Errorf("operation %s (%s) has %d jobs", op.ID, op.Action, jobs[op.ID])
		}
	}
}

func TestCreateProject(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res, err := e.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "demo", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	p, b, ep := res.Project, res.Branch, res.Endpoint
	if p.PgVersion != core.PgVersionGA || p.RegionID != "local" || p.TenantID.IsZero() {
		t.Errorf("project %+v", p)
	}
	if b.Name != "main" || !b.Default || !b.IsRoot() || b.ProjectID != p.ID {
		t.Errorf("branch %+v", b)
	}
	if ep.Type != core.EndpointReadWrite || ep.State != core.ComputeInit || ep.Bounds != control.DefaultBounds || ep.BranchID != b.ID {
		t.Errorf("endpoint %+v", ep)
	}
	if got := actions(res.Operations); !slices.Equal(got, []core.OperationAction{core.ActionCreateTimeline, core.ActionStartCompute}) {
		t.Errorf("operations %v", got)
	}
	for _, op := range res.Operations {
		if op.Status != core.OperationScheduling || op.ProjectID != p.ID || op.BranchID != b.ID {
			t.Errorf("operation %+v", op)
		}
	}
	e.checkJobs(t, p.ID)
	got, err := e.svc.GetProject(ctx, p.ID)
	if err != nil || got.Name != "demo" {
		t.Fatalf("get: %+v %v", got, err)
	}

	// A project created suspended gets no compute start.
	res, err = e.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{
		Name: "suspended", Limits: core.ProjectLimits{Suspended: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res.Operations); !slices.Equal(got, []core.OperationAction{core.ActionCreateTimeline}) {
		t.Errorf("suspended project operations %v", got)
	}
}

func TestCreateProjectValidation(t *testing.T) {
	cases := []struct {
		name string
		in   control.CreateProjectInput
		want error
	}{
		{"empty name", control.CreateProjectInput{}, core.ErrInvalidArgument},
		{"long name", control.CreateProjectInput{Name: string(make([]rune, 65))}, core.ErrInvalidArgument},
		{"pg 18", control.CreateProjectInput{Name: "p", PgVersion: 18}, core.ErrInvalidArgument},
		{"baseline pg 17", control.CreateProjectInput{Name: "p", PgVersion: 17}, core.ErrInvalidArgument},
		{"bad limits", control.CreateProjectInput{Name: "p", Limits: core.ProjectLimits{MinCU: 4, MaxCU: 2}}, core.ErrInvalidArgument},
		{"history above max", control.CreateProjectInput{Name: "p", HistoryRetention: 8 * 24 * time.Hour, Limits: testLimits}, core.ErrLimitExceeded},
		{"history above 30 days", control.CreateProjectInput{Name: "p", HistoryRetention: 31 * 24 * time.Hour}, core.ErrInvalidArgument},
		{"no compute size fits", control.CreateProjectInput{Name: "p", Limits: core.ProjectLimits{MinCU: 20}}, core.ErrInvalidArgument},
		{"unarchived above branches", control.CreateProjectInput{Name: "p", Limits: core.ProjectLimits{MaxBranches: 2, MaxUnarchivedBranches: 3}}, core.ErrInvalidArgument},
		{"schema-only above quota", control.CreateProjectInput{Name: "p", Limits: core.ProjectLimits{StorageQuotaBytes: 1 << 30, MaxSchemaOnlyBranchBytes: 2 << 30}}, core.ErrInvalidArgument},
		{
			"defaults above max_cu",
			control.CreateProjectInput{Name: "p", Limits: testLimits, Defaults: core.ProjectDefaults{Bounds: computeplan.Bounds{Min: 4, Max: 10}}},
			core.ErrLimitExceeded,
		},
		{
			"defaults bad suspend",
			control.CreateProjectInput{Name: "p", Defaults: core.ProjectDefaults{Bounds: computeplan.Bounds{Min: 1, Max: 2}, SuspendTimeoutSeconds: 5}},
			core.ErrInvalidArgument,
		},
	}
	for _, c := range cases {
		e := newEnv(t)
		_, err := e.svc.CreateProject(context.Background(), noIdem, c.in)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
		if n, _, _ := e.store.Counts(); n != 0 || len(e.store.Jobs()) != 0 {
			t.Errorf("%s: wrote %d projects", c.name, n)
		}
	}

	// Defaults are clamped into narrow limits.
	e := newEnv(t)
	res := e.newProject(t, func(in *control.CreateProjectInput) {
		in.Limits = core.ProjectLimits{MinCU: 1, MaxCU: 1}
	})
	if want := (computeplan.Bounds{Min: 1, Max: 1}); res.Endpoint.Bounds != want {
		t.Errorf("clamped bounds %v", res.Endpoint.Bounds)
	}
}

// A failure to enqueue jobs rolls back the business write and the
// Operations.
func TestJobFailureRollsBack(t *testing.T) {
	e := newEnv(t)
	boom := errors.New("queue down")
	e.jobs.FailWith(boom)
	if _, err := e.svc.CreateProject(context.Background(), noIdem, control.CreateProjectInput{Name: "p"}); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if p, b, ep := e.store.Counts(); p+b+ep != 0 {
		t.Fatalf("rows left behind: %d %d %d", p, b, ep)
	}

	e.jobs.FailWith(nil)
	res := e.newProject(t)
	e.jobs.FailWith(boom)
	if _, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: res.Project.ID}); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, b, _ := e.store.Counts(); b != 1 {
		t.Fatalf("branch left behind: %d", b)
	}
	if n := len(e.store.Operations(res.Project.ID)); n != 2 {
		t.Fatalf("operations left behind: %d", n)
	}
}

// A project whose limits allow only fixed sizes gets the smallest one as
// its default, with suspension disabled.
func TestCreateProjectFixedSizeDefaults(t *testing.T) {
	e := newEnv(t)
	res, err := e.svc.CreateProject(context.Background(), noIdem, control.CreateProjectInput{
		Name: "big", Limits: core.ProjectLimits{MinCU: 20, AllowFixedSizeCompute: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Project.Defaults
	if d.Bounds != (computeplan.Bounds{Min: 20, Max: 20}) || d.SuspendTimeoutSeconds != computeplan.SuspendDisabled {
		t.Errorf("defaults %+v", d)
	}
}

func TestUpdateProject(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res, err := e.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "p", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	pid := res.Project.ID

	// tenant_config only takes the project lock shared, so it runs next
	// to the unfinished create_timeline and start_compute.
	up, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{
		ProjectID: pid, Name: ptr("renamed"), HistoryRetention: ptr(48 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if up.Project.Name != "renamed" || up.Project.HistoryRetention != 48*time.Hour {
		t.Errorf("project %+v", up.Project)
	}
	if got := actions(up.Operations); !slices.Equal(got, []core.OperationAction{core.ActionTenantConfig}) {
		t.Errorf("operations %v", got)
	}

	// Suspending takes the whole project and waits for everything.
	suspended := testLimits
	suspended.Suspended = true
	_, err = e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: &suspended})
	var locked *control.LockedError
	if !errors.As(err, &locked) || !errors.Is(err, control.ErrLocked) || len(locked.Blocking) != 3 {
		t.Fatalf("suspend while busy: %v", err)
	}
	e.store.FinishOperations()
	up, err = e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: &suspended})
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(up.Operations); !slices.Equal(got, []core.OperationAction{core.ActionSuspendProject}) {
		t.Errorf("operations %v", got)
	}
	e.store.FinishOperations()
	if _, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("endpoint on suspended project: %v", err)
	}

	// History beyond the (new) limits is refused; nothing changes.
	tight := testLimits
	tight.HistoryRetentionMax = time.Hour
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Limits: &tight}); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("limits below current history: %v", err)
	}
	if p, _ := e.svc.GetProject(ctx, pid); !p.Limits.Suspended {
		t.Errorf("failed update changed the project")
	}
	e.checkJobs(t, pid)
}

func TestDeleteProject(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	res, err := e.svc.CreateProject(ctx, noIdem, control.CreateProjectInput{Name: "p", Limits: testLimits})
	if err != nil {
		t.Fatal(err)
	}
	pid := res.Project.ID
	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); !errors.Is(err, control.ErrLocked) {
		t.Fatalf("delete while creating: %v", err)
	}
	e.store.FinishOperations()
	del, err := e.svc.DeleteProject(ctx, noIdem, pid)
	if err != nil {
		t.Fatal(err)
	}
	if !del.Project.IsDeleted() || !slices.Equal(actions(del.Operations), []core.OperationAction{core.ActionSuspendProject}) {
		t.Errorf("deleted %+v %v", del.Project, actions(del.Operations))
	}
	e.store.FinishOperations()

	// The project stays readable with its delete time; its resources and
	// mutations are gone.
	if p, err := e.svc.GetProject(ctx, pid); err != nil || !p.IsDeleted() {
		t.Errorf("get deleted: %+v %v", p, err)
	}
	if _, err := e.svc.DeleteProject(ctx, noIdem, pid); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("delete twice: %v", err)
	}
	if _, err := e.svc.ListBranches(ctx, pid); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("branches of deleted project: %v", err)
	}
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: pid}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("branch in deleted project: %v", err)
	}
	if ops, err := e.svc.ListOperations(ctx, control.ListOperationsParams{ProjectID: pid}); err != nil || len(ops) != 3 {
		t.Errorf("audit log of deleted project: %d %v", len(ops), err)
	}
	if ps, err := e.svc.ListProjects(ctx, control.ListProjectsParams{}); err != nil || len(ps) != 0 {
		t.Errorf("list hides deleted: %v %v", ps, err)
	}
	if ps, err := e.svc.ListProjects(ctx, control.ListProjectsParams{ShowDeleted: true}); err != nil || len(ps) != 1 {
		t.Errorf("list with deleted: %v %v", ps, err)
	}
}

func TestListPagination(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var ids []string
	for range 5 {
		ids = append(ids, e.newProject(t).Project.ID)
	}
	var got []string
	after := ""
	for {
		page, err := e.svc.ListProjects(ctx, control.ListProjectsParams{AfterID: after, PageSize: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, p := range page {
			got = append(got, p.ID)
		}
		after = page[len(page)-1].ID
	}
	if !slices.Equal(got, ids) {
		t.Errorf("projects %v, want %v", got, ids)
	}

	pid := ids[0]
	if _, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, HistoryRetention: ptr(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ops, err := e.svc.ListOperations(ctx, control.ListOperationsParams{ProjectID: pid, PageSize: 2})
	if err != nil || len(ops) != 2 || ops[0].Action != core.ActionTenantConfig {
		t.Fatalf("newest first: %v %v", actions(ops), err)
	}
	rest, err := e.svc.ListOperations(ctx, control.ListOperationsParams{ProjectID: pid, BeforeID: ops[1].ID})
	if err != nil || !slices.Equal(actions(rest), []core.OperationAction{core.ActionCreateTimeline}) {
		t.Fatalf("second page: %v %v", actions(rest), err)
	}
	op, err := e.svc.GetOperation(ctx, pid, ops[0].ID)
	if err != nil || op.Status != core.OperationScheduling {
		t.Fatalf("get operation: %+v %v", op, err)
	}
	if _, err := e.svc.GetOperation(ctx, ids[1], ops[0].ID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("operation of another project: %v", err)
	}
}
