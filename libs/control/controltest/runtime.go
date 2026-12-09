package controltest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// Runtime is an in-memory core.ComputeRuntime. A started compute is
// pending until Inspect has been called PendingPolls times, then running
// with addresses on 10.0.0.1, unless Exit changes it.
type Runtime struct {
	mu          sync.Mutex
	computes    map[string]*fakeCompute
	launches    []core.ComputeLaunch
	created     int
	startErr    error
	resizes     []Resize
	resizeErr   error
	resizeStuck bool
	// PendingPolls is how many InspectCompute calls a new compute stays
	// pending for.
	PendingPolls int
}

type fakeCompute struct {
	inst  core.ComputeInstance
	polls int
}

var _ core.ComputeRuntime = (*Runtime)(nil)

// NewRuntime returns an empty Runtime.
func NewRuntime() *Runtime { return &Runtime{computes: map[string]*fakeCompute{}} }

// FailStartWith makes StartCompute fail with err (nil to stop).
func (r *Runtime) FailStartWith(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.startErr = err
}

// Exit marks the endpoint's compute exited with phase (succeeded or
// failed).
func (r *Runtime) Exit(endpointID string, phase core.ComputePhase, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.computes[endpointID]; ok {
		c.inst.Phase, c.inst.Error = phase, msg
	}
}

// Put stores a compute as if it had been started elsewhere.
func (r *Runtime) Put(inst core.ComputeInstance) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.computes[inst.EndpointID] = &fakeCompute{inst: inst, polls: r.PendingPolls}
}

// Launches returns every StartCompute call in order.
func (r *Runtime) Launches() []core.ComputeLaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.launches)
}

// Created returns how many computes StartCompute created, not counting
// calls that returned a compute already pending or running under the same
// ComputeID.
func (r *Runtime) Created() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.created
}

// StartCompute implements core.ComputeRuntime.
func (r *Runtime) StartCompute(_ context.Context, c core.ComputeLaunch) (core.ComputeInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.launches = append(r.launches, c)
	if r.startErr != nil {
		return core.ComputeInstance{}, r.startErr
	}
	if cur, ok := r.computes[c.EndpointID]; ok && cur.inst.ComputeID == c.ComputeID &&
		(cur.inst.Phase == core.ComputePhasePending || cur.inst.Phase == core.ComputePhaseRunning) {
		return cur.inst, nil
	}
	fc := &fakeCompute{inst: core.ComputeInstance{
		EndpointID: c.EndpointID, ProjectID: c.ProjectID, BranchID: c.BranchID, ComputeID: c.ComputeID,
		Phase: core.ComputePhasePending, Image: c.Image, StartedAt: time.Now().UTC(), Bounds: c.Bounds,
	}}
	r.computes[c.EndpointID] = fc
	r.created++
	if r.PendingPolls == 0 {
		fc.run()
	} else {
		fc.polls = r.PendingPolls
	}
	return fc.inst, nil
}

func (c *fakeCompute) run() {
	c.inst.Phase = core.ComputePhaseRunning
	c.inst.PostgresAddr, c.inst.PoolerAddr, c.inst.HTTPAddr = "10.0.0.1:5432", "10.0.0.1:6432", "10.0.0.1:3080"
}

// StopCompute implements core.ComputeRuntime.
func (r *Runtime) StopCompute(_ context.Context, endpointID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.computes, endpointID)
	return nil
}

// InspectCompute implements core.ComputeRuntime.
func (r *Runtime) InspectCompute(_ context.Context, endpointID string) (core.ComputeInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.computes[endpointID]
	if !ok {
		return core.ComputeInstance{}, fmt.Errorf("controltest: compute of %s: %w", endpointID, core.ErrNotFound)
	}
	if c.inst.Phase == core.ComputePhasePending {
		if c.polls--; c.polls <= 0 {
			c.run()
		}
	}
	return c.inst, nil
}

// ListComputes implements core.ComputeRuntime.
func (r *Runtime) ListComputes(context.Context) ([]core.ComputeInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []core.ComputeInstance{}
	for _, id := range slices.Sorted(maps.Keys(r.computes)) {
		out = append(out, r.computes[id].inst)
	}
	return out, nil
}

// Resize is a ResizeCompute call that changed a compute's bounds.
type Resize struct {
	EndpointID string
	ComputeID  string
	Bounds     computeplan.Bounds
}

// Resizes returns every ResizeCompute call that changed bounds, in order.
func (r *Runtime) Resizes() []Resize {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.resizes)
}

// FailResizeWith makes ResizeCompute fail with err (nil to stop) when the
// bounds would change, e.g. with core.ErrRestartRequired.
func (r *Runtime) FailResizeWith(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resizeErr = err
}

// StickResizes makes computes resized from now on report Resizing until
// they are replaced, as when the vm-monitor keeps denying a downscale.
func (r *Runtime) StickResizes(stuck bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resizeStuck = stuck
}

// ResizeCompute implements core.ComputeRuntime: it records the new bounds
// on the compute.
func (r *Runtime) ResizeCompute(_ context.Context, endpointID, computeID string, b computeplan.Bounds) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.computes[endpointID]
	if !ok || c.inst.ComputeID != computeID {
		return fmt.Errorf("controltest: compute %s of %s: %w", computeID, endpointID, core.ErrNotFound)
	}
	if c.inst.Bounds == b {
		return nil
	}
	if r.resizeErr != nil {
		return r.resizeErr
	}
	c.inst.Bounds = b
	c.inst.Resizing = r.resizeStuck
	r.resizes = append(r.resizes, Resize{EndpointID: endpointID, ComputeID: computeID, Bounds: b})
	return nil
}
