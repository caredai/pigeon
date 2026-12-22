package control

import (
	"context"
	"fmt"
	"slices"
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
	// DatabaseName names the default database; default
	// DefaultDatabaseName.
	DatabaseName string
	// RoleName names the default database's owner role; default
	// DatabaseName + "_owner".
	RoleName string
	// MaintenanceWindow, if set, is when maintenance may restart the
	// project's computes; nil uses the server's default window.
	MaintenanceWindow *core.MaintenanceWindow
	// PreloadLibraries overrides the server's default shared_preload_libraries
	// (after neon); nil uses the server default.
	PreloadLibraries []string
	// CronDatabaseName sets cron.database_name; empty uses pg_cron's default.
	CronDatabaseName string
	// OwnerPrincipal records the authenticated caller that created the
	// project for per-principal authorization.
	OwnerPrincipal string `json:"-"`
}

// DefaultDatabaseName names a new project's database unless the caller
// picks one; its owner role is "<database>_owner", as in Neon
// (neondb/neondb_owner).
const DefaultDatabaseName = "neondb"

// defaultRoleSuffix turns a database name into its owner role's name.
const defaultRoleSuffix = "_owner"

// DefaultBounds are the compute bounds of a project created without
// defaults.
var DefaultBounds = computeplan.Bounds{Min: 0.25, Max: 2}

// CreateProjectResult is the new project with its default branch,
// endpoint, owner role and database, and the Operations that materialize
// them. Password is the owner role's generated password. Like
// RoleResult.Password it is never stored, so a replayed request returns
// none.
type CreateProjectResult struct {
	Project    core.Project
	Branch     core.Branch
	Endpoint   core.Endpoint
	Role       core.Role
	Password   string `json:"-"`
	Database   core.Database
	Operations []core.Operation
}

