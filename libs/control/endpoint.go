package control

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// ComputeSettings size a new compute. Unset fields take the project's
// ProjectDefaults.
type ComputeSettings struct {
	// Bounds, if zero, are the project default.
	Bounds computeplan.Bounds
	// SuspendTimeoutSeconds, if nil, is the project default. 0 means the
	// platform default (300 s) and -1 never suspends.
	SuspendTimeoutSeconds *int64
	// PgSettings are the tenant-tunable Postgres parameters of the
	// compute, from the vetted logging allowlist
	// (computeplan.UserSettings).
	PgSettings map[string]string
}

// newEndpoint returns a new endpoint in the init state.
func newEndpoint(p *core.Project, b *core.Branch, typ core.EndpointType, bounds computeplan.Bounds, suspend int64, at time.Time) core.Endpoint {
	return core.Endpoint{
		ID:                    newEndpointID(),
		ProjectID:             p.ID,
		BranchID:              b.ID,
		Type:                  typ,
		Bounds:                bounds,
		SuspendTimeoutSeconds: suspend,
		State:                 core.ComputeInit,
		CreatedAt:             at,
		UpdatedAt:             at,
	}
}

// planEndpoint resolves cs against the project defaults, checks it against
// the compute rules and the project limits, and returns the new endpoint.
func (s *Service) planEndpoint(p *core.Project, b *core.Branch, typ core.EndpointType, cs ComputeSettings, at time.Time) (core.Endpoint, error) {
	bounds, suspend := p.Defaults.Bounds, p.Defaults.SuspendTimeoutSeconds
	if cs.Bounds != (computeplan.Bounds{}) {
		bounds = cs.Bounds
	}
	if cs.SuspendTimeoutSeconds != nil {
		suspend = *cs.SuspendTimeoutSeconds
	}
	if _, err := p.Limits.CheckCompute(bounds, suspend, s.cfg.ComputeLimits); err != nil {
		return core.Endpoint{}, err
	}
	pg, err := userSettings(cs.PgSettings)
	if err != nil {
		return core.Endpoint{}, err
	}
	e := newEndpoint(p, b, typ, bounds, suspend, at)
	e.PgSettings = pg
	return e, nil
}

// CreateEndpointInput describes a new endpoint.
type CreateEndpointInput struct {
	ProjectID string
	BranchID  string
	// Type defaults to read_write.
	Type core.EndpointType
	ComputeSettings
}

// EndpointResult is an endpoint and the Operations a change triggered.
type EndpointResult struct {
	Endpoint   core.Endpoint
	Operations []core.Operation
}

// CreateEndpoint creates an endpoint and schedules start_compute. A branch
// has at most one read_write endpoint and at most
// ProjectLimits.MaxReadReplicasPerBranch read_only ones.
func (s *Service) CreateEndpoint(ctx context.Context, idem Idempotency, in CreateEndpointInput) (EndpointResult, error) {
	if in.Type == "" {
		in.Type = core.EndpointReadWrite
	}
	if in.Type != core.EndpointReadWrite && in.Type != core.EndpointReadOnly {
		return EndpointResult{}, invalidf("endpoint type %q", in.Type)
	}
	return mutate(s, ctx, idem, "CreateEndpoint", in, func(tx core.Tx, at time.Time) (EndpointResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return EndpointResult{}, err
		}
		if p.Limits.Suspended {
			return EndpointResult{}, limitf("project %s is suspended", p.ID)
		}
		b, err := projectBranch(ctx, tx, p.ID, in.BranchID)
		if err != nil {
			return EndpointResult{}, err
		}
		ep, err := s.planEndpoint(&p, &b, in.Type, in.ComputeSettings, at)
		if err != nil {
			return EndpointResult{}, err
		}
		existing, err := tx.ListEndpoints(ctx, p.ID, b.ID)
		if err != nil {
			return EndpointResult{}, err
		}
		replicas := 0
		for _, e := range existing {
			switch {
			case e.Type == core.EndpointReadOnly:
				replicas++
			case in.Type == core.EndpointReadWrite:
				return EndpointResult{}, fmt.Errorf("%w: branch %s already has read_write endpoint %s", core.ErrAlreadyExists, b.ID, e.ID)
			}
		}
		if in.Type == core.EndpointReadOnly && p.Limits.MaxReadReplicasPerBranch > 0 && replicas >= p.Limits.MaxReadReplicasPerBranch {
			return EndpointResult{}, limitf("branch %s already has %d read replicas", b.ID, replicas)
		}
		if err := tx.CreateEndpoint(ctx, &ep); err != nil {
			return EndpointResult{}, err
		}
		created, err := s.schedule(ctx, tx, p.ID, newOp(at, p.ID, b.ID, ep.ID, core.ActionStartCompute))
		if err != nil {
			return EndpointResult{}, err
		}
		return EndpointResult{Endpoint: ep, Operations: created}, nil
	})
}

