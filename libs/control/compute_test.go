package control_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/control/controltest"
	"github.com/caredai/pigeon/libs/core"
)

type computeEnv struct {
	*env
	rt  *controltest.Runtime
	cpu *control.Computes
}

func newComputeEnv(t *testing.T, mod func(*control.ComputesConfig)) *computeEnv {
	t.Helper()
	e := newEnv(t)
	rt := controltest.NewRuntime()
	cfg := control.ComputesConfig{
		SpecURL:      "http://pigeon:8080",
		SpecToken:    func(computeID string) (string, error) { return "token-for-" + computeID, nil },
		PollInterval: time.Millisecond,
		WakeTimeout:  5 * time.Second,
	}
	if mod != nil {
		mod(&cfg)
	}
	return &computeEnv{env: e, rt: rt, cpu: control.NewComputes(e.store, rt, cfg)}
}

// setState forces an endpoint into state, as an Operation would.
func (e *computeEnv) setState(t *testing.T, id string, state core.ComputeState, computeID string) {
	t.Helper()
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(context.Background(), id)
		if err != nil {
			return err
		}
		from := ep.Generation
		ep.State, ep.ComputeID, ep.Generation = state, computeID, from+1
		if ok, err := tx.TransitionEndpoint(context.Background(), &ep, from); err != nil || !ok {
			t.Fatalf("set state: %v %v", ok, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (e *computeEnv) endpoint(t *testing.T, id string) core.Endpoint {
	t.Helper()
	ep, ok := e.store.Endpoint(id)
	if !ok {
		t.Fatalf("no endpoint %s", id)
	}
	return ep
}

func TestAccessControl(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	e.store.SetBranchAccess(res.Branch.ID, []string{"owner"}, []string{"app"})
	e.store.SetIPAllowRules(res.Project.ID, []core.IPAllowRule{
		{Pattern: "10.0.0.0/8"}, {Pattern: "192.168.1.1", ProtectedBranchesOnly: true},
	})

	ac, err := e.cpu.AccessControl(ctx, res.Endpoint.ID, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if ac.ProjectID != res.Project.ID || ac.RoleSecret != controltest.FakeVerifier || len(ac.AllowedIPs) != 1 || ac.AllowedIPs[0] != "10.0.0.0/8" {
		t.Errorf("access control: %+v", ac)
	}
	// An unknown role has no secret, which is not an error.
	if ac, err := e.cpu.AccessControl(ctx, res.Endpoint.ID, "nobody"); err != nil || ac.RoleSecret != "" {
		t.Errorf("unknown role: %+v %v", ac, err)
	}
	if _, err := e.cpu.AccessControl(ctx, "ep-missing", "owner"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("unknown endpoint: %v", err)
	}

	// Protected branches get every rule.
	err = e.store.InTx(ctx, func(tx core.Tx) error {
		b := res.Branch
		b.Protected = true
		return tx.UpdateBranch(ctx, &b)
	})
	if err != nil {
		t.Fatal(err)
	}
	if ac, err := e.cpu.AccessControl(ctx, res.Endpoint.ID, "owner"); err != nil || len(ac.AllowedIPs) != 2 {
		t.Errorf("protected branch: %+v %v", ac, err)
	}

	suspendProject(t, e.env, res.Project.ID)
	if _, err := e.cpu.AccessControl(ctx, res.Endpoint.ID, "owner"); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Errorf("suspended project: %v", err)
	}
	if _, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); !errors.Is(err, control.ErrEndpointDisabled) {
		t.Errorf("wake suspended project: %v", err)
	}
}

func suspendProject(t *testing.T, e *env, projectID string) {
	t.Helper()
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		p, err := tx.GetProject(context.Background(), projectID)
		if err != nil {
			return err
		}
		p.Limits.Suspended = true
		return tx.UpdateProject(context.Background(), &p)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWakeComputeColdThenWarm(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	e.rt.PendingPolls = 3

	w, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !w.Cold || w.Compute.PostgresAddr != "10.0.0.1:5432" || w.Endpoint.State != core.ComputeActive {
		t.Errorf("cold wake: %+v", w)
	}
	ep := e.endpoint(t, res.Endpoint.ID)
	if ep.State != core.ComputeActive || ep.ComputeID == "" || ep.ComputeID != w.Compute.ComputeID || ep.Generation != 2 {
		t.Errorf("endpoint after wake: %+v", ep)
	}
	ls := e.rt.Launches()
	if len(ls) != 1 || ls[0].ComputeID != ep.ComputeID || ls[0].SpecURL != "http://pigeon:8080" ||
		ls[0].SpecToken != "token-for-"+ep.ComputeID || ls[0].Bounds != ep.Bounds {
		t.Errorf("launches: %+v", ls)
	}

	w, err = e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil || w.Cold || w.Compute.ComputeID != ep.ComputeID {
		t.Errorf("warm wake: %+v %v", w, err)
	}
	if n := len(e.rt.Launches()); n != 1 {
		t.Errorf("warm wake launched a compute (%d launches)", n)
	}

	// The spec of the running compute.
	cc, err := e.cpu.ComputeConfig(ctx, ep.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	if cc.Endpoint.ID != ep.ID || cc.Branch.ID != res.Branch.ID || cc.Project.ID != res.Project.ID ||
		cc.Settings["max_connections"] == "" || cc.PgBouncer["pool_mode"] != "transaction" || cc.SuspendTimeoutSeconds <= 0 || cc.InheritedData {
		t.Errorf("compute config: %+v", cc)
	}
	if _, err := e.cpu.ComputeConfig(ctx, "compute-stale"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("stale compute: %v", err)
	}
}

func TestWakeComputeSingleflight(t *testing.T) {
	var probes atomic.Int32
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.Probe = func(context.Context, core.ComputeInstance) (bool, error) {
			return probes.Add(1) > 5, nil
		}
	})
	res := e.newProject(t)
	e.rt.PendingPolls = 5

	var wg sync.WaitGroup
	errs := make(chan error, 10)
	ids := make(chan string, 10)
	for range 10 {
		wg.Go(func() {
			w, err := e.cpu.WakeCompute(context.Background(), res.Endpoint.ID)
			errs <- err
			ids <- w.Compute.ComputeID
		})
	}
	wg.Wait()
	close(errs)
	close(ids)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	first := ""
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Errorf("different computes: %s and %s", first, id)
		}
	}
	if n := len(e.rt.Launches()); n != 1 {
		t.Errorf("%d launches, want 1", n)
	}
}

