package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// CoreStore implements core.Store over a pgx pool.
type CoreStore struct {
	pool *pgxpool.Pool
}

var _ core.Store = (*CoreStore)(nil)

// NewCoreStore returns a core.Store over pool.
func NewCoreStore(pool *pgxpool.Pool) *CoreStore { return &CoreStore{pool: pool} }

// InTx implements core.Store.
func (s *CoreStore) InTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.run(ctx, pgx.TxOptions{}, fn)
}

// ReadTx implements core.Store.
func (s *CoreStore) ReadTx(ctx context.Context, fn func(core.Tx) error) error {
	return s.run(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, fn)
}

func (s *CoreStore) run(ctx context.Context, opts pgx.TxOptions, fn func(core.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		return fn(&Tx{tx: tx, q: db.New(tx)})
	})
}

// Tx implements core.Tx. PgxTx exposes the driver transaction so a
// core.Jobs implementation (River) can insert jobs in it.
type Tx struct {
	tx pgx.Tx
	q  *db.Queries
}

var _ core.Tx = (*Tx)(nil)

// PgxTx returns the underlying transaction.
func (t *Tx) PgxTx() pgx.Tx { return t.tx }

// mapErr turns driver errors into core errors.
func mapErr(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	what := fmt.Sprintf(format, args...)
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("store: %s: %w", what, core.ErrNotFound)
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		return fmt.Errorf("store: %s: %w: %s", what, core.ErrAlreadyExists, pgErr.ConstraintName)
	}
	return fmt.Errorf("store: %s: %w", what, err)
}

// affected maps "no row changed" to ErrNotFound.
func affected(n int64, err error, format string, args ...any) error {
	if err != nil {
		return mapErr(err, format, args...)
	}
	if n == 0 {
		return fmt.Errorf("store: %s: %w", fmt.Sprintf(format, args...), core.ErrNotFound)
	}
	return nil
}

// parseID parses a Pigeon UUID. A malformed ID cannot exist, so lookups
// report it as ErrNotFound.
func parseID(kind, s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("store: %s %q: %w", kind, s, core.ErrNotFound)
	}
	return id, nil
}

func optID(s string) (*uuid.UUID, error) {
	if s == "" {
		return nil, nil
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("store: invalid ID %q: %w", s, err)
	}
	return &id, nil
}

func idString(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// limitsJSON is the stored form of core.ProjectLimits (projects.limits).
// Durations are seconds.
type limitsJSON struct {
	MinCU                    float64 `json:"min_cu"`
	MaxCU                    float64 `json:"max_cu"`
	AllowFixedSizeCompute    bool    `json:"allow_fixed_size_compute"`
	SuspendTimeoutMinSeconds int64   `json:"suspend_timeout_min_seconds"`
	SuspendTimeoutMaxSeconds int64   `json:"suspend_timeout_max_seconds"`
	AllowDisableSuspend      bool    `json:"allow_disable_suspend"`
	MaxActiveComputes        int     `json:"max_active_computes"`
	HistoryRetentionMaxSecs  int64   `json:"history_retention_max_seconds"`
	StorageQuotaBytes        int64   `json:"storage_quota_bytes"`
	MaxSchemaOnlyBranchBytes int64   `json:"max_schema_only_branch_bytes"`
	MaxBranches              int     `json:"max_branches"`
	MaxUnarchivedBranches    int     `json:"max_unarchived_branches"`
	MaxRootBranches          int     `json:"max_root_branches"`
	MaxReadReplicasPerBranch int     `json:"max_read_replicas_per_branch"`
	MaxRolesPerBranch        int     `json:"max_roles_per_branch"`
	MaxSnapshots             int     `json:"max_snapshots"`
	Suspended                bool    `json:"suspended"`
}

// defaultsJSON is the stored form of core.ProjectDefaults (projects.defaults).
type defaultsJSON struct {
	MinCU                 float64 `json:"min_cu"`
	MaxCU                 float64 `json:"max_cu"`
	SuspendTimeoutSeconds int64   `json:"suspend_timeout_seconds"`
}

// utc normalizes a timestamp read from PostgreSQL (pgx returns local time)
// to UTC, the zone control writes.
func utc(t time.Time) time.Time { return t.UTC() }

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

func fromSeconds(s int64) time.Duration { return time.Duration(s) * time.Second }

func encodeLimits(l core.ProjectLimits) ([]byte, error) {
	return json.Marshal(limitsJSON{
		MinCU: float64(l.MinCU), MaxCU: float64(l.MaxCU), AllowFixedSizeCompute: l.AllowFixedSizeCompute,
		SuspendTimeoutMinSeconds: seconds(l.SuspendTimeoutMin), SuspendTimeoutMaxSeconds: seconds(l.SuspendTimeoutMax),
		AllowDisableSuspend: l.AllowDisableSuspend, MaxActiveComputes: l.MaxActiveComputes,
		HistoryRetentionMaxSecs: seconds(l.HistoryRetentionMax), StorageQuotaBytes: l.StorageQuotaBytes,
		MaxSchemaOnlyBranchBytes: l.MaxSchemaOnlyBranchBytes, MaxBranches: l.MaxBranches,
		MaxUnarchivedBranches: l.MaxUnarchivedBranches, MaxRootBranches: l.MaxRootBranches,
		MaxReadReplicasPerBranch: l.MaxReadReplicasPerBranch, MaxRolesPerBranch: l.MaxRolesPerBranch,
		MaxSnapshots: l.MaxSnapshots, Suspended: l.Suspended,
	})
}

func decodeLimits(b []byte) (core.ProjectLimits, error) {
	var j limitsJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return core.ProjectLimits{}, fmt.Errorf("store: decode limits: %w", err)
	}
	return core.ProjectLimits{
		MinCU: computeplan.CU(j.MinCU), MaxCU: computeplan.CU(j.MaxCU), AllowFixedSizeCompute: j.AllowFixedSizeCompute,
		SuspendTimeoutMin: fromSeconds(j.SuspendTimeoutMinSeconds), SuspendTimeoutMax: fromSeconds(j.SuspendTimeoutMaxSeconds),
		AllowDisableSuspend: j.AllowDisableSuspend, MaxActiveComputes: j.MaxActiveComputes,
		HistoryRetentionMax: fromSeconds(j.HistoryRetentionMaxSecs), StorageQuotaBytes: j.StorageQuotaBytes,
		MaxSchemaOnlyBranchBytes: j.MaxSchemaOnlyBranchBytes, MaxBranches: j.MaxBranches,
		MaxUnarchivedBranches: j.MaxUnarchivedBranches, MaxRootBranches: j.MaxRootBranches,
		MaxReadReplicasPerBranch: j.MaxReadReplicasPerBranch, MaxRolesPerBranch: j.MaxRolesPerBranch,
		MaxSnapshots: j.MaxSnapshots, Suspended: j.Suspended,
	}, nil
}

func encodeDefaults(d core.ProjectDefaults) ([]byte, error) {
	return json.Marshal(defaultsJSON{
		MinCU: float64(d.Bounds.Min), MaxCU: float64(d.Bounds.Max), SuspendTimeoutSeconds: d.SuspendTimeoutSeconds,
	})
}