// projectEndpoint returns a live endpoint and checks that it belongs to
// the project.
func projectEndpoint(ctx context.Context, tx core.Tx, projectID, id string) (core.Endpoint, error) {
	if err := validateEndpointID(id); err != nil {
		return core.Endpoint{}, err
	}
	e, err := tx.GetEndpoint(ctx, id)
	if err != nil {
		return core.Endpoint{}, err
	}
	if e.ProjectID != projectID {
		return core.Endpoint{}, notFoundf("endpoint %s", id)
	}
	return e, nil
}

// GetEndpoint returns an endpoint of a live project.
func (s *Service) GetEndpoint(ctx context.Context, projectID, id string) (core.Endpoint, error) {
	return read(s, ctx, func(tx core.Tx) (core.Endpoint, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return core.Endpoint{}, err
		}
		return projectEndpoint(ctx, tx, projectID, id)
	})
}

// ListEndpoints returns the endpoints of a live project, only those of
// branchID if it is not empty.
func (s *Service) ListEndpoints(ctx context.Context, projectID, branchID string) ([]core.Endpoint, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Endpoint, error) {
		if _, err := liveProject(ctx, tx, projectID); err != nil {
			return nil, err
		}
		if branchID != "" {
			if _, err := projectBranch(ctx, tx, projectID, branchID); err != nil {
				return nil, err
			}
		}
		return tx.ListEndpoints(ctx, projectID, branchID)
	})
}

// UpdateEndpointInput changes an endpoint's compute settings. Nil fields
// stay unchanged.
type UpdateEndpointInput struct {
	ProjectID             string
	EndpointID            string
	Bounds                *computeplan.Bounds
	SuspendTimeoutSeconds *int64
	// PgSettings, if set, replaces the endpoint's tenant-tunable Postgres
	// parameters (ComputeSettings.PgSettings); an empty map clears them.
	// They are reloadable, so a change schedules apply_config, unless it
	// adds or removes a library to preload (auto_explain), which needs
	// restart_compute.
	PgSettings *map[string]string
}