// CreateProject creates a project with a root default branch, a
// read_write endpoint, and an owner role with a generated password that
// owns the default database (architecture §4.5). The first compute pulls
// them with its spec, so no apply_config is needed. Its Operations are
// create_timeline for the root branch (the job also creates the tenant and
// pushes pitr_interval) and, unless the project is created suspended,
// start_compute for its endpoint.
func (s *Service) CreateProject(ctx context.Context, idem Idempotency, in CreateProjectInput) (CreateProjectResult, error) {
	if in.PgVersion == 0 {
		in.PgVersion = core.PgVersionGA
	}
	if in.BranchName == "" {
		in.BranchName = s.cfg.DefaultBranchName
	}
	if in.DatabaseName == "" {
		in.DatabaseName = DefaultDatabaseName
	}
	if in.RoleName == "" {
		in.RoleName = in.DatabaseName + defaultRoleSuffix
	}
	if err := core.ValidateDatabaseName(in.DatabaseName); err != nil {
		return CreateProjectResult{}, err
	}
	if err := core.ValidateRoleName(in.RoleName); err != nil {
		return CreateProjectResult{}, err
	}
	if in.Defaults.Bounds == (computeplan.Bounds{}) {
		// DefaultBounds moved into the CU limits; a fixed size must
		// disable suspension.
		in.Defaults.Bounds = in.Limits.FitBounds(DefaultBounds, s.cfg.ComputeLimits)
		if in.Defaults.Bounds.IsFixedSize(s.cfg.ComputeLimits) && in.Defaults.SuspendTimeoutSeconds == computeplan.SuspendDefault {
			in.Defaults.SuspendTimeoutSeconds = computeplan.SuspendDisabled
		}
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
	if err := in.Limits.Validate(s.cfg.ComputeLimits); err != nil {
		return CreateProjectResult{}, err
	}
	if err := in.Limits.CheckHistoryRetention(in.HistoryRetention); err != nil {
		return CreateProjectResult{}, err
	}
	if err := in.Defaults.Validate(in.Limits, s.cfg.ComputeLimits); err != nil {
		return CreateProjectResult{}, err
	}
	window, err := normalizeWindow(in.MaintenanceWindow)
	if err != nil {
		return CreateProjectResult{}, err
	}
	in.MaintenanceWindow = window
	pw, verifier, err := s.newSecret()
	if err != nil {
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

			MaintenanceWindow: in.MaintenanceWindow,
			OwnerPrincipal:    in.OwnerPrincipal,
			PreloadLibraries:  in.PreloadLibraries,
			CronDatabaseName:  in.CronDatabaseName,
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
		if err := tx.PutRole(ctx, b.ID, in.RoleName, verifier, at); err != nil {
			return CreateProjectResult{}, err
		}
		role, err := tx.GetRole(ctx, b.ID, in.RoleName)
		if err != nil {
			return CreateProjectResult{}, err
		}
		db := core.Database{Name: in.DatabaseName, Owner: in.RoleName, CreatedAt: at}
		if err := tx.CreateDatabase(ctx, b.ID, &db); err != nil {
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
		return CreateProjectResult{
			Project: p, Branch: b, Endpoint: ep,
			Role: role, Password: pw, Database: db,
			Operations: created,
		}, nil
	})
}

// normalizeWindow validates a maintenance window and returns a copy with
// its weekdays sorted; nil stays nil.
func normalizeWindow(w *core.MaintenanceWindow) (*core.MaintenanceWindow, error) {
	if w == nil {
		return nil, nil
	}
	if err := w.Validate(); err != nil {
		return nil, err
	}
	n := w.Normalize()
	return &n, nil
}

// GetProject returns a project, including a soft-deleted one.
func (s *Service) GetProject(ctx context.Context, id string) (core.Project, error) {
	return read(s, ctx, func(tx core.Tx) (core.Project, error) {
		return tx.GetProject(ctx, id)
	})
}

// AuthorizeProject checks that principal owns projectID. Returns
// core.ErrNotFound if the project does not exist, and
// core.ErrPermissionDenied if it belongs to another principal.
func (s *Service) AuthorizeProject(ctx context.Context, projectID, principal string) error {
	return s.store.ReadTx(ctx, func(tx core.Tx) error {
		p, err := tx.GetProject(ctx, projectID)
		if err != nil {
			return err
		}
		if p.OwnerPrincipal == "" || p.OwnerPrincipal != principal {
			return fmt.Errorf("%w: caller is not the owner of project %s", core.ErrPermissionDenied, projectID)
		}
		return nil
	})
}

// ListProjectsParams selects a page of projects.
type ListProjectsParams struct {
	// AfterID is the last ID of the previous page; empty for the first.
	AfterID        string
	PageSize       int
	ShowDeleted    bool
	OwnerPrincipal string
}

// ListProjects returns projects in ID order.
func (s *Service) ListProjects(ctx context.Context, p ListProjectsParams) ([]core.Project, error) {
	return read(s, ctx, func(tx core.Tx) ([]core.Project, error) {
		return tx.ListProjects(ctx, core.ListProjectsParams{
			AfterID: p.AfterID, Limit: pageSize(p.PageSize), ShowDeleted: p.ShowDeleted, OwnerPrincipal: p.OwnerPrincipal,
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
	// EnableLogicalReplication turns on wal_level=logical for every
	// compute of the project, which restarts them. It cannot be turned
	// off; false changes nothing.
	EnableLogicalReplication bool
	// ProtectedChildPasswords, if set, says whether child branches of
	// protected branches get new role passwords.
	ProtectedChildPasswords *bool
	// MaintenanceWindow, if set, replaces the project's maintenance
	// window. A different window clears MaintenanceScheduledFor: the
	// maintenance sweep schedules again, with new notice.
	MaintenanceWindow *core.MaintenanceWindow
	// SetPreloadLibraries replaces Project.PreloadLibraries with
	// PreloadLibraries (nil/empty reverts to server default) and restarts
	// running computes.
	SetPreloadLibraries bool
	PreloadLibraries    []string
	// CronDatabaseName, if non-nil, replaces Project.CronDatabaseName and
	// restarts running computes.
	CronDatabaseName *string
}

// ProjectResult is a project and the Operations a change triggered.
type ProjectResult struct {
	Project    core.Project
	Operations []core.Operation
}

// UpdateProject changes a live project. A new history window schedules
// tenant_config; setting Limits.Suspended schedules suspend_project;
// enabling logical replication schedules restart_compute for every
// endpoint (an endpoint without a running compute picks the setting up on
// its next start).
// Existing computes keep their settings even if new limits no longer
// allow them.
func (s *Service) UpdateProject(ctx context.Context, idem Idempotency, in UpdateProjectInput) (ProjectResult, error) {
	if in.Name != nil {
		if err := validateName("project", *in.Name, MaxProjectNameLen); err != nil {
			return ProjectResult{}, err
		}
	}
	if in.Limits != nil {
		if err := in.Limits.Validate(s.cfg.ComputeLimits); err != nil {
			return ProjectResult{}, err
		}
	}
	window, err := normalizeWindow(in.MaintenanceWindow)
	if err != nil {
		return ProjectResult{}, err
	}
	in.MaintenanceWindow = window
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
		if in.ProtectedChildPasswords != nil {
			p.ProtectedChildPasswords = *in.ProtectedChildPasswords
		}
		if in.MaintenanceWindow != nil && !in.MaintenanceWindow.Equal(p.MaintenanceWindow) {
			p.MaintenanceWindow = in.MaintenanceWindow
			if err := cancelMaintenance(ctx, tx, s.cfg.OnMaintenanceCancelled, &p, MaintenanceWindowChanged); err != nil {
				return ProjectResult{}, err
			}
		}
		preloadChanged := false
		if in.SetPreloadLibraries {
			var next []string
			if len(in.PreloadLibraries) > 0 {
				next = append([]string(nil), in.PreloadLibraries...)
			}
			if !slices.Equal(p.PreloadLibraries, next) {
				p.PreloadLibraries = next
				preloadChanged = true
			}
		}
		if in.CronDatabaseName != nil && *in.CronDatabaseName != p.CronDatabaseName {
			p.CronDatabaseName = *in.CronDatabaseName
			preloadChanged = true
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
		restartAll := false
		if in.EnableLogicalReplication && !p.LogicalReplication {
			p.LogicalReplication = true
			restartAll = true
		}
		if preloadChanged {
			restartAll = true
		}
		if restartAll {
			if !p.Limits.Suspended {
				eps, err := tx.ListEndpoints(ctx, p.ID, "")
				if err != nil {
					return ProjectResult{}, err
				}
				for _, e := range eps {
					if in.EnableLogicalReplication || e.State.IsRunning() {
						ops = append(ops, newOp(at, p.ID, e.BranchID, e.ID, core.ActionRestartCompute))
					}
				}
			}
		} else if !p.Limits.Suspended && (p.Limits.StorageQuotaBytes != old.Limits.StorageQuotaBytes ||
			p.Limits.MaxSchemaOnlyBranchBytes != old.Limits.MaxSchemaOnlyBranchBytes) {
			// Push the updated neon.max_cluster_size to running computes without restarting them.
			eps, err := tx.ListEndpoints(ctx, p.ID, "")
			if err != nil {
				return ProjectResult{}, err
			}
			for _, e := range eps {
				if e.State.IsRunning() {
					ops = append(ops, newOp(at, p.ID, e.BranchID, e.ID, core.ActionApplyConfig))
				}
			}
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
// stop its computes. After core.SoftDeleteRetention the purge sweep
// (Sweeper.Purge) schedules delete_tenant, which deletes the tenant and
// leaves tombstones (Tx.PurgeProject). It fails with ErrLocked while any
// Operation of the project is unfinished.
func (s *Service) DeleteProject(ctx context.Context, idem Idempotency, projectID string) (ProjectResult, error) {
	out, err := mutate(s, ctx, idem, "DeleteProject", projectID, func(tx core.Tx, at time.Time) (ProjectResult, error) {
		p, err := lockLiveProject(ctx, tx, projectID)
		if err != nil {
			return ProjectResult{}, err
		}
		// apply_data_api stops the PostgREST of a deleted project.
		ops, err := dataAPIOps(ctx, tx, p.ID, at)
		if err != nil {
			return ProjectResult{}, err
		}
		created, err := s.schedule(ctx, tx, p.ID, append([]pendingOp{newOp(at, p.ID, "", "", core.ActionSuspendProject)}, ops...)...)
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

// RecoverProject undoes DeleteProject while the project is still
// recoverable (core.Project.Recoverable: within core.SoftDeleteRetention
// and before the purge deleted the tenant). Deletion only marked the
// project row, so clearing that mark brings back its branches, endpoints,
// roles, databases and allowlist exactly as they were. It schedules no
// Operation but apply_data_api for enabled Data APIs: the computes
// suspend_project stopped stay idle until the next wake-up or start. Recovering a live project returns it unchanged, so a
// retry without an Idempotency-Key is harmless too.
//
// While suspend_project (or any other Operation) of the project is
// unfinished it fails with ErrLocked, so a compute woken after recovery
// cannot be suspended by it. Once the purge has scheduled delete_tenant,
// which happens only after the retention, the project is no longer
// recoverable: ErrNotFound, like a purged one. The purge cannot overtake
// a recovery either: both lock the project row, the purge sweep skips a
// project that is not deleted, and delete_tenant fails on one.
func (s *Service) RecoverProject(ctx context.Context, idem Idempotency, projectID string) (ProjectResult, error) {
	recovered := false
	out, err := mutate(s, ctx, idem, "RecoverProject", projectID, func(tx core.Tx, at time.Time) (ProjectResult, error) {
		p, err := tx.LockProject(ctx, projectID)
		if err != nil {
			return ProjectResult{}, err
		}
		if !p.IsDeleted() {
			return ProjectResult{Project: p, Operations: []core.Operation{}}, nil
		}
		if !p.Recoverable(at) {
			return ProjectResult{}, notFoundf("project %s was deleted at %s and can no longer be recovered",
				p.ID, p.DeletedAt.Format(time.RFC3339))
		}
		running, err := tx.ListUnfinishedOperations(ctx, p.ID)
		if err != nil {
			return ProjectResult{}, err
		}
		for _, op := range running {
			if op.Action == core.ActionDeleteTenant {
				return ProjectResult{}, notFoundf("project %s is being purged", p.ID)
			}
		}
		if len(running) > 0 {
			return ProjectResult{}, &LockedError{Blocking: running}
		}
		if err := tx.RecoverProject(ctx, p.ID, at); err != nil {
			return ProjectResult{}, err
		}
		p.DeletedAt, p.UpdatedAt = nil, at
		recovered = true
		// The deletion stopped the PostgREST of its Data APIs; start them
		// again.
		ops, err := dataAPIOps(ctx, tx, p.ID, at)
		if err != nil {
			return ProjectResult{}, err
		}
		created := []core.Operation{}
		if len(ops) > 0 {
			if created, err = s.schedule(ctx, tx, p.ID, ops...); err != nil {
				return ProjectResult{}, err
			}
		}
		return ProjectResult{Project: p, Operations: created}, nil
	})
	if err == nil && recovered {
		// Proxies cache "endpoint disabled" for the deleted project.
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