func decodeDefaults(b []byte) (core.ProjectDefaults, error) {
	var j defaultsJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return core.ProjectDefaults{}, fmt.Errorf("store: decode defaults: %w", err)
	}
	return core.ProjectDefaults{
		Bounds:                computeplan.Bounds{Min: computeplan.CU(j.MinCU), Max: computeplan.CU(j.MaxCU)},
		SuspendTimeoutSeconds: j.SuspendTimeoutSeconds,
	}, nil
}

// maintenanceJSON is the stored form of core.MaintenanceWindow
// (projects.maintenance_window); times are "HH:MM" UTC.
type maintenanceJSON struct {
	Weekdays []int  `json:"weekdays"`
	Start    string `json:"start"`
	End      string `json:"end"`
}

func encodeMaintenance(w *core.MaintenanceWindow) ([]byte, error) {
	if w == nil {
		return nil, nil
	}
	return json.Marshal(maintenanceJSON{
		Weekdays: w.Weekdays, Start: core.FormatTimeOfDay(w.Start), End: core.FormatTimeOfDay(w.End),
	})
}

func decodeMaintenance(b []byte) (*core.MaintenanceWindow, error) {
	if b == nil {
		return nil, nil
	}
	var j maintenanceJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("store: decode maintenance window: %w", err)
	}
	start, err := core.ParseTimeOfDay(j.Start)
	if err != nil {
		return nil, fmt.Errorf("store: decode maintenance window: %w", err)
	}
	end, err := core.ParseTimeOfDay(j.End)
	if err != nil {
		return nil, fmt.Errorf("store: decode maintenance window: %w", err)
	}
	return &core.MaintenanceWindow{Weekdays: j.Weekdays, Start: start, End: end}, nil
}

func toProject(r db.Project) (core.Project, error) {
	tenant, err := pgident.ParseTenantID(r.TenantID)
	if err != nil {
		return core.Project{}, fmt.Errorf("store: project %s: %w", r.ID, err)
	}
	limits, err := decodeLimits(r.Limits)
	if err != nil {
		return core.Project{}, err
	}
	defaults, err := decodeDefaults(r.Defaults)
	if err != nil {
		return core.Project{}, err
	}
	window, err := decodeMaintenance(r.MaintenanceWindow)
	if err != nil {
		return core.Project{}, err
	}
	return core.Project{
		ID:                      r.ID.String(),
		Name:                    r.Name,
		RegionID:                r.RegionID,
		TenantID:                tenant,
		PgVersion:               int(r.PgVersion),
		HistoryRetention:        fromSeconds(r.HistoryRetentionSeconds),
		Limits:                  limits,
		Defaults:                defaults,
		CreatedAt:               utc(r.CreatedAt),
		UpdatedAt:               utc(r.UpdatedAt),
		DeletedAt:               utcPtr(r.DeletedAt),
		PurgedAt:                utcPtr(r.PurgedAt),
		LogicalReplication:      r.LogicalReplication,
		ProtectedChildPasswords: r.ProtectedChildPasswords,
		MaintenanceWindow:       window,
		MaintenanceScheduledFor: utcPtr(r.MaintenanceScheduledFor),
		OwnerPrincipal:          r.OwnerPrincipal,
		StorageUsedBytes:        r.StorageUsedBytes,
		PreloadLibraries:        r.PreloadLibraries,
		CronDatabaseName:        r.CronDatabaseName,
	}, nil
}

// CreateProject implements core.Tx.
func (t *Tx) CreateProject(ctx context.Context, p *core.Project) error {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return fmt.Errorf("store: project ID: %w", err)
	}
	limits, err := encodeLimits(p.Limits)
	if err != nil {
		return err
	}
	defaults, err := encodeDefaults(p.Defaults)
	if err != nil {
		return err
	}
	window, err := encodeMaintenance(p.MaintenanceWindow)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateProject(ctx, db.CreateProjectParams{
		ID: id, Name: p.Name, RegionID: p.RegionID, TenantID: p.TenantID.String(), PgVersion: int32(p.PgVersion),
		HistoryRetentionSeconds: seconds(p.HistoryRetention), Limits: limits, Defaults: defaults,
		MaintenanceWindow: window, OwnerPrincipal: p.OwnerPrincipal,
		PreloadLibraries: p.PreloadLibraries, CronDatabaseName: p.CronDatabaseName, CreatedAt: p.CreatedAt,
	}), "create project %s", p.ID)
}

// GetProject implements core.Tx.
func (t *Tx) GetProject(ctx context.Context, id string) (core.Project, error) {
	uid, err := parseID("project", id)
	if err != nil {
		return core.Project{}, err
	}
	r, err := t.q.GetProject(ctx, uid)
	if err != nil {
		return core.Project{}, mapErr(err, "project %s", id)
	}
	return toProject(r)
}

// LockProject implements core.Tx with SELECT … FOR UPDATE.
func (t *Tx) LockProject(ctx context.Context, id string) (core.Project, error) {
	uid, err := parseID("project", id)
	if err != nil {
		return core.Project{}, err
	}
	r, err := t.q.GetProjectForUpdate(ctx, uid)
	if err != nil {
		return core.Project{}, mapErr(err, "lock project %s", id)
	}
	return toProject(r)
}

// ListProjects implements core.Tx.
func (t *Tx) ListProjects(ctx context.Context, p core.ListProjectsParams) ([]core.Project, error) {
	after := uuid.Nil
	if p.AfterID != "" {
		var err error
		if after, err = uuid.Parse(p.AfterID); err != nil {
			return nil, fmt.Errorf("store: page token: %w", core.ErrInvalidArgument)
		}
	}
	rows, err := t.q.ListProjects(ctx, db.ListProjectsParams{
		AfterID: after, ShowDeleted: p.ShowDeleted, OwnerPrincipal: p.OwnerPrincipal, PageSize: int32(p.Limit),
	})
	if err != nil {
		return nil, mapErr(err, "list projects")
	}
	return toProjects(rows)
}

