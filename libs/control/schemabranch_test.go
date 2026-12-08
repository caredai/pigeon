package control_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// schemaFake stands in for compute_ctl's /database_schema and the loader.
type schemaFake struct {
	mu      sync.Mutex
	dumps   []string // "<compute id>/<database>"
	loads   []core.SchemaLoadTarget
	sealed  []core.SchemaLoadTarget
	missing map[string]bool
	loadErr error
	// during runs inside each load, while the temporary computes run.
	during func(core.SchemaLoadTarget)
}

func (f *schemaFake) dump(_ context.Context, c core.ComputeInstance, db string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing[db] {
		return nil, core.ErrNotFound
	}
	f.dumps = append(f.dumps, c.ComputeID+"/"+db)
	return io.NopCloser(strings.NewReader("-- schema of " + db)), nil
}

func (f *schemaFake) LoadSchema(_ context.Context, t core.SchemaLoadTarget, dump io.Reader) (core.SchemaLoadStats, error) {
	b, _ := io.ReadAll(dump)
	if string(b) != "-- schema of "+t.Database {
		return core.SchemaLoadStats{}, errors.New("wrong dump")
	}
	if f.during != nil {
		f.during(t)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads = append(f.loads, t)
	return core.SchemaLoadStats{Applied: 2, Skipped: 1}, f.loadErr
}

func (f *schemaFake) SealRole(_ context.Context, t core.SchemaLoadTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sealed = append(f.sealed, t)
	return nil
}

type schemaEnv struct {
	*sweepEnv
	fake       *schemaFake
	hist       *history
	terminated []string
}

func newSchemaEnv(t *testing.T) *schemaEnv {
	t.Helper()
	se := &schemaEnv{fake: &schemaFake{missing: map[string]bool{}}, hist: &history{low: 0x1000000, last: 0x3000000}}
	s := &sweepEnv{computeEnv: newComputeEnv(t, func(c *control.ComputesConfig) {
		c.History = se.hist
		c.SchemaDump = se.fake.dump
		c.SchemaLoad = se.fake
		c.RoleSecret = controltest.RoleSecret()
		c.Terminate = func(_ context.Context, inst core.ComputeInstance) error {
			se.terminated = append(se.terminated, inst.ComputeID)
			return nil
		}
	})}
	s.clock = time.Now().UTC()
	s.lastActive = s.clock
	s.sw = control.NewSweeper(s.svc, s.rt, control.SweeperConfig{
		Activity: func(context.Context, core.ComputeInstance) (time.Time, error) { return s.lastActive, nil },
		Now:      func() time.Time { return s.clock },
	})
	se.sweepEnv = s
	return se
}

func (e *schemaEnv) copyOf(t *testing.T, branchID string) core.SchemaCopy {
	t.Helper()
	var cp core.SchemaCopy
	err := e.store.ReadTx(context.Background(), func(tx core.Tx) error {
		var err error
		cp, err = tx.GetSchemaCopy(context.Background(), branchID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return cp
}

func (e *schemaEnv) setOpStatus(t *testing.T, op core.Operation, status core.OperationStatus) {
	t.Helper()
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		cur, err := tx.GetOperation(context.Background(), op.ProjectID, op.ID)
		if err != nil {
			return err
		}
		// Through running, as the job runner would.
		for _, next := range []core.OperationStatus{core.OperationRunning, status} {
			if cur.Status == next || !cur.Status.CanTransition(next) {
				continue
			}
			from := cur.Status
			cur.Status = next
			if _, err := tx.UpdateOperationStatus(context.Background(), &cur, from); err != nil {
				return err
			}
		}
		if cur.Status != status {
			t.Fatalf("operation %s is %s, not %s", op.ID, cur.Status, status)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// newSchemaBranch creates a project whose main branch has two roles and
// databases, and a schema-only branch of main with an endpoint. Only the
// project's Operations are finished.
func (e *schemaEnv) newSchemaBranch(t *testing.T, limits func(*core.ProjectLimits)) (control.CreateProjectResult, control.BranchResult) {
	t.Helper()
	res := e.newProject(t, func(in *control.CreateProjectInput) {
		if limits != nil {
			limits(&in.Limits)
		}
	})
	e.store.SetBranchRoles(res.Branch.ID,
		[]core.Role{{Name: "owner", SCRAMVerifier: controltest.FakeVerifier}, {Name: "app", SCRAMVerifier: controltest.FakeVerifier}},
		[]core.Database{{Name: "zeta", Owner: "app"}, {Name: "alpha", Owner: "owner"}})
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{
		ProjectID: res.Project.ID, Name: "schema", SchemaOnly: true, Endpoint: &control.ComputeSettings{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, br
}

func (e *schemaEnv) runSchemaOp(t *testing.T, op core.Operation) error {
	t.Helper()
	h, ok := e.cpu.OperationHandlers()[core.ActionCreateSchemaBranch]
	if !ok {
		t.Fatal("no create_schema_only_branch handler")
	}
	return h.HandleOperation(context.Background(), op)
}

func TestCreateSchemaOnlyBranch(t *testing.T) {
	e := newSchemaEnv(t)
	ctx := context.Background()
	res, br := e.newSchemaBranch(t, nil)
	b := br.Branch
	if b.Kind != core.BranchSchemaOnly || !b.IsRoot() || b.CurrentTimelineID == res.Branch.CurrentTimelineID {
		t.Fatalf("branch %+v", b)
	}
	if tl, ok := e.store.Timeline(b.CurrentTimelineID); !ok || !tl.AncestorTimelineID.IsZero() || tl.AncestorLsn != 0 {
		t.Fatalf("timeline %+v", tl)
	}
	ops := br.Operations
	if got := actions(ops); !slices.Equal(got, []core.OperationAction{core.ActionCreateTimeline, core.ActionCreateSchemaBranch, core.ActionStartCompute}) {
		t.Fatalf("operations %v", got)
	}
	if ops[1].DependsOn != ops[0].ID || ops[2].DependsOn != ops[1].ID {
		t.Errorf("dependencies %+v", ops)
	}
	cp := e.copyOf(t, b.ID)
	if cp.SourceBranchID != res.Branch.ID || cp.OperationID != ops[1].ID || cp.ProjectID != res.Project.ID || cp.FinishedAt != nil {
		t.Errorf("copy %+v", cp)
	}
	if roles, dbs := e.store.BranchAccess(b.ID); !slices.Equal(roles, []string{"app", "owner"}) && !slices.Equal(roles, []string{"owner", "app"}) || len(dbs) != 2 {
		t.Errorf("access %v %v", roles, dbs)
	}
	e.checkJobs(t, res.Project.ID)

	// A schema-only branch copies the head: no LSN.
	_, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, SchemaOnly: true, ParentLsn: 0x2000000})
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("with an LSN: %v", err)
	}
	// The copy holds its branch exclusively and its source shared: another
	// schema-only branch of the same source may start, but the branch
	// itself cannot have children yet.
	e.setOpStatus(t, ops[0], core.OperationFinished)
	e.setOpStatus(t, ops[1], core.OperationRunning)
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, SchemaOnly: true}); err != nil {
		t.Errorf("second schema-only branch: %v", err)
	}
	_, err = e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, ParentID: b.ID})
	var locked *control.LockedError
	if !errors.As(err, &locked) || locked.Blocking[0].ID != ops[1].ID {
		t.Errorf("child of a branch being copied: %v", err)
	}
}

func TestSchemaOnlySourceIsLocked(t *testing.T) {
	e := newSchemaEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	src, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, Name: "src"})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	br, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, ParentID: src.Branch.ID, SchemaOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if br.Branch.ParentID != "" || e.copyOf(t, br.Branch.ID).SourceBranchID != src.Branch.ID {
		t.Fatalf("branch %+v", br.Branch)
	}
	_, err = e.svc.DeleteBranch(ctx, noIdem, res.Project.ID, src.Branch.ID)
	var locked *control.LockedError
	if !errors.As(err, &locked) || !slices.ContainsFunc(locked.Blocking, func(op core.Operation) bool { return op.Action == core.ActionCreateSchemaBranch }) {
		t.Fatalf("delete the source while copying: %v", err)
	}
	e.store.FinishOperations()
	if _, err := e.svc.DeleteBranch(ctx, noIdem, res.Project.ID, src.Branch.ID); err != nil {
		t.Fatalf("delete the source afterwards: %v", err)
	}
}