func TestWakeComputeRestartsAGoneCompute(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	w, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	old := w.Compute.ComputeID
	e.rt.Exit(res.Endpoint.ID, core.ComputePhaseFailed, "oom")

	w, err = e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !w.Cold || w.Compute.ComputeID == old || w.Compute.ComputeID == "" {
		t.Errorf("restart: %+v (old %s)", w, old)
	}
	if ep := e.endpoint(t, res.Endpoint.ID); ep.State != core.ComputeActive || ep.ComputeID != w.Compute.ComputeID {
		t.Errorf("endpoint: %+v", ep)
	}
	// The old compute's spec is no longer served.
	if _, err := e.cpu.ComputeConfig(ctx, old); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("old compute config: %v", err)
	}
}

func TestWakeComputeFinishesAStartedCompute(t *testing.T) {
	e := newComputeEnv(t, nil)
	res := e.newProject(t)
	// A start_compute Operation (or a crashed wake-up) moved the endpoint
	// to starting but never reached the runtime.
	e.setState(t, res.Endpoint.ID, core.ComputeStarting, "compute-op")
	w, err := e.cpu.WakeCompute(context.Background(), res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if w.Cold || w.Compute.ComputeID != "compute-op" {
		t.Errorf("wake: %+v", w)
	}
	if ep := e.endpoint(t, res.Endpoint.ID); ep.State != core.ComputeActive || ep.ComputeID != "compute-op" {
		t.Errorf("endpoint: %+v", ep)
	}
}

func TestWakeComputeErrors(t *testing.T) {
	ctx := context.Background()

	t.Run("suspending", func(t *testing.T) {
		e := newComputeEnv(t, nil)
		res := e.newProject(t)
		e.setState(t, res.Endpoint.ID, core.ComputeSuspending, "compute-x")
		if _, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); !errors.Is(err, control.ErrComputeBusy) {
			t.Errorf("got %v", err)
		}
	})

	t.Run("unknown endpoint", func(t *testing.T) {
		e := newComputeEnv(t, nil)
		if _, err := e.cpu.WakeCompute(ctx, "ep-missing"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("got %v", err)
		}
	})

	t.Run("runtime unavailable", func(t *testing.T) {
		e := newComputeEnv(t, nil)
		res := e.newProject(t)
		e.rt.FailStartWith(core.ErrComputeUnavailable)
		if _, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); !errors.Is(err, control.ErrComputeNotReady) {
			t.Errorf("got %v", err)
		}
		if ep := e.endpoint(t, res.Endpoint.ID); ep.State != core.ComputeFailed {
			t.Errorf("state %s, want failed", ep.State)
		}
		// The next wake-up starts over.
		e.rt.FailStartWith(nil)
		if _, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); err != nil {
			t.Error(err)
		}
	})

	t.Run("probe failure", func(t *testing.T) {
		e := newComputeEnv(t, func(c *control.ComputesConfig) {
			c.Probe = func(context.Context, core.ComputeInstance) (bool, error) {
				return false, errors.New("compute_ctl: failed")
			}
		})
		res := e.newProject(t)
		_, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID)
		if !errors.Is(err, control.ErrComputeNotReady) || !strings.Contains(err.Error(), "compute_ctl: failed") {
			t.Errorf("got %v", err)
		}
		if ep := e.endpoint(t, res.Endpoint.ID); ep.State != core.ComputeFailed {
			t.Errorf("state %s, want failed", ep.State)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		e := newComputeEnv(t, func(c *control.ComputesConfig) {
			c.WakeTimeout = 20 * time.Millisecond
			c.Probe = func(context.Context, core.ComputeInstance) (bool, error) { return false, nil }
		})
		res := e.newProject(t)
		if _, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); !errors.Is(err, control.ErrComputeNotReady) {
			t.Errorf("got %v", err)
		}
		// Still starting: the next wake-up picks the same compute up.
		if ep := e.endpoint(t, res.Endpoint.ID); ep.State != core.ComputeStarting {
			t.Errorf("state %s, want starting", ep.State)
		}
	})

	t.Run("caller gives up", func(t *testing.T) {
		release := make(chan struct{})
		e := newComputeEnv(t, func(c *control.ComputesConfig) {
			c.Probe = func(context.Context, core.ComputeInstance) (bool, error) {
				select {
				case <-release:
					return true, nil
				default:
					return false, nil
				}
			}
		})
		res := e.newProject(t)
		cctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
		defer cancel()
		if _, err := e.cpu.WakeCompute(cctx, res.Endpoint.ID); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		// The shared wake-up keeps going for the next caller.
		close(release)
		if w, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); err != nil || w.Compute.PostgresAddr == "" {
			t.Errorf("second caller: %+v %v", w, err)
		}
		if n := len(e.rt.Launches()); n != 1 {
			t.Errorf("%d launches, want 1", n)
		}
	})
}

