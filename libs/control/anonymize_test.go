package control_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// anonFake stands in for libs/neon/anonymize.
type anonFake struct {
	mu        sync.Mutex
	inits     []core.SchemaLoadTarget
	runs      []anonRun
	sealed    int
	initErr   error
	maskErr   error
	dbRules   map[string][]core.MaskingRule // labels as set in SQL, by database
	during    func(core.SchemaLoadTarget)
	stats     core.AnonymizeStats
	lastRules []core.MaskingRule
	flushLsn  pgident.Lsn
}

type anonRun struct {
	t       core.SchemaLoadTarget
	replace bool
}

func (f *anonFake) Initialize(_ context.Context, t core.SchemaLoadTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inits = append(f.inits, t)
	return f.initErr
}

func (f *anonFake) Anonymize(_ context.Context, t core.SchemaLoadTarget, rules []core.MaskingRule, replace bool) ([]core.MaskingRule, core.AnonymizeStats, error) {
	if f.during != nil {
		f.during(t)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append(f.runs, anonRun{t, replace})
	if f.maskErr != nil {
		return nil, core.AnonymizeStats{}, f.maskErr
	}
	if replace {
		f.dbRules[t.Database] = nil
		for _, r := range rules {
			if r.DatabaseName == t.Database {
				f.dbRules[t.Database] = append(f.dbRules[t.Database], r)
			}
		}
	}
	f.lastRules = rules
	return slices.Clone(f.dbRules[t.Database]), f.stats, nil
}

func (f *anonFake) FlushLsn(context.Context, core.SchemaLoadTarget) (pgident.Lsn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flushLsn, nil
}

func (f *anonFake) SealRole(context.Context, core.SchemaLoadTarget) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sealed++
	return nil
}

type anonEnv struct {
	*schemaEnv
	anon *anonFake
}

func newAnonEnv(t *testing.T) *anonEnv {
	t.Helper()
	f := &anonFake{flushLsn: 0x2000000, dbRules: map[string][]core.MaskingRule{}, stats: core.AnonymizeStats{Tables: 1, Columns: 2, ForeignKeys: 1, Rows: 10}}
	se := &schemaEnv{fake: &schemaFake{missing: map[string]bool{}}, hist: &history{low: 0x1000000, last: 0x3000000}}
	s := &sweepEnv{computeEnv: newComputeEnv(t, func(c *control.ComputesConfig) {
		c.History = se.hist
		c.RoleSecret = controltest.RoleSecret()
		c.Anonymizer = f
		c.Terminate = func(_ context.Context, inst core.ComputeInstance) error {
			se.terminated = append(se.terminated, inst.ComputeID)
			return nil
		}
	})}
	s.sw = control.NewSweeper(s.svc, s.rt, control.SweeperConfig{})
	se.sweepEnv = s
	return &anonEnv{schemaEnv: se, anon: f}
}

func maskRule(db, table, col, fn string) core.MaskingRule {
	return core.MaskingRule{DatabaseName: db, SchemaName: "public", TableName: table, ColumnName: col, Function: fn}
}