func toProjects(rows []db.Project) ([]core.Project, error) {
	out := make([]core.Project, 0, len(rows))
	for _, r := range rows {
		p, err := toProject(r)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// UpdateProject implements core.Tx.
func (t *Tx) UpdateProject(ctx context.Context, p *core.Project) error {
	id, err := parseID("project", p.ID)
	if err != nil {
		return err
	}
	limits, err := encodeLimits(p.Limits)
	if err != nil {
		return err
	}
	defaults, err := encodeDefaults(p.Defaults)
	if err != nil {
		return err
	}
	window, err := encodeMaintenance(p.MaintenanceWindow)
	if err != nil {
		return err
	}
	n, err := t.q.UpdateProject(ctx, db.UpdateProjectParams{
		Name: p.Name, HistoryRetentionSeconds: seconds(p.HistoryRetention), Limits: limits, Defaults: defaults,
		LogicalReplication: p.LogicalReplication, ProtectedChildPasswords: p.ProtectedChildPasswords,
		MaintenanceWindow: window, PreloadLibraries: p.PreloadLibraries, CronDatabaseName: p.CronDatabaseName,
		UpdatedAt: p.UpdatedAt, ID: id,
	})
	return affected(n, err, "update project %s", p.ID)
}

// SetMaintenanceScheduledFor implements core.Tx.
func (t *Tx) SetMaintenanceScheduledFor(ctx context.Context, projectID string, at *time.Time) error {
	id, err := parseID("project", projectID)
	if err != nil {
		return err
	}
	n, err := t.q.SetMaintenanceScheduledFor(ctx, db.SetMaintenanceScheduledForParams{ScheduledFor: at, ID: id})
	return affected(n, err, "set maintenance of project %s", projectID)
}

// SetProjectStorageUsed implements core.Tx.
func (t *Tx) SetProjectStorageUsed(ctx context.Context, projectID string, usedBytes int64) error {
	id, err := parseID("project", projectID)
	if err != nil {
		return nil
	}
	return mapErr(t.q.SetProjectStorageUsed(ctx, db.SetProjectStorageUsedParams{
		StorageUsedBytes: usedBytes,
		ID:               id,
	}), "set storage used of project %s", projectID)
}

// ListMaintenanceCandidates implements core.Tx.
func (t *Tx) ListMaintenanceCandidates(ctx context.Context, f core.MaintenanceFilter) ([]string, error) {
	ids, err := t.q.ListMaintenanceCandidates(ctx, db.ListMaintenanceCandidatesParams{
		MaxCu: float64(f.MaxCU), Image: f.Image, StartedBefore: &f.StartedBefore, Batch: int32(min(f.Limit, 1<<20)),
	})
	if err != nil {
		return nil, mapErr(err, "list maintenance candidates")
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out, nil
}

// ListLargeMaintenanceEndpoints implements core.Tx.
func (t *Tx) ListLargeMaintenanceEndpoints(ctx context.Context, f core.MaintenanceFilter) ([]core.Endpoint, error) {
	rows, err := t.q.ListLargeMaintenanceEndpoints(ctx, db.ListLargeMaintenanceEndpointsParams{
		MaxCu: float64(f.MaxCU), Image: f.Image, StartedBefore: &f.StartedBefore, Batch: int32(min(f.Limit, 1<<20)),
	})
	if err != nil {
		return nil, mapErr(err, "list large maintenance endpoints")
	}
	out := make([]core.Endpoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, toEndpoint(r))
	}
	return out, nil
}

// SoftDeleteProject implements core.Tx.
func (t *Tx) SoftDeleteProject(ctx context.Context, id string, at time.Time) error {
	uid, err := parseID("project", id)
	if err != nil {
		return err
	}
	n, err := t.q.SoftDeleteProject(ctx, db.SoftDeleteProjectParams{DeletedAt: &at, ID: uid})
	return affected(n, err, "delete project %s", id)
}

// RecoverProject implements core.Tx.
func (t *Tx) RecoverProject(ctx context.Context, id string, at time.Time) error {
	uid, err := parseID("project", id)
	if err != nil {
		return err
	}
	n, err := t.q.RecoverProject(ctx, db.RecoverProjectParams{UpdatedAt: at, ID: uid})
	return affected(n, err, "recover project %s", id)
}

// ListProjectsToPurge implements core.Tx.
func (t *Tx) ListProjectsToPurge(ctx context.Context, before time.Time, limit int) ([]core.Project, error) {
	rows, err := t.q.ListProjectsToPurge(ctx, db.ListProjectsToPurgeParams{Before: &before, Batch: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "list projects to purge")
	}
	return toProjects(rows)
}

// PurgeProject implements core.Tx. The project must be soft-deleted.
func (t *Tx) PurgeProject(ctx context.Context, id string, at time.Time) error {
	pid, err := parseID("project", id)
	if err != nil {
		return err
	}
	r, err := t.q.GetProjectForUpdate(ctx, pid)
	if err != nil {
		return mapErr(err, "project %s", id)
	}
	switch {
	case r.PurgedAt != nil:
		return nil
	case r.DeletedAt == nil:
		return fmt.Errorf("store: purge project %s: %w: it is not deleted", id, core.ErrFailedPrecondition)
	}
	steps := []func() error{
		func() error {
			_, err := t.q.MarkProjectTimelinesDeleted(ctx, db.MarkProjectTimelinesDeletedParams{ProjectID: pid, DeletedAt: &at})
			return err
		},
		func() error { return t.q.PurgeBranches(ctx, db.PurgeBranchesParams{ProjectID: pid, DeletedAt: &at}) },
		func() error { return t.q.PurgeEndpoints(ctx, db.PurgeEndpointsParams{ProjectID: pid, DeletedAt: &at}) },
		func() error { return t.q.PurgeDatabases(ctx, pid) },
		func() error { return t.q.PurgeRoles(ctx, pid) },
		func() error { return t.q.PurgeIPAllowRules(ctx, pid) },
		func() error { return t.q.PurgeSnapshots(ctx, db.PurgeSnapshotsParams{ProjectID: pid, DeletedAt: &at}) },
		func() error { return t.q.PurgeBackupSchedules(ctx, pid) },
		func() error { _, err := t.q.DeleteTelemetryExport(ctx, pid); return err },
		func() error { return t.q.DeleteTenantShards(ctx, r.TenantID) },
		func() error { return t.q.DeleteTenantSafekeepers(ctx, r.TenantID) },
		func() error {
			_, err := t.q.MarkProjectPurged(ctx, db.MarkProjectPurgedParams{ID: pid, PurgedAt: &at})
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return mapErr(err, "purge project %s", id)
		}
	}
	return nil
}

// CreateTimeline implements core.Tx.
func (t *Tx) CreateTimeline(ctx context.Context, tl *core.Timeline) error {
	pid, err := uuid.Parse(tl.ProjectID)
	if err != nil {
		return fmt.Errorf("store: project ID: %w", err)
	}
	snap, err := optID(tl.SourceSnapshotID)
	if err != nil {
		return err
	}
	arg := db.CreateTimelineParams{TimelineID: tl.ID.String(), ProjectID: pid, SourceSnapshotID: snap, CreatedAt: tl.CreatedAt}
	if !tl.AncestorTimelineID.IsZero() {
		anc, lsn := tl.AncestorTimelineID.String(), int64(tl.AncestorLsn)
		arg.AncestorTimelineID, arg.AncestorLsn = &anc, &lsn
	}
	return mapErr(t.q.CreateTimeline(ctx, arg), "create timeline %s", tl.ID)
}

// GetTimeline implements core.Tx.
func (t *Tx) GetTimeline(ctx context.Context, id pgident.TimelineID) (core.Timeline, error) {
	r, err := t.q.GetTimeline(ctx, id.String())
	if err != nil {
		return core.Timeline{}, mapErr(err, "timeline %s", id)
	}
	return toTimeline(r)
}

func toTimeline(r db.Timeline) (core.Timeline, error) {
	id, err := pgident.ParseTimelineID(r.TimelineID)
	if err != nil {
		return core.Timeline{}, fmt.Errorf("store: timeline %q: %w", r.TimelineID, err)
	}
	tl := core.Timeline{
		ID:        id,
		ProjectID: r.ProjectID.String(),
		State:     core.TimelineState(r.State),
		Archived:  r.Archived,
		CreatedAt: utc(r.CreatedAt),
		DeletedAt: utcPtr(r.DeletedAt),

		SourceSnapshotID: idString(r.SourceSnapshotID),
		DropSlotsPending: r.DropSlotsPending,
	}
	if r.AncestorTimelineID != nil {
		if tl.AncestorTimelineID, err = pgident.ParseTimelineID(*r.AncestorTimelineID); err != nil {
			return core.Timeline{}, fmt.Errorf("store: timeline %s: %w", id, err)
		}
	}
	if r.AncestorLsn != nil {
		tl.AncestorLsn = pgident.Lsn(*r.AncestorLsn)
	}
	return tl, nil
}

// MarkTimelineReady implements core.Tx.
func (t *Tx) MarkTimelineReady(ctx context.Context, id pgident.TimelineID, ancestorLsn pgident.Lsn) error {
	n, err := t.q.MarkTimelineReady(ctx, db.MarkTimelineReadyParams{
		TimelineID: id.String(), AncestorLsn: int64(ancestorLsn),
	})
	return affected(n, err, "timeline %s", id)
}

// MarkTimelineDeleted implements core.Tx. Marking a timeline that is
// already deleted changes nothing.
func (t *Tx) MarkTimelineDeleted(ctx context.Context, id pgident.TimelineID, at time.Time) error {
	_, err := t.q.MarkTimelineDeleted(ctx, db.MarkTimelineDeletedParams{TimelineID: id.String(), DeletedAt: &at})
	return mapErr(err, "delete timeline %s", id)
}

// SetTimelineArchived implements core.Tx.
func (t *Tx) SetTimelineArchived(ctx context.Context, id pgident.TimelineID, archived bool) error {
	n, err := t.q.SetTimelineArchived(ctx, db.SetTimelineArchivedParams{Archived: archived, TimelineID: id.String()})
	if err := affected(n, err, "timeline %s", id); err != nil {
		return err
	}
	return mapErr(t.q.SetCurrentBranchArchived(ctx, db.SetCurrentBranchArchivedParams{Archived: archived, TimelineID: id.String()}),
		"archive branch on timeline %s", id)
}

// IsRestoredTimeline implements core.Tx.
func (t *Tx) IsRestoredTimeline(ctx context.Context, id pgident.TimelineID) (bool, error) {
	ok, err := t.q.IsRestoredTimeline(ctx, id.String())
	return ok, mapErr(err, "timeline %s", id)
}

// DetachTimeline implements core.Tx.
func (t *Tx) DetachTimeline(ctx context.Context, id pgident.TimelineID) error {
	n, err := t.q.DetachTimeline(ctx, id.String())
	return affected(n, err, "timeline %s", id)
}

// SetTimelineDropSlotsPending implements core.Tx.
func (t *Tx) SetTimelineDropSlotsPending(ctx context.Context, id pgident.TimelineID, pending bool) error {
	n, err := t.q.SetTimelineDropSlotsPending(ctx, db.SetTimelineDropSlotsPendingParams{
		Pending: pending, TimelineID: id.String(),
	})
	return affected(n, err, "timeline %s", id)
}

func toBranch(r db.Branch) (core.Branch, error) {
	tl, err := pgident.ParseTimelineID(r.CurrentTimelineID)
	if err != nil {
		return core.Branch{}, fmt.Errorf("store: branch %s: %w", r.ID, err)
	}
	b := core.Branch{
		ID:                 r.ID.String(),
		ProjectID:          r.ProjectID.String(),
		Name:               r.Name,
		Kind:               core.BranchKind(r.Kind),
		ParentID:           idString(r.ParentID),
		CurrentTimelineID:  tl,
		Default:            r.IsDefault,
		Protected:          r.Protected,
		Archived:           r.Archived,
		ExpiresAt:          utcPtr(r.ExpiresAt),
		CreatedAt:          utc(r.CreatedAt),
		UpdatedAt:          utc(r.UpdatedAt),
		SnapshotRestoredAt: utcPtr(r.SnapshotRestoredAt),
	}
	if r.TtlSeconds != nil {
		b.TTL = fromSeconds(*r.TtlSeconds)
	}
	return b, nil
}

func ttlSeconds(b *core.Branch) *int64 {
	if b.ExpiresAt == nil {
		return nil
	}
	s := seconds(b.TTL)
	return &s
}

// CreateBranch implements core.Tx.
func (t *Tx) CreateBranch(ctx context.Context, b *core.Branch) error {
	id, err := uuid.Parse(b.ID)
	if err != nil {
		return fmt.Errorf("store: branch ID: %w", err)
	}
	pid, err := uuid.Parse(b.ProjectID)
	if err != nil {
		return fmt.Errorf("store: project ID: %w", err)
	}
	parent, err := optID(b.ParentID)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateBranch(ctx, db.CreateBranchParams{
		ID: id, ProjectID: pid, Name: b.Name, Kind: string(b.Kind), ParentID: parent,
		CurrentTimelineID: b.CurrentTimelineID.String(), IsDefault: b.Default, Protected: b.Protected,
		ExpiresAt: b.ExpiresAt, TtlSeconds: ttlSeconds(b), CreatedAt: b.CreatedAt,
		SnapshotRestoredAt: b.SnapshotRestoredAt,
	}), "create branch %q", b.Name)
}

// GetBranch implements core.Tx.
func (t *Tx) GetBranch(ctx context.Context, id string) (core.Branch, error) {
	uid, err := parseID("branch", id)
	if err != nil {
		return core.Branch{}, err
	}
	r, err := t.q.GetBranch(ctx, uid)
	if err != nil {
		return core.Branch{}, mapErr(err, "branch %s", id)
	}
	return toBranch(r)
}

// GetBranchWithDeleted implements core.Tx.
func (t *Tx) GetBranchWithDeleted(ctx context.Context, id string) (core.Branch, bool, error) {
	uid, err := parseID("branch", id)
	if err != nil {
		return core.Branch{}, false, err
	}
	r, err := t.q.GetBranchWithDeleted(ctx, uid)
	if err != nil {
		return core.Branch{}, false, mapErr(err, "branch %s", id)
	}
	b, err := toBranch(r)
	return b, r.DeletedAt != nil, err
}

// ListBranches implements core.Tx.
func (t *Tx) ListBranches(ctx context.Context, projectID string) ([]core.Branch, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListBranches(ctx, pid)
	if err != nil {
		return nil, mapErr(err, "list branches")
	}
	out := make([]core.Branch, 0, len(rows))
	for _, r := range rows {
		b, err := toBranch(r)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// CountBranches implements core.Tx.
func (t *Tx) CountBranches(ctx context.Context, projectID string) (core.BranchCounts, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return core.BranchCounts{}, err
	}
	r, err := t.q.CountBranches(ctx, pid)
	if err != nil {
		return core.BranchCounts{}, mapErr(err, "count branches")
	}
	return core.BranchCounts{Total: int(r.Total), Unarchived: int(r.Unarchived), Roots: int(r.Roots)}, nil
}

// HasChildBranches implements core.Tx.
func (t *Tx) HasChildBranches(ctx context.Context, id string) (bool, error) {
	uid, err := parseID("branch", id)
	if err != nil {
		return false, err
	}
	ok, err := t.q.HasChildBranches(ctx, uid)
	return ok, mapErr(err, "children of branch %s", id)
}

// ListExpiredBranches implements core.Tx.
func (t *Tx) ListExpiredBranches(ctx context.Context, now time.Time, limit int) ([]core.Branch, error) {
	rows, err := t.q.ListExpiredBranches(ctx, db.ListExpiredBranchesParams{Now: &now, Batch: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "list expired branches")
	}
	out := make([]core.Branch, 0, len(rows))
	for _, r := range rows {
		b, err := toBranch(r)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// ListArchivableBranches implements core.Tx.
func (t *Tx) ListArchivableBranches(ctx context.Context, f core.ArchivableFilter) ([]core.Branch, error) {
	arg := db.ListArchivableBranchesParams{CreatedBefore: f.CreatedBefore, IdleSince: f.IdleSince, Batch: int32(min(f.Limit, 1<<20))}
	if f.BranchID != "" {
		id, err := parseID("branch", f.BranchID)
		if err != nil {
			return nil, err
		}
		arg.BranchID = &id
	}
	rows, err := t.q.ListArchivableBranches(ctx, arg)
	if err != nil {
		return nil, mapErr(err, "list archivable branches")
	}
	out := make([]core.Branch, 0, len(rows))
	for _, r := range rows {
		b, err := toBranch(r)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// ListProjectArchivableBranches implements core.Tx.
func (t *Tx) ListProjectArchivableBranches(ctx context.Context, projectID string, limit int) ([]core.Branch, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListProjectArchivableBranches(ctx, db.ListProjectArchivableBranchesParams{
		ProjectID: pid, Batch: int32(min(limit, 1<<20)),
	})
	if err != nil {
		return nil, mapErr(err, "list project archivable branches %s", projectID)
	}
	out := make([]core.Branch, 0, len(rows))
	for _, r := range rows {
		b, err := toBranch(r)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// UpdateBranch implements core.Tx.
func (t *Tx) UpdateBranch(ctx context.Context, b *core.Branch) error {
	id, err := parseID("branch", b.ID)
	if err != nil {
		return err
	}
	n, err := t.q.UpdateBranch(ctx, db.UpdateBranchParams{
		Name: b.Name, Protected: b.Protected, ExpiresAt: b.ExpiresAt, TtlSeconds: ttlSeconds(b),
		UpdatedAt: b.UpdatedAt, ID: id,
	})
	return affected(n, err, "update branch %s", b.ID)
}

// SwapBranchTimeline implements core.Tx.
func (t *Tx) SwapBranchTimeline(ctx context.Context, b *core.Branch, oldTimeline pgident.TimelineID) error {
	id, err := parseID("branch", b.ID)
	if err != nil {
		return err
	}
	parent, err := optID(b.ParentID)
	if err != nil {
		return err
	}
	n, err := t.q.SwapBranchTimeline(ctx, db.SwapBranchTimelineParams{
		NewTimelineID: b.CurrentTimelineID.String(), ParentID: parent, ExpiresAt: b.ExpiresAt,
		UpdatedAt: b.UpdatedAt, ID: id, OldTimelineID: oldTimeline.String(),
		SnapshotRestoredAt: b.SnapshotRestoredAt,
	})
	return affected(n, err, "swap branch %s from timeline %s", b.ID, oldTimeline)
}

// MoveChildBranches implements core.Tx.
func (t *Tx) MoveChildBranches(ctx context.Context, fromID, toID string, at time.Time) error {
	from, err := parseID("branch", fromID)
	if err != nil {
		return err
	}
	to, err := parseID("branch", toID)
	if err != nil {
		return err
	}
	_, err = t.q.MoveChildBranches(ctx, db.MoveChildBranchesParams{ToID: &to, UpdatedAt: at, FromID: &from})
	return mapErr(err, "move children of branch %s", fromID)
}

// CreateBranchRestore implements core.Tx.
func (t *Tx) CreateBranchRestore(ctx context.Context, r *core.BranchRestore) error {
	var ids [3]uuid.UUID
	for i, s := range []string{r.OperationID, r.ProjectID, r.BranchID} {
		id, err := uuid.Parse(s)
		if err != nil {
			return fmt.Errorf("store: branch restore: ID %q: %w", s, err)
		}
		ids[i] = id
	}
	var opt [3]*uuid.UUID
	for i, s := range []string{r.SourceBranchID, r.SourceSnapshotID, r.BackupBranchID} {
		id, err := optID(s)
		if err != nil {
			return err
		}
		opt[i] = id
	}
	return mapErr(t.q.CreateBranchRestore(ctx, db.CreateBranchRestoreParams{
		OperationID: ids[0], ProjectID: ids[1], BranchID: ids[2],
		SourceBranchID: opt[0], SourceSnapshotID: opt[1],
		OldTimelineID: r.OldTimelineID.String(), NewTimelineID: r.NewTimelineID.String(),
		BackupBranchID: opt[2], BackupBranchName: optString(r.BackupBranchName), CreatedAt: r.CreatedAt,
	}), "create restore of branch %s", r.BranchID)
}

// GetBranchRestore implements core.Tx.
func (t *Tx) GetBranchRestore(ctx context.Context, operationID string) (core.BranchRestore, error) {
	id, err := parseID("operation", operationID)
	if err != nil {
		return core.BranchRestore{}, err
	}
	r, err := t.q.GetBranchRestore(ctx, id)
	if err != nil {
		return core.BranchRestore{}, mapErr(err, "restore of operation %s", operationID)
	}
	out := core.BranchRestore{
		OperationID: r.OperationID.String(), ProjectID: r.ProjectID.String(), BranchID: r.BranchID.String(),
		SourceBranchID: idString(r.SourceBranchID), SourceSnapshotID: idString(r.SourceSnapshotID),
		BackupBranchID:   idString(r.BackupBranchID),
		BackupBranchName: derefString(r.BackupBranchName), CreatedAt: utc(r.CreatedAt),
	}
	if out.OldTimelineID, err = pgident.ParseTimelineID(r.OldTimelineID); err != nil {
		return core.BranchRestore{}, fmt.Errorf("store: restore %s: %w", operationID, err)
	}
	if out.NewTimelineID, err = pgident.ParseTimelineID(r.NewTimelineID); err != nil {
		return core.BranchRestore{}, fmt.Errorf("store: restore %s: %w", operationID, err)
	}
	return out, nil
}

// ListBranchOrphanedTimelines implements core.Tx.
func (t *Tx) ListBranchOrphanedTimelines(ctx context.Context, branchID string) ([]core.Timeline, error) {
	id, err := parseID("branch", branchID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListBranchOrphanedTimelines(ctx, id)
	if err != nil {
		return nil, mapErr(err, "orphaned timelines of branch %s", branchID)
	}
	out := make([]core.Timeline, 0, len(rows))
	for _, r := range rows {
		tl, err := toTimeline(r)
		if err != nil {
			return nil, err
		}
		out = append(out, tl)
	}
	return out, nil
}

// ListOrphanedTimelines implements core.Tx.
func (t *Tx) ListOrphanedTimelines(ctx context.Context, before time.Time, limit int) ([]core.OrphanedTimeline, error) {
	rows, err := t.q.ListOrphanedTimelines(ctx, db.ListOrphanedTimelinesParams{Before: before, Batch: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "orphaned timelines")
	}
	out := make([]core.OrphanedTimeline, 0, len(rows))
	for _, r := range rows {
		tl, err := toTimeline(r.Timeline)
		if err != nil {
			return nil, err
		}
		out = append(out, core.OrphanedTimeline{Timeline: tl, BranchID: r.BranchID.String()})
	}
	return out, nil
}

// SoftDeleteBranch implements core.Tx.
func (t *Tx) SoftDeleteBranch(ctx context.Context, id string, at time.Time) error {
	uid, err := parseID("branch", id)
	if err != nil {
		return err
	}
	n, err := t.q.SoftDeleteBranch(ctx, db.SoftDeleteBranchParams{DeletedAt: &at, ID: uid})
	return affected(n, err, "delete branch %s", id)
}

// CopyBranchAccess implements core.Tx. Roles go first: databases reference
// their owner role.
func (t *Tx) CopyBranchAccess(ctx context.Context, parentID, childID string, at time.Time) error {
	parent, err := parseID("branch", parentID)
	if err != nil {
		return err
	}
	child, err := parseID("branch", childID)
	if err != nil {
		return err
	}
	if err := t.q.CopyRoles(ctx, db.CopyRolesParams{ChildID: child, Now: at, ParentID: parent}); err != nil {
		return mapErr(err, "copy roles to branch %s", childID)
	}
	return mapErr(t.q.CopyDatabases(ctx, db.CopyDatabasesParams{ChildID: child, Now: at, ParentID: parent}),
		"copy databases to branch %s", childID)
}

func toEndpoint(r db.Endpoint) core.Endpoint {
	e := core.Endpoint{
		ID:                    r.ID,
		ProjectID:             r.ProjectID.String(),
		BranchID:              r.BranchID.String(),
		Type:                  core.EndpointType(r.Type),
		Bounds:                computeplan.Bounds{Min: computeplan.CU(r.MinCu), Max: computeplan.CU(r.MaxCu)},
		SuspendTimeoutSeconds: r.SuspendTimeoutSeconds,
		State:                 core.ComputeState(r.State),
		Generation:            uint64(r.Generation),
		ComputeID:             derefString(r.ComputeID),
		ImageVersion:          derefString(r.ImageVersion),
		CreatedAt:             utc(r.CreatedAt),
		UpdatedAt:             utc(r.UpdatedAt),
		PgSettings:            decodePgSettings(r.PgSettings),
	}
	if r.LastStartedAt != nil {
		e.LastStartedAt = utc(*r.LastStartedAt)
	}
	return e
}

// encodePgSettings is the jsonb of an endpoint's pg_settings, {} for none.
func encodePgSettings(m map[string]string) ([]byte, error) {
	if len(m) == 0 {
		return []byte(`{}`), nil
	}
	return json.Marshal(m)
}

// decodePgSettings reads the jsonb back; {} is nil. The column only ever
// holds what encodePgSettings wrote, so a value that does not decode is
// dropped rather than failing every read of the endpoint.
func decodePgSettings(b []byte) map[string]string {
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil || len(m) == 0 {
		return nil
	}
	return m
}

// CreateEndpoint implements core.Tx. The endpoint starts in the init state
// with generation 0.
func (t *Tx) CreateEndpoint(ctx context.Context, e *core.Endpoint) error {
	settings, err := encodePgSettings(e.PgSettings)
	if err != nil {
		return fmt.Errorf("store: endpoint %s pg_settings: %w", e.ID, err)
	}
	pid, err := uuid.Parse(e.ProjectID)
	if err != nil {
		return fmt.Errorf("store: project ID: %w", err)
	}
	bid, err := uuid.Parse(e.BranchID)
	if err != nil {
		return fmt.Errorf("store: branch ID: %w", err)
	}
	return mapErr(t.q.CreateEndpoint(ctx, db.CreateEndpointParams{
		ID: e.ID, ProjectID: pid, BranchID: bid, Type: string(e.Type),
		MinCu: float64(e.Bounds.Min), MaxCu: float64(e.Bounds.Max), SuspendTimeoutSeconds: e.SuspendTimeoutSeconds,
		PgSettings: settings, CreatedAt: e.CreatedAt,
	}), "create endpoint %s", e.ID)
}

// GetEndpoint implements core.Tx.
func (t *Tx) GetEndpoint(ctx context.Context, id string) (core.Endpoint, error) {
	r, err := t.q.GetEndpoint(ctx, id)
	if err != nil {
		return core.Endpoint{}, mapErr(err, "endpoint %s", id)
	}
	return toEndpoint(r), nil
}

// ListEndpoints implements core.Tx.
func (t *Tx) ListEndpoints(ctx context.Context, projectID, branchID string) ([]core.Endpoint, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	var bid *uuid.UUID
	if branchID != "" {
		id, err := parseID("branch", branchID)
		if err != nil {
			return nil, err
		}
		bid = &id
	}
	rows, err := t.q.ListEndpoints(ctx, db.ListEndpointsParams{ProjectID: pid, BranchID: bid})
	if err != nil {
		return nil, mapErr(err, "list endpoints")
	}
	out := make([]core.Endpoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, toEndpoint(r))
	}
	return out, nil
}

// UpdateEndpointSettings implements core.Tx.
func (t *Tx) UpdateEndpointSettings(ctx context.Context, e *core.Endpoint) error {
	settings, err := encodePgSettings(e.PgSettings)
	if err != nil {
		return fmt.Errorf("store: endpoint %s pg_settings: %w", e.ID, err)
	}
	n, err := t.q.UpdateEndpointSettings(ctx, db.UpdateEndpointSettingsParams{
		MinCu: float64(e.Bounds.Min), MaxCu: float64(e.Bounds.Max), SuspendTimeoutSeconds: e.SuspendTimeoutSeconds,
		PgSettings: settings, UpdatedAt: e.UpdatedAt, ID: e.ID,
	})
	return affected(n, err, "update endpoint %s", e.ID)
}

// SoftDeleteEndpoint implements core.Tx.
func (t *Tx) SoftDeleteEndpoint(ctx context.Context, id string, at time.Time) error {
	n, err := t.q.SoftDeleteEndpoint(ctx, db.SoftDeleteEndpointParams{DeletedAt: &at, ID: id})
	return affected(n, err, "delete endpoint %s", id)
}

// GetEndpointByComputeID implements core.Tx. A soft-deleted endpoint is
// reported as ErrNotFound.
func (t *Tx) GetEndpointByComputeID(ctx context.Context, computeID string) (core.Endpoint, error) {
	if computeID == "" {
		return core.Endpoint{}, fmt.Errorf("store: empty compute ID: %w", core.ErrNotFound)
	}
	r, err := t.q.GetEndpointByComputeID(ctx, &computeID)
	if err != nil {
		return core.Endpoint{}, mapErr(err, "endpoint of compute %s", computeID)
	}
	if r.DeletedAt != nil {
		return core.Endpoint{}, fmt.Errorf("store: endpoint of compute %s: %w", computeID, core.ErrNotFound)
	}
	return toEndpoint(r), nil
}

// TransitionEndpoint implements core.Tx.
func (t *Tx) TransitionEndpoint(ctx context.Context, e *core.Endpoint, from uint64) (bool, error) {
	var started *time.Time
	if !e.LastStartedAt.IsZero() {
		started = &e.LastStartedAt
	}
	row, err := t.q.TransitionEndpoint(ctx, db.TransitionEndpointParams{
		State: string(e.State), ComputeID: optString(e.ComputeID), ImageVersion: optString(e.ImageVersion), LastStartedAt: started,
		UpdatedAt: e.UpdatedAt, ID: e.ID, Generation: int64(from),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, mapErr(err, "transition endpoint %s", e.ID)
	}
	old := ""
	if row.OldComputeID != nil {
		old = *row.OldComputeID
	}
	if err := t.logComputeEvents(ctx, e, row, old); err != nil {
		return false, err
	}
	return true, nil
}

// Compute event kinds (compute_events.kind).
const (
	computeEventStart   = "start"
	computeEventSuspend = "suspend"
)

// logComputeEvents records what a transition did to the compute: a compute
// ID given up is "suspend", a new one "start" at the endpoint's minimum CU
// (woken computes start at min_cu, architecture §4.4). A failed compute
// keeps its ID, so it is suspended only once the reaper takes it to idle
// or a wake-up replaces it.
func (t *Tx) logComputeEvents(ctx context.Context, e *core.Endpoint, row db.TransitionEndpointRow, old string) error {
	add := func(kind, computeID string, cu *float64) error {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		return mapErr(t.q.InsertComputeEvent(ctx, db.InsertComputeEventParams{
			ID: id, ProjectID: row.ProjectID, BranchID: row.BranchID, EndpointID: e.ID,
			ComputeID: computeID, Kind: kind, Cu: cu, At: e.UpdatedAt,
		}), "log %s of compute %s", kind, computeID)
	}
	if old != "" && old != e.ComputeID {
		if err := add(computeEventSuspend, old, nil); err != nil {
			return err
		}
	}
	if e.ComputeID != "" && e.ComputeID != old {
		cu := row.MinCu
		return add(computeEventStart, e.ComputeID, &cu)
	}
	return nil
}

// ListEndpointsByState implements core.Tx.
func (t *Tx) ListEndpointsByState(ctx context.Context, states []core.ComputeState, limit int) ([]core.Endpoint, error) {
	ss := make([]string, len(states))
	for i, st := range states {
		ss[i] = string(st)
	}
	rows, err := t.q.ListEndpointsByState(ctx, db.ListEndpointsByStateParams{States: ss, MaxRows: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "list endpoints by state")
	}
	out := make([]core.Endpoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, toEndpoint(r))
	}
	return out, nil
}

// CountActiveComputes implements core.Tx.
func (t *Tx) CountActiveComputes(ctx context.Context, projectID string) (int, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return 0, err
	}
	n, err := t.q.CountActiveComputes(ctx, pid)
	if err != nil {
		return 0, mapErr(err, "count active computes of project %s", projectID)
	}
	return int(n), nil
}

// ListRoles implements core.Tx.
func (t *Tx) ListRoles(ctx context.Context, branchID string) ([]core.Role, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListRoles(ctx, bid)
	if err != nil {
		return nil, mapErr(err, "list roles of branch %s", branchID)
	}
	out := make([]core.Role, 0, len(rows))
	for _, r := range rows {
		out = append(out, toRole(r))
	}
	return out, nil
}

func toRole(r db.Role) core.Role {
	return core.Role{Name: r.Name, SCRAMVerifier: r.ScramVerifier, CreatedAt: utc(r.CreatedAt), UpdatedAt: utc(r.UpdatedAt)}
}

// GetRole implements core.Tx.
func (t *Tx) GetRole(ctx context.Context, branchID, name string) (core.Role, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return core.Role{}, err
	}
	r, err := t.q.GetRole(ctx, db.GetRoleParams{BranchID: bid, Name: name})
	if err != nil {
		return core.Role{}, mapErr(err, "role %q of branch %s", name, branchID)
	}
	return toRole(r), nil
}

// CountRoles implements core.Tx.
func (t *Tx) CountRoles(ctx context.Context, branchID string) (int, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return 0, err
	}
	n, err := t.q.CountRoles(ctx, bid)
	if err != nil {
		return 0, mapErr(err, "count roles of branch %s", branchID)
	}
	return int(n), nil
}

// PutRole implements core.Tx.
func (t *Tx) PutRole(ctx context.Context, branchID, name, verifier string, at time.Time) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	return mapErr(t.q.UpsertRole(ctx, db.UpsertRoleParams{BranchID: bid, Name: name, ScramVerifier: verifier, Now: at}),
		"put role %q of branch %s", name, branchID)
}

// DeleteRole implements core.Tx.
func (t *Tx) DeleteRole(ctx context.Context, branchID, name string, at time.Time) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	n, err := t.q.SoftDeleteRole(ctx, db.SoftDeleteRoleParams{DeletedAt: &at, BranchID: bid, Name: name})
	return affected(n, err, "delete role %q of branch %s", name, branchID)
}

// ListDeletedRoles implements core.Tx.
func (t *Tx) ListDeletedRoles(ctx context.Context, branchID string) ([]string, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return nil, err
	}
	names, err := t.q.ListDeletedRoles(ctx, bid)
	return names, mapErr(err, "list deleted roles of branch %s", branchID)
}

// ListDatabases implements core.Tx.
func (t *Tx) ListDatabases(ctx context.Context, branchID string) ([]core.Database, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListDatabases(ctx, bid)
	if err != nil {
		return nil, mapErr(err, "list databases of branch %s", branchID)
	}
	out := make([]core.Database, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDatabase(r))
	}
	return out, nil
}

func toDatabase(r db.Database) core.Database {
	return core.Database{Name: r.Name, Owner: r.OwnerName, CreatedAt: utc(r.CreatedAt)}
}

// GetDatabase implements core.Tx.
func (t *Tx) GetDatabase(ctx context.Context, branchID, name string) (core.Database, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return core.Database{}, err
	}
	r, err := t.q.GetDatabase(ctx, db.GetDatabaseParams{BranchID: bid, Name: name})
	if err != nil {
		return core.Database{}, mapErr(err, "database %q of branch %s", name, branchID)
	}
	return toDatabase(r), nil
}

