package control_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
)

func runOp(t *testing.T, e *computeEnv, action core.OperationAction, endpointID string) error {
	t.Helper()
	h, ok := e.cpu.OperationHandlers()[action]
	if !ok {
		t.Fatalf("no handler for %s", action)
	}
	return h.HandleOperation(context.Background(), core.Operation{ID: "op-1", Action: action, EndpointID: endpointID})
}

func TestStartAndSuspendComputeOperations(t *testing.T) {
	var terminated []string
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.Terminate = func(_ context.Context, inst core.ComputeInstance) error {
			terminated = append(terminated, inst.ComputeID)
			return errors.New("compute_ctl unreachable") // best effort
		}
	})
	res := e.newProject(t)
	id := res.Endpoint.ID

	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	ep := e.endpoint(t, id)
	if ep.State != core.ComputeActive {
		t.Fatalf("after start: %s", ep.State)
	}
	// Starting a running compute is a no-op.
	if err := runOp(t, e, core.ActionStartCompute, id); err != nil || len(e.rt.Launches()) != 1 {
		t.Errorf("second start: %v, %d launches", err, len(e.rt.Launches()))
	}

	if err := runOp(t, e, core.ActionSuspendCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := e.endpoint(t, id); got.State != core.ComputeIdle || got.ComputeID != "" {
		t.Errorf("after suspend: %+v", got)
	}
	if len(terminated) != 1 || terminated[0] != ep.ComputeID {
		t.Errorf("terminated %v", terminated)
	}
	if cs, _ := e.rt.ListComputes(context.Background()); len(cs) != 0 {
		t.Errorf("computes left: %+v", cs)
	}
	// Suspending an idle endpoint is skipped.
	if err := runOp(t, e, core.ActionSuspendCompute, id); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("suspend idle: %v", err)
	}
	// A retry that finds the endpoint suspending finishes the job.
	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	cur := e.endpoint(t, id)
	e.setState(t, id, core.ComputeSuspending, cur.ComputeID)
	if err := runOp(t, e, core.ActionSuspendCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := e.endpoint(t, id); got.State != core.ComputeIdle {
		t.Errorf("resumed suspend: %s", got.State)
	}
}

func TestComputeOperationEdgeCases(t *testing.T) {
	e := newComputeEnv(t, nil)
	res := e.newProject(t)

	for _, a := range []core.OperationAction{core.ActionStartCompute, core.ActionSuspendCompute} {
		if err := runOp(t, e, a, ""); !core.IsOperationFailure(err) {
			t.Errorf("%s without endpoint: %v", a, err)
		}
	}
	// A deleted endpoint: start is skipped, suspend removes the compute.
	if err := runOp(t, e, core.ActionStartCompute, res.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		return tx.SoftDeleteEndpoint(context.Background(), res.Endpoint.ID, res.Endpoint.CreatedAt)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runOp(t, e, core.ActionStartCompute, res.Endpoint.ID); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("start deleted: %v", err)
	}
	if err := runOp(t, e, core.ActionSuspendCompute, res.Endpoint.ID); err != nil {
		t.Errorf("suspend deleted: %v", err)
	}
	if cs, _ := e.rt.ListComputes(context.Background()); len(cs) != 0 {
		t.Errorf("computes left: %+v", cs)
	}
}