// newAnonBranch creates a project whose main branch has two databases and
// an anonymized branch of it with an endpoint.
func (e *anonEnv) newAnonBranch(t *testing.T, start bool, rules ...core.MaskingRule) (control.CreateProjectResult, control.BranchResult) {
	t.Helper()
	res := e.newProject(t)
	e.store.SetBranchRoles(res.Branch.ID,
		[]core.Role{{Name: "owner", SCRAMVerifier: controltest.FakeVerifier}, {Name: "app", SCRAMVerifier: controltest.FakeVerifier}},
		[]core.Database{{Name: "zeta", Owner: "app"}, {Name: "alpha", Owner: "owner"}})
	e.store.FinishOperations()
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{
		ProjectID: res.Project.ID, Name: "anon", Endpoint: &control.ComputeSettings{},
		Anonymized: &control.AnonymizedBranchInput{Rules: rules, Start: start},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, br
}

func (e *anonEnv) state(t *testing.T, branchID string) core.Anonymization {
	t.Helper()
	var a core.Anonymization
	err := e.store.ReadTx(context.Background(), func(tx core.Tx) error {
		var err error
		a, err = tx.GetAnonymization(context.Background(), branchID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (e *anonEnv) run(t *testing.T, op core.Operation) error {
	t.Helper()
	h, ok := e.cpu.OperationHandlers()[op.Action]
	if !ok {
		t.Fatalf("no %s handler", op.Action)
	}
	e.setOpStatus(t, op, core.OperationRunning)
	return h.HandleOperation(context.Background(), op)
}

func TestCreateAnonymizedBranch(t *testing.T) {
	e := newAnonEnv(t)
	ctx := context.Background()
	rules := []core.MaskingRule{maskRule("alpha", "users", "email", "anon.fake_email()")}
	res, br := e.newAnonBranch(t, true, rules...)
	b := br.Branch
	if b.Kind != core.BranchAnonymized || b.ParentID != res.Branch.ID {
		t.Fatalf("branch %+v", b)
	}
	if tl, ok := e.store.Timeline(b.CurrentTimelineID); !ok || tl.AncestorTimelineID != res.Branch.CurrentTimelineID || tl.AncestorLsn != 0 {
		t.Fatalf("timeline %+v", tl)
	}
	ops := br.Operations
	want := []core.OperationAction{core.ActionCreateTimeline, core.ActionInitAnonymization, core.ActionAnonymizeBranch, core.ActionStartCompute}
	if got := actions(ops); !slices.Equal(got, want) {
		t.Fatalf("operations %v", got)
	}
	if ops[1].DependsOn != ops[0].ID || ops[2].DependsOn != ops[1].ID || ops[3].DependsOn != ops[2].ID {
		t.Errorf("dependencies %+v", ops)
	}
	a := e.state(t, b.ID)
	if a.State != core.AnonymizationCreated || a.InitOperationID != ops[1].ID || a.OperationID != ops[2].ID ||
		!a.RulesPending || !slices.Equal(a.Rules, rules) || a.SourceBranchID != res.Branch.ID || a.StartedAt == nil {
		t.Fatalf("state %+v", a)
	}
	e.checkJobs(t, res.Project.ID)

	// Nobody connects before masking has succeeded.
	if _, err := e.cpu.WakeCompute(ctx, br.Endpoints[0].ID); !errors.Is(err, control.ErrComputeBusy) {
		t.Fatalf("wake: %v", err)
	}
	// Only the head; no schema-only mix; valid rules.
	for name, in := range map[string]control.CreateBranchInput{
		"lsn":         {ProjectID: res.Project.ID, ParentLsn: 0x2000000, Anonymized: &control.AnonymizedBranchInput{}},
		"schema only": {ProjectID: res.Project.ID, SchemaOnly: true, Anonymized: &control.AnonymizedBranchInput{}},
		"bad rule":    {ProjectID: res.Project.ID, Anonymized: &control.AnonymizedBranchInput{Rules: []core.MaskingRule{{DatabaseName: "alpha", SchemaName: "public", TableName: "t", ColumnName: "c"}}}},
	} {
		if _, err := e.svc.CreateBranch(ctx, noIdem, in); !errors.Is(err, core.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The branch's data is unusable until masked: no children, no Time
	// Travel, no reset.
	e.store.FinishOperations()
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, ParentID: b.ID}); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("child before masking: %v", err)
	}
	if _, err := e.svc.ResetBranch(ctx, noIdem, res.Project.ID, b.ID, ""); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("reset: %v", err)
	}
	if _, err := e.cpu.WakeTimeTravel(ctx, br.Endpoints[0].ID, control.TimeTravelTarget{Lsn: 0x2000000}); !errors.Is(err, control.ErrWrongLsnOrTimestamp) {
		t.Errorf("time travel: %v", err)
	}
	// Deleting the read-write endpoint of an anonymized branch is blocked.
	if _, err := e.svc.DeleteEndpoint(ctx, noIdem, res.Project.ID, br.Endpoints[0].ID); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("delete read-write endpoint on anonymized branch: %v", err)
	}
}

func TestAnonymizationHandlers(t *testing.T) {
	e := newAnonEnv(t)
	ctx := context.Background()
	rules := []core.MaskingRule{maskRule("alpha", "users", "email", "anon.fake_email()")}
	res, br := e.newAnonBranch(t, true, rules...)
	b, ep, ops := br.Branch, br.Endpoints[0], br.Operations
	e.setOpStatus(t, ops[0], core.OperationFinished)

	// initialize_anonymized_branch: anon in every database, on the
	// internal compute with the internal role and anon preloaded.
	var cfg control.ComputeConfig
	if err := e.run(t, ops[1]); err != nil {
		t.Fatal(err)
	}
	a := e.state(t, b.ID)
	if a.State != core.AnonymizationAnonymizing || a.ComputeID != "" || a.RoleVerifier != "" || a.FailedAt != nil {
		t.Fatalf("after init %+v", a)
	}
	if len(e.anon.inits) != 2 || e.anon.inits[0].Database != "alpha" || e.anon.inits[0].DatabaseOwner != "owner" ||
		e.anon.inits[1].Database != "zeta" || e.anon.inits[0].User != core.SchemaRestoreRole || e.anon.sealed != 1 {
		t.Fatalf("inits %+v sealed %d", e.anon.inits, e.anon.sealed)
	}
	e.setOpStatus(t, ops[1], core.OperationFinished)

	// anonymize_branch: the API's rules replace the labels.
	e.anon.during = func(core.SchemaLoadTarget) {
		cur := e.state(t, b.ID)
		var err error
		if cfg, err = e.cpu.ComputeConfig(ctx, cur.ComputeID); err != nil {
			t.Errorf("internal config: %v", err)
		}
		if _, err := e.cpu.WakeCompute(ctx, ep.ID); !errors.Is(err, control.ErrComputeBusy) {
			t.Errorf("wake while masking: %v", err)
		}
	}
	if err := e.run(t, ops[2]); err != nil {
		t.Fatal(err)
	}
	e.anon.during = nil
	if cfg.RestoreRole == nil || cfg.RestoreRole.Name != core.SchemaRestoreRole || slices.Contains(cfg.DeletedRoles, core.SchemaRestoreRole) ||
		!slices.Equal(cfg.PreloadLibraries, []string{"anon"}) || cfg.Endpoint.ID != core.AnonymizationRuntimeKey(b.ID) ||
		cfg.Branch.ID != b.ID || cfg.SuspendTimeoutSeconds != -1 || cfg.LogsExportHost != "" {
		t.Errorf("internal config %+v", cfg)
	}
	a = e.state(t, b.ID)
	if a.State != core.AnonymizationAnonymized || a.RulesPending || !slices.Equal(a.Rules, rules) || a.AnonymizedAt == nil ||
		!strings.Contains(a.StatusMessage, "masked 4 columns") {
		t.Fatalf("after masking %+v", a)
	}
	if len(e.anon.runs) != 2 || !e.anon.runs[0].replace || e.anon.runs[0].t.Database != "alpha" || len(e.anon.inits) != 4 {
		t.Fatalf("runs %+v", e.anon.runs)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
	if _, err := e.cpu.ComputeConfig(ctx, cfg.Endpoint.ComputeID); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("internal config afterwards: %v", err)
	}
	// Done twice is done once.
	launches := len(e.rt.Launches())
	if err := e.run(t, ops[2]); err != nil || len(e.rt.Launches()) != launches {
		t.Fatalf("rerun: %v", err)
	}
	e.setOpStatus(t, ops[2], core.OperationFinished)

	// The branch starts, with anon preloaded and without the role.
	w, err := e.cpu.WakeCompute(ctx, ep.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cc.DeletedRoles, core.SchemaRestoreRole) || cc.RestoreRole != nil || !slices.Equal(cc.PreloadLibraries, []string{"anon"}) {
		t.Errorf("branch config %+v", cc)
	}
	// Now it may have children at its head and from the end of masking
	// on, but not before.
	if a := e.state(t, b.ID); a.MaskedLsn != e.anon.flushLsn {
		t.Errorf("masked LSN %s, want %s", a.MaskedLsn, e.anon.flushLsn)
	}
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, ParentID: b.ID, ParentLsn: 0x1800000}); !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("child before the masked LSN: %v", err)
	}
	if _, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, ParentID: b.ID, ParentLsn: 0x2000000}); err != nil {
		t.Errorf("child at the masked LSN: %v", err)
	}
	e.store.FinishOperations()
	child, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, ParentID: b.ID})
	if err != nil {
		t.Fatalf("child at the head: %v", err)
	}
	// Time Travel too.
	if _, err := e.cpu.WakeTimeTravel(ctx, ep.ID, control.TimeTravelTarget{Lsn: 0x1800000}); !errors.Is(err, control.ErrWrongLsnOrTimestamp) {
		t.Errorf("time travel before the masked LSN: %v", err)
	}
	tw, err := e.cpu.WakeTimeTravel(ctx, ep.ID, control.TimeTravelTarget{Lsn: 0x2800000})
	if err != nil {
		t.Fatalf("time travel after the masked LSN: %v", err)
	}
	if tc, err := e.cpu.ComputeConfig(ctx, tw.Compute.ComputeID); err != nil || !slices.Contains(tc.DeletedRoles, core.SchemaRestoreRole) {
		t.Errorf("time travel config %+v %v", tc, err)
	}
	// Nor be a restore source before it.
	e.store.FinishOperations()
	_, err = e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{ProjectID: res.Project.ID, BranchID: child.Branch.ID, SourceBranchID: b.ID, SourceLsn: 0x1800000})
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("restore from before the masked LSN: %v", err)
	}
	_, err = e.svc.RestoreBranch(ctx, noIdem, control.RestoreBranchInput{ProjectID: res.Project.ID, BranchID: b.ID, SourceBranchID: res.Branch.ID, PreserveUnderName: "old"})
	if !errors.Is(err, core.ErrInvalidArgument) {
		t.Errorf("restore the anonymized branch: %v", err)
	}

	// New rules, then masking again: the running compute is stopped first,
	// and the branch is busy until masking ends.
	rules2 := []core.MaskingRule{maskRule("zeta", "t", "c", "anon.dummy_first_name()")}
	if _, err := e.svc.UpdateMaskingRules(ctx, noIdem, res.Project.ID, b.ID, rules2); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Anonymization.State != core.AnonymizationAnonymizing || len(st.Operations) != 1 || st.Operations[0].Action != core.ActionAnonymizeBranch {
		t.Fatalf("start %+v", st)
	}
	if _, err := e.svc.UpdateMaskingRules(ctx, noIdem, res.Project.ID, b.ID, rules); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("rules while masking: %v", err)
	}
	if _, err := e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, b.ID); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("start twice: %v", err)
	}
	if err := e.run(t, st.Operations[0]); err != nil {
		t.Fatal(err)
	}
	if got := e.endpoint(t, ep.ID); got.State != core.ComputeIdle {
		t.Errorf("endpoint %s while masked", got.State)
	}
	a = e.state(t, b.ID)
	if a.State != core.AnonymizationAnonymized || !slices.Equal(a.Rules, rules2) || !slices.Equal(e.anon.lastRules, rules2) {
		t.Fatalf("second run %+v", a)
	}
	// A run without new rules keeps the labels in the databases (also
	// those set in SQL) and reads them back.
	e.setOpStatus(t, st.Operations[0], core.OperationFinished)
	sql := maskRule("alpha", "users", "name", "anon.dummy_last_name()")
	e.anon.dbRules["alpha"] = append(e.anon.dbRules["alpha"], sql)
	st, err = e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.run(t, st.Operations[0]); err != nil {
		t.Fatal(err)
	}
	if a := e.state(t, b.ID); !slices.Contains(a.Rules, sql) || e.anon.runs[len(e.anon.runs)-1].replace {
		t.Errorf("third run %+v", a)
	}
}