func TestWakeComputeAdmission(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t, func(in *control.CreateProjectInput) { in.Limits.MaxActiveComputes = 1 })
	var eps []string
	for _, name := range []string{"dev1", "dev2"} {
		br, err := e.svc.CreateBranch(ctx, noIdem, control.CreateBranchInput{
			ProjectID: res.Project.ID, Name: name, Endpoint: &control.ComputeSettings{},
		})
		if err != nil {
			t.Fatal(err)
		}
		e.store.FinishOperations()
		eps = append(eps, br.Endpoints[0].ID)
	}
	if _, err := e.cpu.WakeCompute(ctx, eps[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.cpu.WakeCompute(ctx, eps[1]); !errors.Is(err, core.ErrLimitExceeded) {
		t.Errorf("second non-default compute: %v", err)
	}
	// The default branch is not counted.
	if _, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID); err != nil {
		t.Errorf("default branch: %v", err)
	}
}

func TestComputeConfigReplicaFloor(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid, bid := res.Project.ID, res.Branch.ID
	_, err := e.svc.UpdateEndpoint(ctx, noIdem, control.UpdateEndpointInput{
		ProjectID: pid, EndpointID: res.Endpoint.ID, Bounds: &computeplan.Bounds{Min: 2, Max: 8},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{
		ProjectID: pid, BranchID: bid, Type: core.EndpointReadOnly,
		ComputeSettings: control.ComputeSettings{Bounds: computeplan.Bounds{Min: 0.25, Max: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	w, err := e.cpu.WakeCompute(ctx, r.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID)
	if err != nil {
		t.Fatal(err)
	}
	primary := computeplan.PostgresSettings(computeplan.Bounds{Min: 2, Max: 8}, computeplan.DefaultLimits)
	own := computeplan.PostgresSettings(computeplan.Bounds{Min: 0.25, Max: 1}, computeplan.DefaultLimits)
	if cc.Settings["max_connections"] != primary["max_connections"] || cc.Settings["max_worker_processes"] != primary["max_worker_processes"] ||
		cc.Settings["shared_buffers"] != own["shared_buffers"] {
		t.Fatalf("replica settings %v", cc.Settings)
	}
}

func TestEnableLogicalReplication(t *testing.T) {
	e := newComputeEnv(t, nil)
	ctx := context.Background()
	res := e.newProject(t)
	pid := res.Project.ID
	r, err := e.svc.CreateEndpoint(ctx, noIdem, control.CreateEndpointInput{ProjectID: pid, BranchID: res.Branch.ID, Type: core.EndpointReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	e.store.FinishOperations()
	w, err := e.cpu.WakeCompute(ctx, res.Endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cc, _ := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID); cc.Settings["wal_level"] != "" {
		t.Fatalf("wal_level before: %q", cc.Settings["wal_level"])
	}

	up, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, EnableLogicalReplication: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]core.OperationAction{}
	for _, op := range up.Operations {
		got[op.EndpointID] = op.Action
	}
	if !up.Project.LogicalReplication || len(got) != 2 || got[res.Endpoint.ID] != core.ActionRestartCompute || got[r.Endpoint.ID] != core.ActionRestartCompute {
		t.Fatalf("enable: %+v %v", up.Project, got)
	}
	if cc, _ := e.cpu.ComputeConfig(ctx, w.Compute.ComputeID); cc.Settings["wal_level"] != "logical" {
		t.Fatalf("wal_level after: %q", cc.Settings["wal_level"])
	}
	e.store.FinishOperations()

	// Again, or false: nothing to do, and it stays on.
	for _, enable := range []bool{true, false} {
		up, err := e.svc.UpdateProject(ctx, noIdem, control.UpdateProjectInput{ProjectID: pid, Name: ptr("x"), EnableLogicalReplication: enable})
		if err != nil || len(up.Operations) != 0 || !up.Project.LogicalReplication {
			t.Fatalf("enable=%v: %+v %v", enable, up, err)
		}
	}
}