func TestApplyConfigOperation(t *testing.T) {
	var configured []control.ComputeConfig
	var fail error
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.Configure = func(_ context.Context, inst core.ComputeInstance, cc control.ComputeConfig) error {
			if inst.ComputeID != cc.Endpoint.ComputeID {
				t.Errorf("configure %s with the config of %s", inst.ComputeID, cc.Endpoint.ComputeID)
			}
			configured = append(configured, cc)
			return fail
		}
	})
	res := e.newProject(t)
	id := res.Endpoint.ID
	e.store.SetBranchAccess(res.Branch.ID, []string{"owner"}, []string{"app"})

	// Not running: the next start pulls the current spec.
	if err := runOp(t, e, core.ActionApplyConfig, id); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("init: %v", err)
	}
	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	if err := runOp(t, e, core.ActionApplyConfig, id); err != nil {
		t.Fatal(err)
	}
	if len(configured) != 1 || len(configured[0].Roles) != 1 || configured[0].Databases[0].Name != "app" {
		t.Errorf("configured: %+v", configured)
	}
	fail = errors.New("compute_ctl: 412")
	if err := runOp(t, e, core.ActionApplyConfig, id); err == nil || errors.Is(err, core.ErrOperationSkipped) || core.IsOperationFailure(err) {
		t.Errorf("configure error must be retried: %v", err)
	}
	// A compute that failed to apply it is marked failed for the reaper.
	fail = fmt.Errorf("compute_ctl reports failed: %w", control.ErrComputeBroken)
	if err := runOp(t, e, core.ActionApplyConfig, id); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("broken compute: %v", err)
	}
	if got := e.endpoint(t, id); got.State != core.ComputeFailed {
		t.Errorf("after a broken configure: %s", got.State)
	}
	e.setState(t, id, core.ComputeActive, e.endpoint(t, id).ComputeID)
	fail = nil

	// Starting or restarting: retry until active.
	ep := e.endpoint(t, id)
	e.setState(t, id, core.ComputeStarting, ep.ComputeID)
	if err := runOp(t, e, core.ActionApplyConfig, id); err == nil || errors.Is(err, core.ErrOperationSkipped) || core.IsOperationFailure(err) {
		t.Errorf("starting: %v", err)
	}
	// A compute that is not the endpoint's current one is left to the
	// reaper.
	e.setState(t, id, core.ComputeActive, "compute-other")
	if err := runOp(t, e, core.ActionApplyConfig, id); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("stale compute: %v", err)
	}
	if len(configured) != 3 {
		t.Errorf("configured %d times", len(configured))
	}
	if err := runOp(t, e, core.ActionApplyConfig, ""); !core.IsOperationFailure(err) {
		t.Errorf("no endpoint: %v", err)
	}

	// Without a configurer the Operation is skipped.
	plain := newComputeEnv(t, nil)
	res = plain.newProject(t)
	if err := runOp(t, plain, core.ActionStartCompute, res.Endpoint.ID); err != nil {
		t.Fatal(err)
	}
	if err := runOp(t, plain, core.ActionApplyConfig, res.Endpoint.ID); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("no configurer: %v", err)
	}
}