func TestAnonymizationFailures(t *testing.T) {
	e := newAnonEnv(t)
	ctx := context.Background()

	// A failed masking run is error; the branch stays closed, and may
	// start again.
	res, br := e.newAnonBranch(t, true)
	b, ep, ops := br.Branch, br.Endpoints[0], br.Operations
	e.setOpStatus(t, ops[0], core.OperationFinished)
	if err := e.run(t, ops[1]); err != nil {
		t.Fatal(err)
	}
	e.setOpStatus(t, ops[1], core.OperationFinished)
	e.anon.maskErr = errors.New(`column "user_id" of public.orders is part of foreign key`)
	err := e.run(t, ops[2])
	if !core.IsOperationFailure(err) {
		t.Fatalf("masking failure: %v", err)
	}
	a := e.state(t, b.ID)
	if a.State != core.AnonymizationError || a.FailedAt == nil || !strings.Contains(a.StatusMessage, "user_id") || a.ComputeID != "" {
		t.Fatalf("after failure %+v", a)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
	e.setOpStatus(t, ops[2], core.OperationFailed)
	if _, err := e.cpu.WakeCompute(ctx, ep.ID); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Fatalf("wake after failure: %v", err)
	}
	// The job runner skips the endpoint's start_compute.
	e.setOpStatus(t, ops[3], core.OperationSkipped)
	e.anon.maskErr = nil
	// A rule for a database the branch does not have fails the run.
	if _, err := e.svc.UpdateMaskingRules(ctx, noIdem, res.Project.ID, b.ID, []core.MaskingRule{maskRule("nope", "t", "c", "anon.x()")}); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, b.ID)
	if err != nil {
		t.Fatalf("start after error: %v", err)
	}
	if err := e.run(t, st.Operations[0]); !core.IsOperationFailure(err) || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("unknown database: %v", err)
	}

	// A cancelled run settles to error at the next read.
	e.setOpStatus(t, st.Operations[0], core.OperationFailed)
	st, err = e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.setOpStatus(t, st.Operations[0], core.OperationCancelling)
	e.setOpStatus(t, st.Operations[0], core.OperationCancelled)
	got, err := e.svc.GetAnonymization(ctx, res.Project.ID, b.ID)
	if err != nil || got.State != core.AnonymizationError || !strings.Contains(got.StatusMessage, "cancelled") {
		t.Fatalf("settled %+v %v", got, err)
	}
	if _, err := e.cpu.WakeCompute(ctx, ep.ID); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Fatalf("wake after cancel: %v", err)
	}

	// A failed initialization is final.
	e.anon.initErr = errors.New("extension anon is not available")
	_, br2 := e.newAnonBranchOf(t, res.Project.ID)
	e.setOpStatus(t, br2.Operations[0], core.OperationFinished)
	if err := e.run(t, br2.Operations[1]); !core.IsOperationFailure(err) {
		t.Fatalf("init failure: %v", err)
	}
	if a := e.state(t, br2.Branch.ID); a.State != core.AnonymizationInitializationError {
		t.Fatalf("after init failure %+v", a)
	}
	e.setOpStatus(t, br2.Operations[1], core.OperationFailed)
	if _, err := e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, br2.Branch.ID); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("start after init failure: %v", err)
	}
	if _, err := e.svc.GetAnonymization(ctx, res.Project.ID, res.Branch.ID); !errors.Is(err, core.ErrFailedPrecondition) {
		t.Errorf("state of a standard branch: %v", err)
	}
}