// CreateDatabase implements core.Tx.
func (t *Tx) CreateDatabase(ctx context.Context, branchID string, d *core.Database) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	n, err := t.q.UpsertDatabase(ctx, db.UpsertDatabaseParams{BranchID: bid, Name: d.Name, OwnerName: d.Owner, Now: d.CreatedAt})
	if err != nil {
		return mapErr(err, "create database %q of branch %s", d.Name, branchID)
	}
	if n == 0 {
		return fmt.Errorf("store: database %q of branch %s: %w", d.Name, branchID, core.ErrAlreadyExists)
	}
	return nil
}

// DeleteDatabase implements core.Tx.
func (t *Tx) DeleteDatabase(ctx context.Context, branchID, name string, at time.Time) error {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return err
	}
	n, err := t.q.SoftDeleteDatabase(ctx, db.SoftDeleteDatabaseParams{DeletedAt: &at, BranchID: bid, Name: name})
	return affected(n, err, "delete database %q of branch %s", name, branchID)
}

// ListDeletedDatabases implements core.Tx.
func (t *Tx) ListDeletedDatabases(ctx context.Context, branchID string) ([]string, error) {
	bid, err := parseID("branch", branchID)
	if err != nil {
		return nil, err
	}
	names, err := t.q.ListDeletedDatabases(ctx, bid)
	return names, mapErr(err, "list deleted databases of branch %s", branchID)
}

