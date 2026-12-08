package control

import (
	"context"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// MaxProjectNameLen is the longest project name, in characters.
const MaxProjectNameLen = 64

// CreateProjectInput describes a new project. The project gets a root
// default branch and a read_write endpoint on it.
type CreateProjectInput struct {
	Name string
	// PgVersion defaults to core.PgVersionGA.
	PgVersion        int
	HistoryRetention time.Duration
	Limits           core.ProjectLimits
	// Defaults with zero Bounds get DefaultBounds clamped to Limits.
	Defaults core.ProjectDefaults
	// BranchName names the default branch; default Config.DefaultBranchName.
	BranchName string
}

// DefaultBounds are the compute bounds of a project created without
// defaults.
var DefaultBounds = computeplan.Bounds{Min: 0.25, Max: 2}

// CreateProjectResult is the new project with its default branch and
// endpoint, and the Operations that materialize them.
type CreateProjectResult struct {
	Project    core.Project
	Branch     core.Branch
	Endpoint   core.Endpoint
	Operations []core.Operation
}

// CreateProject creates a project. Its Operations are create_timeline for
// the root branch (the job also creates the tenant and pushes
// pitr_interval) and, unless the project is created suspended,
// start_compute for its endpoint.
func (s *Service) CreateProject(ctx context.Context, idem Idempotency, in CreateProjectInput) (CreateProjectResult, error) {
	if in.PgVersion == 0 {
		in.PgVersion = core.PgVersionGA
	}
	if in.BranchName == "" {
		in.BranchName = s.cfg.DefaultBranchName
	}
	if in.Defaults.Bounds == (computeplan.Bounds{}) {
		in.Defaults.Bounds = defaultBounds(in.Limits)
	}
	if err := validateName("project", in.Name, MaxProjectNameLen); err != nil {
		return CreateProjectResult{}, err
	}
	if err := validateName("branch", in.BranchName, core.MaxBranchNameLen); err != nil {
		return CreateProjectResult{}, err
	}
	if err := core.ValidatePgVersion(in.PgVersion, s.cfg.AllowBaselinePgVersion); err != nil {
		return CreateProjectResult{}, err
	}
	if err := in.Limits.Validate(); err != nil {
		return CreateProjectResult{}, err
	}
	if err := in.Limits.CheckHistoryRetention(in.HistoryRetention); err != nil {
		return CreateProjectResult{}, err
	}
	if err := in.Defaults.Validate(in.Limits, s.cfg.ComputeLimits); err != nil {
		return CreateProjectResult{}, err
	}

	return mutate(s, ctx, idem, "CreateProject", in, func(tx core.Tx, at time.Time) (CreateProjectResult, error) {
		p := core.Project{
			ID:               newID(),
			Name:             in.Name,
			RegionID:         s.cfg.RegionID,
			TenantID:         pgident.NewTenantID(),
			PgVersion:        in.PgVersion,
			HistoryRetention: in.HistoryRetention,
			Limits:           in.Limits,
			Defaults:         in.Defaults,
			CreatedAt:        at,
			UpdatedAt:        at,
		}
		tl := core.Timeline{ID: pgident.NewTimelineID(), ProjectID: p.ID, CreatedAt: at}
		b := core.Branch{
			ID:                newID(),
			ProjectID:         p.ID,
			Name:              in.BranchName,
			Kind:              core.BranchStandard,
			CurrentTimelineID: tl.ID,
			Default:           true,
			CreatedAt:         at,
			UpdatedAt:         at,
		}
		ep := newEndpoint(&p, &b, core.EndpointReadWrite, in.Defaults.Bounds, in.Defaults.SuspendTimeoutSeconds, at)
		if err := tx.CreateProject(ctx, &p); err != nil {
			return CreateProjectResult{}, err
		}
		if err := tx.CreateTimeline(ctx, &tl); err != nil {
			return CreateProjectResult{}, err
		}
		if err := tx.CreateBranch(ctx, &b); err != nil {
			return CreateProjectResult{}, err
		}
		if err := tx.CreateEndpoint(ctx, &ep); err != nil {
			return CreateProjectResult{}, err
		}
		ops := []pendingOp{newOp(at, p.ID, b.ID, "", core.ActionCreateTimeline)}
		if !p.Limits.Suspended {
			ops = append(ops, newOp(at, p.ID, b.ID, ep.ID, core.ActionStartCompute))
		}
		created, err := s.create(ctx, tx, ops...)
		if err != nil {
			return CreateProjectResult{}, err
		}
		return CreateProjectResult{Project: p, Branch: b, Endpoint: ep, Operations: created}, nil
	})
}

// defaultBounds clamps DefaultBounds to the project's CU limits.
func defaultBounds(l core.ProjectLimits) computeplan.Bounds {
	b := DefaultBounds
	if l.MinCU > 0 && b.Min < l.MinCU {
		b.Min = l.MinCU
	}
	if l.MaxCU > 0 && b.Max > l.MaxCU {
		b.Max = l.MaxCU
	}
	if b.Max < b.Min {
		b.Max = b.Min
	}
	return b
}

// GetProject returns a project, including a soft-deleted one.
func (s *Service) GetProject(ctx context.Context, id string) (core.Project, error) {
	return read(s, ctx, func(tx core.Tx) (core.Project, error) {
		return tx.GetProject(ctx, id)
	})
}

// ListProjectsParams selects a page of projects.
type ListProjectsParams struct {
	// AfterID is the last ID of the previous page; empty for the first.
	AfterID     string
	PageSize    int
	ShowDeleted bool
}

// ListProjects returns projects in ID order.
func (s *Service) ListProjects(ctx context.Context, p ListProjectsParams) ([]core.Project, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Project, error) {
		return tx.ListProjects(ctx, core.ListProjectsParams{
			AfterID: p.AfterID, Limit: pageSize(p.PageSize), ShowDeleted: p.ShowDeleted,
		})
	})
}