// newAnonBranchOf adds an anonymized branch of the default branch without
// starting masking.
func (e *anonEnv) newAnonBranchOf(t *testing.T, projectID string) (control.BranchResult, control.BranchResult) {
	t.Helper()
	e.store.FinishOperations()
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{
		ProjectID: projectID, Endpoint: &control.ComputeSettings{}, Anonymized: &control.AnonymizedBranchInput{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return control.BranchResult{}, br
}

func TestAnonymizedBranchWithoutStart(t *testing.T) {
	e := newAnonEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	_, br := e.newAnonBranchOf(t, res.Project.ID)
	if got := actions(br.Operations); !slices.Equal(got, []core.OperationAction{core.ActionCreateTimeline, core.ActionInitAnonymization}) {
		t.Fatalf("operations %v", got)
	}
	e.setOpStatus(t, br.Operations[0], core.OperationFinished)
	if err := e.run(t, br.Operations[1]); err != nil {
		t.Fatal(err)
	}
	if a := e.state(t, br.Branch.ID); a.State != core.AnonymizationInitialized || a.RulesPending {
		t.Fatalf("state %+v", a)
	}
	e.setOpStatus(t, br.Operations[1], core.OperationFinished)
	if _, err := e.cpu.WakeCompute(ctx, br.Endpoints[0].ID); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Fatalf("wake before masking: %v", err)
	}
	// The orphan sweep leaves a running step's compute alone.
	st, err := e.svc.StartAnonymization(ctx, noIdem, res.Project.ID, br.Branch.ID)
	if err != nil {
		t.Fatal(err)
	}
	a := e.state(t, br.Branch.ID)
	a.ComputeID = "compute-anon"
	if err := e.store.InTx(ctx, func(tx core.Tx) error { return tx.UpdateAnonymization(ctx, &a) }); err != nil {
		t.Fatal(err)
	}
	key := core.AnonymizationRuntimeKey(br.Branch.ID)
	e.rt.Put(core.ComputeInstance{EndpointID: key, ComputeID: "compute-anon", Phase: core.ComputePhaseRunning})
	e.setOpStatus(t, st.Operations[0], core.OperationRunning)
	if _, err := e.sw.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 1 {
		t.Fatalf("reaped a running step: %+v", insts)
	}
	e.setOpStatus(t, st.Operations[0], core.OperationFailed)
	if _, err := e.sw.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Fatalf("left a finished step's compute: %+v", insts)
	}
}