// ListIPAllowRules implements core.Tx.
func (t *Tx) ListIPAllowRules(ctx context.Context, projectID string) ([]core.IPAllowRule, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListIPAllowRules(ctx, pid)
	if err != nil {
		return nil, mapErr(err, "list IP allow rules of project %s", projectID)
	}
	out := make([]core.IPAllowRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, core.IPAllowRule{Pattern: r.Pattern, ProtectedBranchesOnly: r.ProtectedBranchesOnly})
	}
	return out, nil
}

// ReplaceIPAllowRules implements core.Tx.
func (t *Tx) ReplaceIPAllowRules(ctx context.Context, projectID string, rules []core.IPAllowRule, at time.Time) error {
	pid, err := parseID("project", projectID)
	if err != nil {
		return err
	}
	if err := t.q.DeleteIPAllowRules(ctx, pid); err != nil {
		return mapErr(err, "clear IP allow rules of project %s", projectID)
	}
	for _, r := range rules {
		err := t.q.InsertIPAllowRule(ctx, db.InsertIPAllowRuleParams{
			ProjectID: pid, Pattern: r.Pattern, ProtectedBranchesOnly: r.ProtectedBranchesOnly, Now: at,
		})
		if err != nil {
			return mapErr(err, "insert IP allow rule %q of project %s", r.Pattern, projectID)
		}
	}
	return nil
}