// UpdateEndpoint changes an endpoint's compute settings. If a CU-derived
// parameter that needs a restart changes (computeplan.RequiresRestart), it
// schedules restart_compute, otherwise apply_config, which also hands new
// bounds to the running compute (core.ComputeRuntime.ResizeCompute) and
// restarts it when the runtime cannot take them live; if the endpoint is a
// primary and a parameter its replicas must not undercut changes, it also
// schedules restart_compute for each read replica of the branch. The jobs
// skip computes that are not running. A request that changes nothing
// schedules nothing.
func (s *Service) UpdateEndpoint(ctx context.Context, idem Idempotency, in UpdateEndpointInput) (EndpointResult, error) {
	return mutate(s, ctx, idem, "UpdateEndpoint", in, func(tx core.Tx, at time.Time) (EndpointResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return EndpointResult{}, err
		}
		e, err := projectEndpoint(ctx, tx, p.ID, in.EndpointID)
		if err != nil {
			return EndpointResult{}, err
		}
		old := e
		if in.Bounds != nil {
			e.Bounds = *in.Bounds
		}
		if in.SuspendTimeoutSeconds != nil {
			e.SuspendTimeoutSeconds = *in.SuspendTimeoutSeconds
		}
		if in.PgSettings != nil {
			if e.PgSettings, err = userSettings(*in.PgSettings); err != nil {
				return EndpointResult{}, err
			}
		}
		if e.Bounds == old.Bounds && e.SuspendTimeoutSeconds == old.SuspendTimeoutSeconds && maps.Equal(e.PgSettings, old.PgSettings) {
			return EndpointResult{Endpoint: e}, nil
		}
		if _, err := p.Limits.CheckCompute(e.Bounds, e.SuspendTimeoutSeconds, s.cfg.ComputeLimits); err != nil {
			return EndpointResult{}, err
		}

		oldSettings := computeplan.PostgresSettings(old.Bounds, s.cfg.ComputeLimits)
		newSettings := computeplan.PostgresSettings(e.Bounds, s.cfg.ComputeLimits)
		action := core.ActionApplyConfig
		if needsComputeRestart(old, e, oldSettings, newSettings, s.cfg.ComputeLimits) ||
			!slices.Equal(computeplan.UserSettingLibraries(old.PgSettings), computeplan.UserSettingLibraries(e.PgSettings)) {
			action = core.ActionRestartCompute
		}
		ops := []pendingOp{newOp(at, p.ID, e.BranchID, e.ID, action)}
		if e.Type == core.EndpointReadWrite && replicaFloorRaised(oldSettings, newSettings) {
			eps, err := tx.ListEndpoints(ctx, p.ID, e.BranchID)
			if err != nil {
				return EndpointResult{}, err
			}
			for _, r := range eps {
				if r.Type == core.EndpointReadOnly {
					ops = append(ops, newOp(at, p.ID, r.BranchID, r.ID, core.ActionRestartCompute))
				}
			}
		}
		created, err := s.schedule(ctx, tx, p.ID, ops...)
		if err != nil {
			return EndpointResult{}, err
		}
		e.UpdatedAt = at
		if err := tx.UpdateEndpointSettings(ctx, &e); err != nil {
			return EndpointResult{}, err
		}
		return EndpointResult{Endpoint: e, Operations: created}, nil
	})
}

// RestartEndpoint schedules restart_compute, which replaces the running
// compute with a new one (a new compute ID) that starts with the current
// settings. The job skips an endpoint without a running compute: its next
// start pulls the current spec anyway, and that includes the endpoints of
// a suspended project. It fails with ErrLocked while another Operation
// holds the endpoint.
func (s *Service) RestartEndpoint(ctx context.Context, idem Idempotency, projectID, endpointID string) (EndpointResult, error) {
	in := struct{ ProjectID, EndpointID string }{projectID, endpointID}
	return mutate(s, ctx, idem, "RestartEndpoint", in, func(tx core.Tx, at time.Time) (EndpointResult, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return EndpointResult{}, err
		}
		e, err := projectEndpoint(ctx, tx, projectID, endpointID)
		if err != nil {
			return EndpointResult{}, err
		}
		created, err := s.schedule(ctx, tx, projectID, newOp(at, projectID, e.BranchID, e.ID, core.ActionRestartCompute))
		if err != nil {
			return EndpointResult{}, err
		}
		return EndpointResult{Endpoint: e, Operations: created}, nil
	})
}

// changed reports whether a setting selected by pick differs between a
// and b.
func changed(a, b map[string]string, pick func(string) bool) bool {
	keys := maps.Clone(a)
	maps.Copy(keys, b)
	for k := range keys {
		if pick(k) && a[k] != b[k] {
			return true
		}
	}
	return false
}