func TestAnonymizationNotConfigured(t *testing.T) {
	e := newComputeEnv(t, nil)
	res := e.newProject(t)
	e.store.FinishOperations()
	br, err := e.svc.CreateBranch(context.Background(), noIdem, control.CreateBranchInput{ProjectID: res.Project.ID, Anonymized: &control.AnonymizedBranchInput{}})
	if err != nil {
		t.Fatal(err)
	}
	h := e.cpu.OperationHandlers()[core.ActionInitAnonymization]
	if err := h.HandleOperation(context.Background(), br.Operations[1]); !core.IsOperationFailure(err) {
		t.Fatalf("unconfigured: %v", err)
	}
}

func TestAnonymizationTransientFailure(t *testing.T) {
	e := newAnonEnv(t)
	ctx := context.Background()
	res := e.newProject(t)
	e.store.SetBranchRoles(res.Branch.ID, []core.Role{{Name: "owner", SCRAMVerifier: controltest.FakeVerifier}},
		[]core.Database{{Name: "alpha", Owner: "owner"}})
	_, br := e.newAnonBranchOf(t, res.Project.ID)
	e.setOpStatus(t, br.Operations[0], core.OperationFinished)

	// A lost connection leaves the state as it was for the retry, and no
	// compute behind.
	e.anon.initErr = fmt.Errorf("anonymize: initialize database alpha: %w: unexpected EOF", core.ErrTransient)
	err := e.run(t, br.Operations[1])
	if err == nil || core.IsOperationFailure(err) || !errors.Is(err, core.ErrTransient) {
		t.Fatalf("transient init failure: %v", err)
	}
	if a := e.state(t, br.Branch.ID); a.State != core.AnonymizationCreated || a.FailedAt != nil {
		t.Fatalf("after a transient failure %+v", a)
	}
	if insts, _ := e.rt.ListComputes(ctx); len(insts) != 0 {
		t.Errorf("computes left: %+v", insts)
	}
	// The retry succeeds.
	e.anon.initErr = nil
	if err := e.run(t, br.Operations[1]); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if a := e.state(t, br.Branch.ID); a.State != core.AnonymizationInitialized {
		t.Fatalf("after the retry %+v", a)
	}
}
