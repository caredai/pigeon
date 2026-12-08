package controltest

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/caredai/pigeon/libs/core"
)

// DataAPIRuntime is an in-memory core.DataAPIRuntime. Instances run at
// once, with Addr and AdminAddr set to the fields of the same name.
type DataAPIRuntime struct {
	mu        sync.Mutex
	instances map[string]core.DataAPIInstance
	launches  []core.DataAPILaunch
	reloads   map[string]int
	// Addr and AdminAddr are given to every instance.
	Addr      string
	AdminAddr string
}

var _ core.DataAPIRuntime = (*DataAPIRuntime)(nil)

// NewDataAPIRuntime returns an empty DataAPIRuntime.
func NewDataAPIRuntime(addr, adminAddr string) *DataAPIRuntime {
	return &DataAPIRuntime{
		instances: map[string]core.DataAPIInstance{}, reloads: map[string]int{},
		Addr: addr, AdminAddr: adminAddr,
	}
}

// ApplyDataAPI implements core.DataAPIRuntime.
func (r *DataAPIRuntime) ApplyDataAPI(_ context.Context, l core.DataAPILaunch) (core.DataAPIInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.launches = append(r.launches, l)
	inst := core.DataAPIInstance{
		ProjectID: l.ProjectID, BranchID: l.BranchID, ConfigHash: l.Hash(), Phase: core.ComputePhaseRunning,
		Addr: r.Addr, AdminAddr: r.AdminAddr,
	}
	r.instances[l.BranchID] = inst
	return inst, nil
}

// InspectDataAPI implements core.DataAPIRuntime.
func (r *DataAPIRuntime) InspectDataAPI(_ context.Context, branchID string) (core.DataAPIInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	inst, ok := r.instances[branchID]
	if !ok {
		return core.DataAPIInstance{}, notFound("data api instance of branch", branchID)
	}
	return inst, nil
}

// ReloadDataAPISchema implements core.DataAPIRuntime.
func (r *DataAPIRuntime) ReloadDataAPISchema(_ context.Context, branchID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.instances[branchID]; !ok {
		return notFound("data api instance of branch", branchID)
	}
	r.reloads[branchID]++
	return nil
}

// StopDataAPI implements core.DataAPIRuntime.
func (r *DataAPIRuntime) StopDataAPI(_ context.Context, branchID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.instances, branchID)
	return nil
}

// ListDataAPIs implements core.DataAPIRuntime.
func (r *DataAPIRuntime) ListDataAPIs(context.Context) ([]core.DataAPIInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]core.DataAPIInstance, 0, len(r.instances))
	for _, inst := range r.instances {
		out = append(out, inst)
	}
	slices.SortFunc(out, func(a, b core.DataAPIInstance) int { return strings.Compare(a.BranchID, b.BranchID) })
	return out, nil
}

// Put stores an instance as if another process had started it.
func (r *DataAPIRuntime) Put(inst core.DataAPIInstance) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.instances[inst.BranchID] = inst
}

// Launches returns every ApplyDataAPI call in order.
func (r *DataAPIRuntime) Launches() []core.DataAPILaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.launches)
}

// Reloads returns how often the branch's schema cache was reloaded.
func (r *DataAPIRuntime) Reloads(branchID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloads[branchID]
}

// DataAPIAdmin is a core.DataAPIAdmin that records its calls and returns
// Findings from the lints.
type DataAPIAdmin struct {
	mu     sync.Mutex
	setups []DataAPIAdminCall
	// Findings is what LintDataAPI returns.
	Findings []core.AdvisorFinding
	// Err fails every call when set.
	Err error
}

// DataAPIAdminCall is one recorded call.
type DataAPIAdminCall struct {
	Target core.DataAPIDatabase
	Setup  core.DataAPISetup
}

var _ core.DataAPIAdmin = (*DataAPIAdmin)(nil)

// SetupDataAPI implements core.DataAPIAdmin.
func (a *DataAPIAdmin) SetupDataAPI(_ context.Context, t core.DataAPIDatabase, s core.DataAPISetup) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Err != nil {
		return a.Err
	}
	a.setups = append(a.setups, DataAPIAdminCall{t, s})
	return nil
}

// LintDataAPI implements core.DataAPIAdmin.
func (a *DataAPIAdmin) LintDataAPI(context.Context, core.DataAPIDatabase, core.DataAPISetup) ([]core.AdvisorFinding, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.Findings), a.Err
}

// Setups returns every SetupDataAPI call in order.
func (a *DataAPIAdmin) Setups() []DataAPIAdminCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.setups)
}