// UpdateProjectInput changes a project. Nil fields stay unchanged.
type UpdateProjectInput struct {
	ProjectID        string
	Name             *string
	HistoryRetention *time.Duration
	// Defaults apply to computes created afterwards only.
	Defaults *core.ProjectDefaults
	// Limits replace the project's limits as a whole (pushed by the
	// upstream platform).
	Limits *core.ProjectLimits
}

// ProjectResult is a project and the Operations a change triggered.
type ProjectResult struct {
	Project    core.Project
	Operations []core.Operation
}

// UpdateProject changes a live project. A new history window schedules
// tenant_config; setting Limits.Suspended schedules suspend_project.
// Existing computes keep their settings even if new limits no longer
// allow them.
func (s *Service) UpdateProject(ctx context.Context, idem Idempotency, in UpdateProjectInput) (ProjectResult, error) {
	if in.Name != nil {
		if err := validateName("project", *in.Name, MaxProjectNameLen); err != nil {
			return ProjectResult{}, err
		}
	}
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return ProjectResult{}, err
		}
	}
	out, err := mutate(s, ctx, idem, "UpdateProject", in, func(tx core.Tx, at time.Time) (ProjectResult, error) {
		p, err := lockLiveProject(ctx, tx, in.ProjectID)
		if err != nil {
			return ProjectResult{}, err
		}
		old := p
		if in.Name != nil {
			p.Name = *in.Name
		}
		if in.HistoryRetention != nil {
			p.HistoryRetention = *in.HistoryRetention
		}
		if in.Defaults != nil {
			p.Defaults = *in.Defaults
		}
		if in.Limits != nil {
			p.Limits = *in.Limits
		}
		if err := p.Limits.CheckHistoryRetention(p.HistoryRetention); err != nil {
			return ProjectResult{}, err
		}
		if err := p.Defaults.Validate(p.Limits, s.cfg.ComputeLimits); err != nil {
			return ProjectResult{}, err
		}
		var ops []pendingOp
		if p.HistoryRetention != old.HistoryRetention {
			ops = append(ops, newOp(at, p.ID, "", "", core.ActionTenantConfig))
		}
		if p.Limits.Suspended && !old.Limits.Suspended {
			ops = append(ops, newOp(at, p.ID, "", "", core.ActionSuspendProject))
		}
		created, err := s.schedule(ctx, tx, p.ID, ops...)
		if err != nil {
			return ProjectResult{}, err
		}
		p.UpdatedAt = at
		if err := tx.UpdateProject(ctx, &p); err != nil {
			return ProjectResult{}, err
		}
		return ProjectResult{Project: p, Operations: created}, nil
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(in.ProjectID))
	}
	return out, err
}

// DeleteProject soft-deletes a project and schedules suspend_project to
// stop its computes. The tenant is purged after core.SoftDeleteRetention by
// a periodic job. It fails with ErrLocked while any Operation of the
// project is unfinished.
func (s *Service) DeleteProject(ctx context.Context, idem Idempotency, projectID string) (ProjectResult, error) {
	out, err := mutate(s, ctx, idem, "DeleteProject", projectID, func(tx core.Tx, at time.Time) (ProjectResult, error) {
		p, err := lockLiveProject(ctx, tx, projectID)
		if err != nil {
			return ProjectResult{}, err
		}
		created, err := s.schedule(ctx, tx, p.ID, newOp(at, p.ID, "", "", core.ActionSuspendProject))
		if err != nil {
			return ProjectResult{}, err
		}
		if err := tx.SoftDeleteProject(ctx, p.ID, at); err != nil {
			return ProjectResult{}, err
		}
		p.DeletedAt, p.UpdatedAt = &at, at
		return ProjectResult{Project: p, Operations: created}, nil
	})
	if err == nil {
		s.invalidate(ctx, core.ProjectChanged(projectID))
	}
	return out, err
}

// lockLiveProject locks a project for the rest of tx and returns it, or
// ErrNotFound if it does not exist or is soft-deleted.
func lockLiveProject(ctx context.Context, tx core.Tx, id string) (core.Project, error) {
	p, err := tx.LockProject(ctx, id)
	if err != nil {
		return core.Project{}, err
	}
	if p.IsDeleted() {
		return core.Project{}, notFoundf("project %s is deleted", id)
	}
	return p, nil
}

// liveProject is lockLiveProject without the lock, for reads.
func liveProject(ctx context.Context, tx core.Tx, id string) (core.Project, error) {
	p, err := tx.GetProject(ctx, id)
	if err != nil {
		return core.Project{}, err
	}
	if p.IsDeleted() {
		return core.Project{}, notFoundf("project %s is deleted", id)
	}
	return p, nil
}
