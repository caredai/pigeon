package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/core"
)

// OperationHandlers returns the handlers Computes implements, for the job
// runner (libs/jobs). Actions without a handler fail when they run.
func (c *Computes) OperationHandlers() map[core.OperationAction]core.OperationHandler {
	return map[core.OperationAction]core.OperationHandler{
		core.ActionStartCompute:       core.OperationHandlerFunc(c.handleStartCompute),
		core.ActionSuspendCompute:     core.OperationHandlerFunc(c.handleSuspendCompute),
		core.ActionSuspendProject:     core.OperationHandlerFunc(c.handleSuspendProject),
		core.ActionApplyConfig:        core.OperationHandlerFunc(c.handleApplyConfig),
		core.ActionRestartCompute:     core.OperationHandlerFunc(c.handleRestartCompute),
		core.ActionCreateSchemaBranch: core.OperationHandlerFunc(c.handleCreateSchemaBranch),
		core.ActionInitAnonymization:  core.OperationHandlerFunc(c.handleAnonymization),
		core.ActionAnonymizeBranch:    core.OperationHandlerFunc(c.handleAnonymization),
		core.ActionApplyDataAPI:       core.OperationHandlerFunc(c.handleApplyDataAPI),
	}
}

// endpoint reads a live endpoint.
func (c *Computes) endpoint(ctx context.Context, id string) (core.Endpoint, error) {
	var ep core.Endpoint
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ep, err = tx.GetEndpoint(ctx, id)
		return err
	})
	return ep, err
}

// handleApplyConfig pushes the endpoint's current configuration (roles,
// databases with their tombstones, settings) to its running compute
// without a restart: compute_ctl /configure, which accepts a new spec only
// while the compute is running and applies roles and databases only on a
// primary (compute_tools/src/http/routes/configure.rs, compute.rs
// reconfigure). The configuration is read when the job runs, so a later
// change is never undone by an older job. A compute that is starting or
// restarting may have pulled its spec before the change committed, so the
// job retries until it is active. Any other state is skipped: the next
// compute pulls the current spec.
func (c *Computes) handleApplyConfig(ctx context.Context, op core.Operation) error {
	if op.EndpointID == "" {
		return core.FailOperation(fmt.Errorf("control: apply_config %s has no endpoint", op.ID))
	}
	ep, err := c.endpoint(ctx, op.EndpointID)
	if errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("%w: %w", core.ErrOperationSkipped, err)
	}
	if err != nil {
		return err
	}
	switch ep.State {
	case core.ComputeActive:
	case core.ComputeStarting, core.ComputeRestarting:
		return fmt.Errorf("control: endpoint %s is %s; apply_config waits until it is active", ep.ID, ep.State)
	default:
		return fmt.Errorf("%w: endpoint %s is %s", core.ErrOperationSkipped, ep.ID, ep.State)
	}
	if c.cfg.Configure == nil {
		return fmt.Errorf("%w: no compute configurer", core.ErrOperationSkipped)
	}
	inst, err := c.runtime.InspectCompute(ctx, ep.ID)
	switch {
	case errors.Is(err, core.ErrNotFound):
		return fmt.Errorf("%w: endpoint %s has no compute", core.ErrOperationSkipped, ep.ID)
	case err != nil:
		return err
	case inst.ComputeID != ep.ComputeID || inst.Phase != core.ComputePhaseRunning:
		// The reaper replaces it; the replacement pulls the current spec.
		return fmt.Errorf("%w: compute %s of endpoint %s is not running", core.ErrOperationSkipped, ep.ComputeID, ep.ID)
	}
	// The runtime scales the compute within its bounds (NeonVM: the
	// autoscaler-agent), so a bounds change UpdateEndpoint found
	// reloadable reaches it here, before compute_ctl gets the settings
	// derived from the new bounds.
	switch err := c.runtime.ResizeCompute(ctx, ep.ID, ep.ComputeID, ep.Bounds); {
	case errors.Is(err, core.ErrRestartRequired):
		c.cfg.Log.InfoContext(ctx, "compute cannot take its new bounds live; restarting it",
			"endpoint_id", ep.ID, "compute_id", ep.ComputeID, "min_cu", float64(ep.Bounds.Min),
			"max_cu", float64(ep.Bounds.Max), "reason", err.Error())
		return c.handleRestartCompute(ctx, op)
	case errors.Is(err, core.ErrNotFound):
		return fmt.Errorf("%w: compute %s of endpoint %s is gone", core.ErrOperationSkipped, ep.ComputeID, ep.ID)
	case err != nil:
		return fmt.Errorf("control: resize compute %s of endpoint %s: %w", ep.ComputeID, ep.ID, err)
	}
	cc, err := c.ComputeConfig(ctx, ep.ComputeID)
	if errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("%w: %w", core.ErrOperationSkipped, err)
	}
	if err != nil {
		return err
	}
	err = c.cfg.Configure(ctx, inst, cc)
	if errors.Is(err, ErrComputeBroken) {
		// compute_ctl leaves a failed reconfiguration to the control plane
		// (compute_tools/src/http/routes/configure.rs).
		if _, terr := c.transition(ctx, ep, core.ComputeFailed, ep.ComputeID); terr != nil {
			return terr
		}
		return fmt.Errorf("%w: compute %s of endpoint %s failed to apply its configuration and will be replaced: %w",
			core.ErrOperationSkipped, inst.ComputeID, ep.ID, err)
	}
	if err != nil {
		return fmt.Errorf("control: configure compute %s of endpoint %s: %w", inst.ComputeID, ep.ID, err)
	}
	if inst.Bounds == ep.Bounds || c.cfg.ResizeTimeout < 0 {
		return nil
	}
	converged, err := c.waitResized(ctx, ep.ID, ep.ComputeID)
	if err != nil || converged {
		return err
	}
	c.cfg.Log.WarnContext(ctx, "compute did not scale into its new bounds; restarting it",
		"endpoint_id", ep.ID, "compute_id", ep.ComputeID, "min_cu", float64(ep.Bounds.Min),
		"max_cu", float64(ep.Bounds.Max), "timeout", c.cfg.ResizeTimeout)
	return c.handleRestartCompute(ctx, op)
}

