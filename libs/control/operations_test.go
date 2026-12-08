package control_test

import (
	"context"
	"errors"
	"testing"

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