func TestSchemaOnlyRootLimit(t *testing.T) {
	e := newSchemaEnv(t)
	res := e.newProject(t, func(in *control.CreateProjectInput) { in.Limits.MaxRootBranches = 1 })
	_, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, SchemaOnly: true})
	if !errors.Is(err, core.ErrLimitExceeded) {
		t.Fatalf("root branch limit: %v", err)
	}
	// Child branches do not count against it.
	if _, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: res.Project.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateSchemaBranchHandler(t *testing.T) {
	e := newSchemaEnv(t)
	ctx := context.Background()
	res, br := e.newSchemaBranch(t, func(l *core.ProjectLimits) { l.MaxSchemaOnlyBranchBytes = 1536<<20 - 1 })
	b, ep, op := br.Branch, br.Endpoints[0], br.Operations[1]
	// create_timeline has run; create_schema_only_branch is running.
	e.setOpStatus(t, br.Operations[0], core.OperationFinished)
	e.setOpStatus(t, op, core.OperationRunning)

	// The proxy cannot start the branch's compute meanwhile.
	if _, err := e.cpu.WakeCompute(ctx, ep.ID); !errors.Is(err, control.ErrComputeBusy) {
		t.Fatalf("wake during the copy: %v", err)
	}

	var srcCfg, dstCfg control.ComputeConfig
	e.fake.during = func(core.SchemaLoadTarget) {
		cp := e.copyOf(t, b.ID)
		var err error
		if srcCfg, err = e.cpu.ComputeConfig(ctx, cp.SourceComputeID); err != nil {
			t.Errorf("source config: %v", err)
		}
		if dstCfg, err = e.cpu.ComputeConfig(ctx, cp.TargetComputeID); err != nil {
			t.Errorf("target config: %v", err)
		}
	}
	if err := e.runSchemaOp(t, op); err != nil {
		t.Fatal(err)
	}
	cp := e.copyOf(t, b.ID)
	if !cp.Initialized() || cp.FinishedAt == nil || cp.LoadStartedAt == nil || cp.RoleVerifier != "" ||
		cp.SourceTimelineID != res.Branch.CurrentTimelineID || cp.SourceLsn != 0x3000000 {
		t.Fatalf("copy %+v", cp)
	}

	// The source compute read main at its head; the target ran on the
	// new branch with the restore role.
	if srcCfg.StaticLsn != 0x3000000 || srcCfg.Branch.ID != res.Branch.ID || srcCfg.Endpoint.Type != core.EndpointReadOnly ||
		srcCfg.Endpoint.ID != core.SchemaCopyRuntimeKey(b.ID, false) || srcCfg.RestoreRole != nil || srcCfg.SuspendTimeoutSeconds != -1 {
		t.Errorf("source config %+v", srcCfg)
	}
	if dstCfg.Branch.ID != b.ID || dstCfg.StaticLsn.IsValid() || dstCfg.Endpoint.Type != core.EndpointReadWrite ||
		dstCfg.RestoreRole == nil || dstCfg.RestoreRole.Name != core.SchemaRestoreRole || !strings.HasPrefix(dstCfg.RestoreRole.SCRAMVerifier, "SCRAM-SHA-256$") ||
		slices.Contains(dstCfg.DeletedRoles, core.SchemaRestoreRole) || dstCfg.Settings["neon.max_cluster_size"] != "1536" {
		t.Errorf("target config %+v", dstCfg)
	}
	launches := e.rt.Launches()
	if len(launches) != 2 || launches[0].EndpointID != core.SchemaCopyRuntimeKey(b.ID, false) || launches[0].BranchID != res.Branch.ID ||
		launches[1].EndpointID != core.SchemaCopyRuntimeKey(b.ID, true) || launches[1].BranchID != b.ID ||
		launches[0].Bounds != control.TimeTravelBounds || launches[1].SpecToken != "token-for-"+cp.TargetComputeID {
		t.Errorf("launches %+v", launches)
	}

	// Every database, in name order, as the restore role, into the target.
	if !slices.Equal(e.fake.dumps, []string{cp.SourceComputeID + "/alpha", cp.SourceComputeID + "/zeta"}) {
		t.Errorf("dumps %v", e.fake.dumps)
	}
	if len(e.fake.loads) != 2 || e.fake.loads[0].Database != "alpha" || e.fake.loads[0].DatabaseOwner != "owner" ||
		e.fake.loads[1].DatabaseOwner != "app" || e.fake.loads[0].User != core.SchemaRestoreRole ||
		e.fake.loads[0].Password != "pw-1" || e.fake.loads[0].Addr != "10.0.0.1:5432" {
		t.Errorf("loads %+v", e.fake.loads)
	}
	if len(e.fake.sealed) != 1 || !slices.Equal(e.terminated, []string{cp.TargetComputeID}) {
		t.Errorf("sealed %v terminated %v", e.fake.sealed, e.terminated)
	}
	// Both temporary computes are gone, and so are their configurations.
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
	if _, err := e.cpu.ComputeConfig(ctx, cp.TargetComputeID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("config after the copy: %v", err)
	}

	// Done twice is done once.
	if err := e.runSchemaOp(t, op); err != nil || len(e.rt.Launches()) != 2 {
		t.Fatalf("rerun: %v", err)
	}

	// The branch's own compute starts, drops the restore role, and is
	// capped.
	e.store.FinishOperations()
	w, err := e.cpu.WakeCompute(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cc.DeletedRoles, core.SchemaRestoreRole) || cc.RestoreRole != nil || cc.InheritedData ||
		cc.Settings["neon.max_cluster_size"] != "1536" {
		t.Errorf("branch config %+v", cc)
	}
}

