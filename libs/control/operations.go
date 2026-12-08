package control

import (
	"context"
	"errors"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
)

// OperationHandlers returns the handlers Computes implements, for the job
// runner (libs/jobs). Actions without a handler fail when they run; the
// rest arrive with the storage and compute_ctl integrations.
func (c *Computes) OperationHandlers() map[core.OperationAction]core.OperationHandler {
	return map[core.OperationAction]core.OperationHandler{
		core.ActionStartCompute:   core.OperationHandlerFunc(c.handleStartCompute),
		core.ActionSuspendCompute: core.OperationHandlerFunc(c.handleSuspendCompute),
	}
}

// handleStartCompute starts the endpoint's compute and waits until it is
// ready, exactly as a proxy wake-up does (and shares one with a concurrent
// wake-up).
func (c *Computes) handleStartCompute(ctx context.Context, op core.Operation) error {
	if op.EndpointID == "" {
		return core.FailOperation(fmt.Errorf("control: start_compute %s has no endpoint", op.ID))
	}
	_, err := c.WakeCompute(ctx, op.EndpointID)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, core.ErrNotFound), errors.Is(err, ErrEndpointDisabled):
		// Deleted since, or its project is suspended: nothing to start.
		return fmt.Errorf("%w: %w", core.ErrOperationSkipped, err)
	case errors.Is(err, core.ErrLimitExceeded):
		return core.FailOperation(err)
	}
	return err
}

// handleSuspendCompute moves the endpoint through suspending to idle:
// compute_ctl /terminate (best effort), then the runtime deletes the
// compute. A retry resumes from suspending. A deleted endpoint only has its
// compute removed.
func (c *Computes) handleSuspendCompute(ctx context.Context, op core.Operation) error {
	if op.EndpointID == "" {
		return core.FailOperation(fmt.Errorf("control: suspend_compute %s has no endpoint", op.ID))
	}
	var ep core.Endpoint
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ep, err = tx.GetEndpoint(ctx, op.EndpointID)
		return err
	})
	if errors.Is(err, core.ErrNotFound) {
		return c.runtime.StopCompute(ctx, op.EndpointID)
	}
	if err != nil {
		return err
	}

	switch ep.State {
	case core.ComputeInit, core.ComputeIdle:
		return fmt.Errorf("%w: endpoint %s is %s", core.ErrOperationSkipped, ep.ID, ep.State)
	case core.ComputeSuspending:
	default:
		from := ep.Generation
		if _, err := ep.Transition(core.ComputeSuspending, ep.ComputeID, now()); err != nil {
			return core.FailOperation(err)
		}
		ok, err := c.casEndpoint(ctx, &ep, from)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("control: endpoint %s changed while suspending; retrying", ep.ID)
		}
	}

	if c.cfg.Terminate != nil {
		inst, err := c.runtime.InspectCompute(ctx, ep.ID)
		if err == nil && inst.Phase == core.ComputePhaseRunning {
			if err := c.cfg.Terminate(ctx, inst); err != nil {
				c.cfg.Log.Warn("terminate compute; stopping it anyway", "endpoint_id", ep.ID, "compute_id", inst.ComputeID, "err", err)
			}
		}
	}
	if err := c.runtime.StopCompute(ctx, ep.ID); err != nil {
		return err
	}
	from := ep.Generation
	if _, err := ep.Transition(core.ComputeIdle, "", now()); err != nil {
		return core.FailOperation(err)
	}
	ok, err := c.casEndpoint(ctx, &ep, from)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("control: endpoint %s changed while suspending; retrying", ep.ID)
	}
	return nil
}

func (c *Computes) casEndpoint(ctx context.Context, ep *core.Endpoint, from uint64) (bool, error) {
	var ok bool
	err := c.store.InTx(ctx, func(tx core.Tx) error {
		var err error
		ok, err = tx.TransitionEndpoint(ctx, ep, from)
		return err
	})
	return ok, err
}