func replicaFloorRaised(oldSettings, newSettings map[string]string) bool {
	for _, name := range computeplan.ReplicaFloorSettings {
		oldVal, err1 := strconv.Atoi(oldSettings[name])
		newVal, err2 := strconv.Atoi(newSettings[name])
		if err1 != nil || err2 != nil {
			if oldSettings[name] != newSettings[name] {
				return true
			}
			continue
		}
		if newVal > oldVal {
			return true
		}
	}
	return false
}

// needsComputeRestart reports whether changing from old to cur requires
// restarting Postgres. Shrinking max_cu inside an autoscaled range (without
// lowering min_cu or changing max_connections) can resize live: vm-monitor
// shrinks the VM and neon.file_cache_size_limit dynamically, and keeping the
// slightly higher max_worker_processes / shared_buffers already allocated at
// old.Min RAM stays safe until the next restart.
func needsComputeRestart(old, cur core.Endpoint, oldSettings, newSettings map[string]string, lim computeplan.Limits) bool {
	if changed(oldSettings, newSettings, func(k string) bool {
		switch k {
		case "neon.max_file_cache_size", "max_worker_processes", "shared_buffers":
			return false
		default:
			return computeplan.RequiresRestart(k)
		}
	}) {
		return true
	}
	shrinkableChanged := oldSettings["neon.max_file_cache_size"] != newSettings["neon.max_file_cache_size"] ||
		oldSettings["max_worker_processes"] != newSettings["max_worker_processes"] ||
		oldSettings["shared_buffers"] != newSettings["shared_buffers"]
	if !shrinkableChanged {
		return false
	}
	oldLFC := computeplan.MaxFileCacheBytes(old.Bounds, lim)
	newLFC := computeplan.MaxFileCacheBytes(cur.Bounds, lim)
	if oldLFC == 0 || newLFC == 0 {
		return true
	}
	if cur.Bounds.Max > old.Bounds.Max || cur.Bounds.Min < old.Bounds.Min {
		return true
	}
	return newLFC > oldLFC ||
		computeplan.MaxWorkerProcesses(cur.Bounds) > computeplan.MaxWorkerProcesses(old.Bounds) ||
		computeplan.SharedBuffersBytes(cur.Bounds, lim) > computeplan.SharedBuffersBytes(old.Bounds, lim)
}

// DeleteEndpoint soft-deletes an endpoint and schedules suspend_compute,
// which the job skips if the compute is not running.
func (s *Service) DeleteEndpoint(ctx context.Context, idem Idempotency, projectID, endpointID string) (EndpointResult, error) {
	in := struct{ ProjectID, EndpointID string }{projectID, endpointID}
	out, err := mutate(s, ctx, idem, "DeleteEndpoint", in, func(tx core.Tx, at time.Time) (EndpointResult, error) {
		if _, err := lockLiveProject(ctx, tx, projectID); err != nil {
			return EndpointResult{}, err
		}
		e, err := projectEndpoint(ctx, tx, projectID, endpointID)
		if err != nil {
			return EndpointResult{}, err
		}
		if e.Type == core.EndpointReadWrite {
			if b, err := tx.GetBranch(ctx, e.BranchID); err == nil && b.Kind == core.BranchAnonymized {
				return EndpointResult{}, fmt.Errorf("%w: cannot delete the read-write endpoint of an anonymized branch", core.ErrFailedPrecondition)
			}
		}
		created, err := s.schedule(ctx, tx, projectID, newOp(at, projectID, e.BranchID, e.ID, core.ActionSuspendCompute))
		if err != nil {
			return EndpointResult{}, err
		}
		if err := tx.SoftDeleteEndpoint(ctx, e.ID, at); err != nil {
			return EndpointResult{}, err
		}
		e.UpdatedAt = at
		return EndpointResult{Endpoint: e, Operations: created}, nil
	})
	if err == nil {
		s.invalidate(ctx, core.EndpointChanged(endpointID))
	}
	return out, err
}