func TestCreateSchemaBranchFailure(t *testing.T) {
	e := newSchemaEnv(t)
	ctx := context.Background()
	_, br := e.newSchemaBranch(t, nil)
	b, ep, op := br.Branch, br.Endpoints[0], br.Operations[1]
	e.fake.missing["zeta"] = true
	e.fake.loadErr = errors.New("relation already exists")

	err := e.runSchemaOp(t, op)
	if !core.IsOperationFailure(err) || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("handler: %v", err)
	}
	cp := e.copyOf(t, b.ID)
	if cp.Initialized() || cp.FinishedAt == nil || cp.RoleVerifier != "" {
		t.Fatalf("copy %+v", cp)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
	// The branch never starts; its start_compute is skipped.
	e.setOpStatus(t, op, core.OperationFailed)
	if _, err := e.cpu.WakeCompute(ctx, ep.ID); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Fatalf("wake: %v", err)
	}
	if err := runOp(t, e.computeEnv, core.ActionStartCompute, ep.ID); !errors.Is(err, core.ErrOperationSkipped) {
		t.Fatalf("start_compute: %v", err)
	}
	if err := e.runSchemaOp(t, op); !core.IsOperationFailure(err) {
		t.Fatalf("rerun: %v", err)
	}
}

func TestCreateSchemaBranchRetries(t *testing.T) {
	e := newSchemaEnv(t)
	ctx := context.Background()
	_, br := e.newSchemaBranch(t, nil)
	b, op := br.Branch, br.Operations[1]

	// Storage is unavailable: retry without starting anything.
	e.hist.err = core.ErrStorageUnavailable
	if err := e.runSchemaOp(t, op); err == nil || core.IsOperationFailure(err) {
		t.Fatalf("storage down: %v", err)
	}
	// The source compute never gets ready: stop both and retry with new
	// computes.
	e.hist.err = nil
	e.rt.FailStartWith(errors.New("no capacity"))
	if err := e.runSchemaOp(t, op); err == nil || core.IsOperationFailure(err) {
		t.Fatalf("start failure: %v", err)
	}
	first := e.copyOf(t, b.ID)
	e.rt.FailStartWith(nil)
	if err := e.runSchemaOp(t, op); err != nil {
		t.Fatal(err)
	}
	cp := e.copyOf(t, b.ID)
	if cp.SourceComputeID == first.SourceComputeID || cp.SourceLsn != first.SourceLsn || !cp.Initialized() {
		t.Errorf("retry: %+v after %+v", cp, first)
	}

	// An attempt that died while loading cannot be resumed.
	br2 := e.newSchemaBranchOf(t, br.Branch.ProjectID)
	at := time.Now()
	cp2 := e.copyOf(t, br2.Branch.ID)
	cp2.LoadStartedAt, cp2.SourceComputeID = &at, "compute-old"
	if err := e.store.InTx(ctx, func(tx core.Tx) error { return tx.UpdateSchemaCopy(ctx, &cp2) }); err != nil {
		t.Fatal(err)
	}
	e.rt.Put(core.ComputeInstance{EndpointID: core.SchemaCopyRuntimeKey(br2.Branch.ID, false), ComputeID: "compute-old", Phase: core.ComputePhaseRunning})
	if err := e.runSchemaOp(t, br2.Operations[1]); !core.IsOperationFailure(err) || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("interrupted: %v", err)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
}