func toOperation(r db.Operation) core.Operation {
	return core.Operation{
		ID:         r.ID.String(),
		ProjectID:  r.ProjectID.String(),
		BranchID:   idString(r.BranchID),
		EndpointID: derefString(r.EndpointID),
		Action:     core.OperationAction(r.Action),
		Status:     core.OperationStatus(r.Status),
		Error:      r.Error,
		DependsOn:  idString(r.DependsOn),
		CreatedAt:  utc(r.CreatedAt),
		UpdatedAt:  utc(r.UpdatedAt),
	}
}

func toOperations(rows []db.Operation) []core.Operation {
	out := make([]core.Operation, len(rows))
	for i, r := range rows {
		out[i] = toOperation(r)
	}
	return out
}

// CreateOperation implements core.Tx. The row starts in scheduling.
func (t *Tx) CreateOperation(ctx context.Context, op *core.Operation) error {
	if op.Status != core.OperationScheduling {
		return fmt.Errorf("store: new operation %s in status %s", op.ID, op.Status)
	}
	id, err := uuid.Parse(op.ID)
	if err != nil {
		return fmt.Errorf("store: operation ID: %w", err)
	}
	pid, err := uuid.Parse(op.ProjectID)
	if err != nil {
		return fmt.Errorf("store: project ID: %w", err)
	}
	bid, err := optID(op.BranchID)
	if err != nil {
		return err
	}
	dep, err := optID(op.DependsOn)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateOperation(ctx, db.CreateOperationParams{
		ID: id, ProjectID: pid, BranchID: bid, EndpointID: optString(op.EndpointID),
		Action: string(op.Action), DependsOn: dep, CreatedAt: op.CreatedAt,
	}), "create operation %s", op.ID)
}