// waitResized waits up to ResizeTimeout for the compute to report that it
// runs within its latest bounds. A compute that is gone or replaced counts
// as done: the reaper or its replacement takes over.
func (c *Computes) waitResized(ctx context.Context, endpointID, computeID string) (bool, error) {
	deadline := time.NewTimer(c.cfg.ResizeTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(c.cfg.PollInterval)
	defer tick.Stop()
	for {
		inst, err := c.runtime.InspectCompute(ctx, endpointID)
		switch {
		case errors.Is(err, core.ErrNotFound):
			return true, nil
		case err != nil:
			return false, err
		case inst.ComputeID != computeID || !inst.Resizing:
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, nil
		case <-tick.C:
		}
	}
}

// handleRestartCompute replaces the endpoint's running compute with a new
// one (a new compute ID), for settings that need a Postgres restart: it
// moves the endpoint to restarting, shuts the old compute down cleanly
// (best effort), and starts and waits for the new one, which pulls the
// current spec. A retry resumes a restarting endpoint. A compute that is
// starting may have pulled its spec before the change committed, so the
// job retries until it is active; any other state is skipped.
func (c *Computes) handleRestartCompute(ctx context.Context, op core.Operation) error {
	if op.EndpointID == "" {
		return core.FailOperation(fmt.Errorf("control: restart_compute %s has no endpoint", op.ID))
	}
	ep, err := c.endpoint(ctx, op.EndpointID)
	if errors.Is(err, core.ErrNotFound) {
		return fmt.Errorf("%w: %w", core.ErrOperationSkipped, err)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.WakeTimeout)
	defer cancel()
	switch ep.State {
	case core.ComputeActive:
		old, ierr := c.runtime.InspectCompute(ctx, ep.ID)
		if ierr != nil && !errors.Is(ierr, core.ErrNotFound) {
			return ierr
		}
		running := ierr == nil && old.ComputeID == ep.ComputeID && old.Phase == core.ComputePhaseRunning
		from := ep.Generation
		if _, err := ep.Transition(core.ComputeRestarting, newComputeID(), now()); err != nil {
			return core.FailOperation(err)
		}
		ep.ImageVersion = c.cfg.Image
		ok, err := c.casEndpoint(ctx, &ep, from)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("control: endpoint %s changed while restarting; retrying", ep.ID)
		}
		if c.cfg.Terminate != nil && running {
			if err := c.cfg.Terminate(ctx, old); err != nil {
				c.cfg.Log.WarnContext(ctx, "terminate compute before restart; replacing it anyway",
					"endpoint_id", ep.ID, "compute_id", old.ComputeID, "err", err)
			}
		}
		// The old address is gone: wake-ups from here on wait for the new
		// compute.
		c.computeGone(ctx, ep.ID)
	case core.ComputeRestarting:
	case core.ComputeStarting:
		return fmt.Errorf("control: endpoint %s is starting; restart_compute waits until it is active", ep.ID)
	default:
		return fmt.Errorf("%w: endpoint %s is %s", core.ErrOperationSkipped, ep.ID, ep.State)
	}
	if _, err := c.startAndWait(ctx, ep, false); err != nil {
		return err
	}
	return nil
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
	ep, err := c.endpoint(ctx, op.EndpointID)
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
				c.cfg.Log.WarnContext(ctx, "terminate compute; stopping it anyway", "endpoint_id", ep.ID, "compute_id", inst.ComputeID, "err", err)
			}
		}
	}
	if err := c.runtime.StopCompute(ctx, ep.ID); err != nil {
		return err
	}
	c.computeGone(ctx, ep.ID)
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

// computeGone tells the proxies that the endpoint's compute stopped or is
// being replaced, so the next connection calls wake_compute instead of the
// cached address (the proxy drops its wake_compute answers for an endpoint
// on /endpoint_settings_update, caredai/neon proxy/src/redis/notifications.rs).
func (c *Computes) computeGone(ctx context.Context, endpointID string) {
	if c.cfg.Invalidator != nil {
		c.cfg.Invalidator.Invalidate(ctx, core.EndpointChanged(endpointID))
	}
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