// newSchemaBranchOf adds a schema-only branch of the default branch.
func (e *schemaEnv) newSchemaBranchOf(t *testing.T, projectID string) control.BranchResult {
	t.Helper()
	e.store.FinishOperations()
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: projectID, SchemaOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	return br
}

func TestSchemaCopyCleanup(t *testing.T) {
	e := newSchemaEnv(t)
	ctx := context.Background()
	_, br := e.newSchemaBranch(t, nil)
	b, ep, op := br.Branch, br.Endpoints[0], br.Operations[1]
	src, dst := core.SchemaCopyRuntimeKey(b.ID, false), core.SchemaCopyRuntimeKey(b.ID, true)
	cp := e.copyOf(t, b.ID)
	cp.SourceComputeID, cp.TargetComputeID = "compute-src", "compute-dst"
	cp.SourceTimelineID, cp.SourceLsn = pgident.NewTimelineID(), 0x2000000
	if err := e.store.InTx(ctx, func(tx core.Tx) error { return tx.UpdateSchemaCopy(ctx, &cp) }); err != nil {
		t.Fatal(err)
	}
	e.rt.Put(core.ComputeInstance{EndpointID: src, ComputeID: "compute-src", Phase: core.ComputePhaseRunning})
	e.rt.Put(core.ComputeInstance{EndpointID: dst, ComputeID: "compute-dst", Phase: core.ComputePhaseRunning})

	// While the Operation runs, the orphan sweep leaves its computes.
	e.setOpStatus(t, br.Operations[0], core.OperationFinished)
	e.setOpStatus(t, op, core.OperationRunning)
	if _, err := e.sw.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 2 {
		t.Fatalf("reaped a running copy: %+v", insts)
	}
	// Cancelled midway: a wake-up cleans up and refuses.
	e.setOpStatus(t, op, core.OperationCancelling)
	e.setOpStatus(t, op, core.OperationCancelled)
	if _, err := e.cpu.WakeCompute(ctx, ep.ID); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Fatalf("wake: %v", err)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
	if cp := e.copyOf(t, b.ID); cp.FinishedAt == nil {
		t.Error("not finished")
	}
	// The orphan sweep also stops leftovers of a finished copy.
	e.rt.Put(core.ComputeInstance{EndpointID: src, ComputeID: "compute-src", Phase: core.ComputePhaseRunning})
	if _, err := e.sw.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
}

func TestSchemaOnlyNotConfigured(t *testing.T) {
	e := newComputeEnv(t, nil)
	res := e.newProject(t)
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, SchemaOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	h := e.cpu.OperationHandlers()[core.ActionCreateSchemaBranch]
	if err := h.HandleOperation(context.Background(), br.Operations[1]); !core.IsOperationFailure(err) {
		t.Fatalf("unconfigured: %v", err)
	}
}