// GetOperation implements core.Tx.
func (t *Tx) GetOperation(ctx context.Context, projectID, id string) (core.Operation, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return core.Operation{}, err
	}
	oid, err := parseID("operation", id)
	if err != nil {
		return core.Operation{}, err
	}
	r, err := t.q.GetOperation(ctx, db.GetOperationParams{ProjectID: pid, ID: oid})
	if err != nil {
		return core.Operation{}, mapErr(err, "operation %s", id)
	}
	return toOperation(r), nil
}

// ListOperations implements core.Tx.
func (t *Tx) ListOperations(ctx context.Context, projectID, beforeID string, limit int) ([]core.Operation, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	before := uuid.Max
	if beforeID != "" {
		if before, err = uuid.Parse(beforeID); err != nil {
			return nil, fmt.Errorf("store: page token: %w", core.ErrInvalidArgument)
		}
	}
	rows, err := t.q.ListOperations(ctx, db.ListOperationsParams{ProjectID: pid, BeforeID: before, PageSize: int32(limit)})
	if err != nil {
		return nil, mapErr(err, "list operations")
	}
	return toOperations(rows), nil
}

// ListUnfinishedOperations implements core.Tx.
func (t *Tx) ListUnfinishedOperations(ctx context.Context, projectID string) ([]core.Operation, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return nil, err
	}
	rows, err := t.q.ListUnfinishedOperations(ctx, pid)
	if err != nil {
		return nil, mapErr(err, "list unfinished operations")
	}
	return toOperations(rows), nil
}