// setBounds changes an endpoint's bounds in the store, as UpdateEndpoint
// does before it schedules apply_config.
func (e *computeEnv) setBounds(t *testing.T, id string, b computeplan.Bounds) {
	t.Helper()
	err := e.store.InTx(context.Background(), func(tx core.Tx) error {
		ep, err := tx.GetEndpoint(context.Background(), id)
		if err != nil {
			return err
		}
		ep.Bounds = b
		return tx.UpdateEndpointSettings(context.Background(), &ep)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestApplyConfigResizes(t *testing.T) {
	var configured []computeplan.Bounds
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.Configure = func(_ context.Context, _ core.ComputeInstance, cc control.ComputeConfig) error {
			configured = append(configured, cc.Endpoint.Bounds)
			return nil
		}
	})
	res := e.newProject(t)
	id := res.Endpoint.ID
	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	first := e.endpoint(t, id)

	// Unchanged bounds resize nothing.
	if err := runOp(t, e, core.ActionApplyConfig, id); err != nil {
		t.Fatal(err)
	}
	if r := e.rt.Resizes(); len(r) != 0 {
		t.Fatalf("resized without a change: %+v", r)
	}
	// New bounds reach the running compute before its configuration.
	b := computeplan.Bounds{Min: first.Bounds.Min, Max: first.Bounds.Max * 2}
	e.setBounds(t, id, b)
	if err := runOp(t, e, core.ActionApplyConfig, id); err != nil {
		t.Fatal(err)
	}
	if r := e.rt.Resizes(); len(r) != 1 || r[0].ComputeID != first.ComputeID || r[0].Bounds != b {
		t.Fatalf("resizes %+v", r)
	}
	if got := e.endpoint(t, id); got.ComputeID != first.ComputeID || len(configured) != 2 || configured[1] != b {
		t.Fatalf("after a live resize: %+v, configured %v", got, configured)
	}

	// Bounds the compute cannot take live restart it instead.
	e.rt.FailResizeWith(fmt.Errorf("fixed-size VM: %w", core.ErrRestartRequired))
	b2 := computeplan.Bounds{Min: b.Max, Max: b.Max}
	e.setBounds(t, id, b2)
	if err := runOp(t, e, core.ActionApplyConfig, id); err != nil {
		t.Fatal(err)
	}
	got := e.endpoint(t, id)
	if got.State != core.ComputeActive || got.ComputeID == first.ComputeID {
		t.Fatalf("after a restart-required resize: %+v", got)
	}
	launches := e.rt.Launches()
	if l := launches[len(launches)-1]; l.ComputeID != got.ComputeID || l.Bounds != b2 {
		t.Fatalf("restarted with %+v", l)
	}
	if len(configured) != 2 {
		t.Fatalf("the restarted compute was configured through /configure: %v", configured)
	}
}

func TestRestartComputeOperation(t *testing.T) {
	var terminated []string
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.Terminate = func(_ context.Context, inst core.ComputeInstance) error {
			terminated = append(terminated, inst.ComputeID)
			return nil
		}
	})
	res := e.newProject(t)
	id := res.Endpoint.ID

	if err := runOp(t, e, core.ActionRestartCompute, id); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("restart init: %v", err)
	}
	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	old := e.endpoint(t, id)
	if err := runOp(t, e, core.ActionRestartCompute, id); err != nil {
		t.Fatal(err)
	}
	cur := e.endpoint(t, id)
	if cur.State != core.ComputeActive || cur.ComputeID == old.ComputeID || cur.ComputeID == "" {
		t.Errorf("after restart: %+v", cur)
	}
	if len(terminated) != 1 || terminated[0] != old.ComputeID {
		t.Errorf("terminated %v", terminated)
	}
	inst, err := e.rt.InspectCompute(context.Background(), id)
	if err != nil || inst.ComputeID != cur.ComputeID || len(e.rt.Launches()) != 2 {
		t.Errorf("runtime: %+v %v, %d launches", inst, err, len(e.rt.Launches()))
	}

	// A retry resumes a restarting endpoint.
	e.setState(t, id, core.ComputeRestarting, "compute-next")
	if err := runOp(t, e, core.ActionRestartCompute, id); err != nil {
		t.Fatal(err)
	}
	if got := e.endpoint(t, id); got.State != core.ComputeActive || got.ComputeID != "compute-next" {
		t.Errorf("resumed restart: %+v", got)
	}
	if len(terminated) != 1 {
		t.Errorf("a resumed restart terminated again: %v", terminated)
	}

	e.setState(t, id, core.ComputeStarting, "compute-next")
	if err := runOp(t, e, core.ActionRestartCompute, id); err == nil || errors.Is(err, core.ErrOperationSkipped) || core.IsOperationFailure(err) {
		t.Errorf("starting: %v", err)
	}
	e.setState(t, id, core.ComputeIdle, "")
	if err := runOp(t, e, core.ActionRestartCompute, id); !errors.Is(err, core.ErrOperationSkipped) {
		t.Errorf("idle: %v", err)
	}
}

func TestApplyConfigRestartsStuckResize(t *testing.T) {
	e := newComputeEnv(t, func(c *control.ComputesConfig) {
		c.Configure = func(context.Context, core.ComputeInstance, control.ComputeConfig) error { return nil }
		c.ResizeTimeout = 50 * time.Millisecond
		c.PollInterval = 5 * time.Millisecond
	})
	res := e.newProject(t)
	id := res.Endpoint.ID
	if err := runOp(t, e, core.ActionStartCompute, id); err != nil {
		t.Fatal(err)
	}
	first := e.endpoint(t, id)

	// The vm-monitor keeps denying the downscale: the compute never
	// reports that it runs within the new bounds, so it is restarted.
	e.rt.StickResizes(true)
	b := computeplan.Bounds{Min: first.Bounds.Min, Max: first.Bounds.Min}
	if b == first.Bounds {
		b.Max = first.Bounds.Max * 2
	}
	e.setBounds(t, id, b)
	if err := runOp(t, e, core.ActionApplyConfig, id); err != nil {
		t.Fatal(err)
	}
	got := e.endpoint(t, id)
	if got.State != core.ComputeActive || got.ComputeID == first.ComputeID {
		t.Fatalf("after a stuck resize: %+v", got)
	}
	launches := e.rt.Launches()
	if l := launches[len(launches)-1]; l.ComputeID != got.ComputeID || l.Bounds != b {
		t.Fatalf("restarted with %+v", l)
	}
}
