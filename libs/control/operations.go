package control

import (
	"context"
	"errors"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
)

// OperationHandlers returns the handlers Computes implements, for the job
// runner (libs/jobs). Actions without a handler fail when they run.
func (c *Computes) OperationHandlers() map[core.OperationAction]core.OperationHandler {
	return map[core.OperationAction]core.OperationHandler{
		core.ActionStartCompute:   core.OperationHandlerFunc(c.handleStartCompute),
		core.ActionSuspendCompute: core.OperationHandlerFunc(c.handleSuspendCompute),
		core.ActionSuspendProject: core.OperationHandlerFunc(c.handleSuspendProject),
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
	return c.suspend(ctx, ep)
}

// suspend moves ep through suspending to idle; init and idle endpoints are
// skipped. Losing a compare-and-set to a concurrent writer returns a
// retryable error.
func (c *Computes) suspend(ctx context.Context, ep core.Endpoint) error {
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

// handleSuspendProject suspends every compute of a suspended or deleted
// project (architecture §5.2 item 3): wake-ups and access-control lookups
// already refuse it, so a suspended compute stays suspended. Computes the
// runtime still runs for endpoints deleted since are stopped too. A project
// that is neither suspended nor deleted any more is skipped.
func (c *Computes) handleSuspendProject(ctx context.Context, op core.Operation) error {
	var (
		p   core.Project
		eps []core.Endpoint
	)
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if p, err = tx.GetProject(ctx, op.ProjectID); err != nil {
			return err
		}
		eps, err = tx.ListEndpoints(ctx, p.ID, "")
		return err
	})
	if errors.Is(err, core.ErrNotFound) {
		return core.FailOperation(fmt.Errorf("control: suspend_project %s: %w", op.ID, err))
	}
	if err != nil {
		return err
	}
	if !p.IsDeleted() && !p.Limits.Suspended {
		return fmt.Errorf("%w: project %s is active", core.ErrOperationSkipped, p.ID)
	}
	var errs []error
	live := map[string]bool{}
	for _, ep := range eps {
		live[ep.ID] = true
		if err := c.suspend(ctx, ep); err != nil && !errors.Is(err, core.ErrOperationSkipped) {
			errs = append(errs, err)
		}
	}
	insts, err := c.runtime.ListComputes(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, inst := range insts {
		if inst.ProjectID == p.ID && !live[inst.EndpointID] {
			if err := c.runtime.StopCompute(ctx, inst.EndpointID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