// ListStaleOperations implements core.Tx.
func (t *Tx) ListStaleOperations(ctx context.Context, before time.Time, limit int) ([]core.Operation, error) {
	rows, err := t.q.ListStaleOperations(ctx, db.ListStaleOperationsParams{Before: before, MaxRows: int32(min(limit, 1<<20))})
	if err != nil {
		return nil, mapErr(err, "list stale operations")
	}
	return toOperations(rows), nil
}

// UpdateOperationStatus implements core.Tx.
func (t *Tx) UpdateOperationStatus(ctx context.Context, op *core.Operation, from core.OperationStatus) (bool, error) {
	if from != op.Status && !from.CanTransition(op.Status) {
		return false, fmt.Errorf("store: operation %s: cannot go from %s to %s", op.ID, from, op.Status)
	}
	id, err := parseID("operation", op.ID)
	if err != nil {
		return false, err
	}
	n, err := t.q.UpdateOperationStatus(ctx, db.UpdateOperationStatusParams{
		ID: id, FromStatus: string(from), Status: string(op.Status), Error: op.Error, UpdatedAt: op.UpdatedAt,
	})
	if err != nil {
		return false, mapErr(err, "update operation %s", op.ID)
	}
	return n == 1, nil
}

// HasEarlierUnfinishedOperation implements core.Tx.
func (t *Tx) HasEarlierUnfinishedOperation(ctx context.Context, op *core.Operation) (bool, error) {
	pid, err := parseID("project", op.ProjectID)
	if err != nil {
		return false, err
	}
	id, err := parseID("operation", op.ID)
	if err != nil {
		return false, err
	}
	bid, err := optID(op.BranchID)
	if err != nil {
		return false, err
	}
	ok, err := t.q.HasEarlierUnfinishedOperation(ctx, db.HasEarlierUnfinishedOperationParams{ProjectID: pid, ID: id, BranchID: bid})
	if err != nil {
		return false, mapErr(err, "earlier operations of %s", op.ID)
	}
	return ok, nil
}

// GetIdempotencyRecord implements core.Tx.
func (t *Tx) GetIdempotencyRecord(ctx context.Context, principal, key string, now time.Time) (core.IdempotencyRecord, error) {
	r, err := t.q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{Principal: principal, Key: key, Now: now})
	if err != nil {
		return core.IdempotencyRecord{}, mapErr(err, "idempotency key %q", key)
	}
	return core.IdempotencyRecord{
		Principal: r.Principal, Key: r.Key, RequestHash: r.RequestHash, Response: r.Response,
		CreatedAt: utc(r.CreatedAt), ExpiresAt: utc(r.ExpiresAt),
	}, nil
}

// PutIdempotencyRecord implements core.Tx.
func (t *Tx) PutIdempotencyRecord(ctx context.Context, r *core.IdempotencyRecord) (bool, error) {
	n, err := t.q.PutIdempotencyKey(ctx, db.PutIdempotencyKeyParams{
		Principal: r.Principal, Key: r.Key, RequestHash: r.RequestHash, Response: r.Response,
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
	})
	if err != nil {
		return false, mapErr(err, "store idempotency key %q", r.Key)
	}
	return n == 1, nil
}
