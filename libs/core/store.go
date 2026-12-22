package core

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/pgident"
)

// ErrNotFound is returned by Store when a resource does not exist (or is
// soft-deleted, where the method says so). The API layer maps it to
// NOT_FOUND.
var ErrNotFound = errors.New("not found")

// ErrFailedPrecondition means the request is valid but the resources are
// not in a state that allows it, for example deleting a role that still
// owns a database. The API layer maps it to FAILED_PRECONDITION.
var ErrFailedPrecondition = errors.New("failed precondition")

// ErrAlreadyExists is returned by Store when a write violates a uniqueness
// rule: a branch name taken in the project, a second default branch, or a
// second read_write endpoint on a branch. The API layer maps it to
// ALREADY_EXISTS.
var ErrAlreadyExists = errors.New("already exists")

// ErrPermissionDenied means the authenticated caller is not allowed to
// access the requested resource. The API layer maps it to PERMISSION_DENIED.
var ErrPermissionDenied = errors.New("permission denied")

// Store is the metadata store port. All access goes through a transaction:
// a business write, the Operations it triggers, the jobs that execute them
// (see Jobs) and the idempotency record commit or roll back together
// (architecture §1.3 rules 6 and 7).
type Store interface {
	// InTx runs fn in a read-write transaction and commits if fn returns
	// nil. tx is valid only while fn runs.
	InTx(ctx context.Context, fn func(tx Tx) error) error
	// ReadTx runs fn in a read-only transaction.
	ReadTx(ctx context.Context, fn func(tx Tx) error) error
}

// Tx is one transaction of the metadata store. Methods that read a single
// resource return ErrNotFound when it does not exist. IDs are UUIDv7
// strings, except endpoint IDs ("ep-…").
type Tx interface {
	// CreateProject inserts p.
	CreateProject(ctx context.Context, p *Project) error
	// GetProject returns a project, including a soft-deleted one.
	GetProject(ctx context.Context, id string) (Project, error)
	// GetProjectByTenant returns the project of a tenant, including a
	// soft-deleted one.
	GetProjectByTenant(ctx context.Context, tenant pgident.TenantID) (Project, error)
	// LockProject is GetProject plus a row lock held until the transaction
	// ends. Every mutation of a project's resources takes it first, which
	// serializes the Operation conflict check per project.
	LockProject(ctx context.Context, id string) (Project, error)
	// ListProjects pages through projects in ID order.
	ListProjects(ctx context.Context, p ListProjectsParams) ([]Project, error)
	// UpdateProject writes the mutable fields of a live project: Name,
	// HistoryRetention, Limits, Defaults, LogicalReplication (only ever
	// on), ProtectedChildPasswords, MaintenanceWindow and UpdatedAt.
	UpdateProject(ctx context.Context, p *Project) error
	// SetMaintenanceScheduledFor sets or, with nil, clears a live
	// project's MaintenanceScheduledFor. It leaves UpdatedAt alone.
	SetMaintenanceScheduledFor(ctx context.Context, projectID string, at *time.Time) error
	// SetProjectStorageUsed records the latest metered storage total
	// (bytes) for projectID. Missing projects are ignored (no error).
	SetProjectStorageUsed(ctx context.Context, projectID string, usedBytes int64) error
	// ListMaintenanceCandidates returns the IDs of up to f.Limit live
	// projects, in ID order, that have maintenance scheduled or a live
	// active endpoint of at most f.MaxCU whose ImageVersion differs from
	// f.Image and whose compute started at or before f.StartedBefore.
	ListMaintenanceCandidates(ctx context.Context, f MaintenanceFilter) ([]string, error)
	// ListLargeMaintenanceEndpoints returns up to f.Limit live active
	// endpoints above f.MaxCU on an older image that need per-compute notices.
	ListLargeMaintenanceEndpoints(ctx context.Context, f MaintenanceFilter) ([]Endpoint, error)
	// SoftDeleteProject sets deleted_at on a live project.
	SoftDeleteProject(ctx context.Context, id string, at time.Time) error
	// RecoverProject clears deleted_at on a soft-deleted project that is
	// not purged; anything else returns ErrNotFound. Soft deletion touches
	// only the project row, so its branches, endpoints, roles, databases
	// and allowlist come back as they were.
	RecoverProject(ctx context.Context, id string, at time.Time) error
	// ListProjectsToPurge returns up to limit soft-deleted projects not
	// purged yet whose deleted_at is before before, oldest first.
	ListProjectsToPurge(ctx context.Context, before time.Time, limit int) ([]Project, error)
	// PurgeProject records that a soft-deleted project's tenant is gone
	// from storage: it sets purged_at (once), marks every timeline, branch
	// and endpoint of the project deleted, and deletes its roles,
	// databases and IP allowlist, so no credential outlives the tenant.
	// The project, branch, endpoint and timeline rows stay as tombstones;
	// Operations and compute events stay as the audit log and metering
	// history. It also forgets where the tenant's shards were attached and
	// its timelines' safekeepers.
	// Purging again changes nothing.
	PurgeProject(ctx context.Context, id string, at time.Time) error

	// GetTenantShards returns where a tenant's shards are attached, or
	// ErrNotFound if storage_controller has not reported it yet. The
	// tenant need not belong to a project.
	GetTenantShards(ctx context.Context, tenant pgident.TenantID) (TenantShards, error)
	// PutTenantShards replaces what is stored for ts.TenantID with ts,
	// which must pass TenantShards.Validate.
	PutTenantShards(ctx context.Context, ts *TenantShards) error
	// GetTimelineSafekeepers returns a timeline's safekeepers, or
	// ErrNotFound if storage_controller has not reported them. The
	// timeline need not be known to Pigeon.
	GetTimelineSafekeepers(ctx context.Context, timeline pgident.TimelineID) (TimelineSafekeepers, error)
	// PutTimelineSafekeepers replaces what is stored for ts.TimelineID
	// with ts, which must pass TimelineSafekeepers.Validate.
	PutTimelineSafekeepers(ctx context.Context, ts *TimelineSafekeepers) error

	// CreateTimeline inserts t in TimelineCreating.
	CreateTimeline(ctx context.Context, t *Timeline) error
	// GetTimeline returns a timeline, including a deleted one.
	GetTimeline(ctx context.Context, id pgident.TimelineID) (Timeline, error)
	// MarkTimelineReady moves a timeline to TimelineReady and records the
	// branch point storage chose (ignored for a root timeline).
	MarkTimelineReady(ctx context.Context, id pgident.TimelineID, ancestorLsn pgident.Lsn) error
	// MarkTimelineDeleted sets deleted_at on a timeline not deleted yet.
	MarkTimelineDeleted(ctx context.Context, id pgident.TimelineID, at time.Time) error
	// SetTimelineArchived records whether storage holds a timeline
	// archived, on the timeline and on the live branch whose current
	// timeline it is.
	SetTimelineArchived(ctx context.Context, id pgident.TimelineID, archived bool) error
	// DetachTimeline clears a timeline's ancestor after storage detached
	// it.
	DetachTimeline(ctx context.Context, id pgident.TimelineID) error
	// SetTimelineDropSlotsPending marks or clears drop_slots_pending on a timeline.
	SetTimelineDropSlotsPending(ctx context.Context, id pgident.TimelineID, pending bool) error

	// CreateBranch inserts b. A taken name or a second default branch
	// returns ErrAlreadyExists.
	CreateBranch(ctx context.Context, b *Branch) error
	// GetBranch returns a live branch.
	GetBranch(ctx context.Context, id string) (Branch, error)
	// GetBranchWithDeleted returns a branch, including a soft-deleted
	// one, and whether it is deleted. Operation handlers use it: a
	// deleted branch's storage is still theirs to clean up.
	GetBranchWithDeleted(ctx context.Context, id string) (Branch, bool, error)
	// ListBranches returns a project's live branches in ID order.
	ListBranches(ctx context.Context, projectID string) ([]Branch, error)
	// CountBranches counts a project's live branches.
	CountBranches(ctx context.Context, projectID string) (BranchCounts, error)
	// HasChildBranches reports whether a branch has live children.
	HasChildBranches(ctx context.Context, id string) (bool, error)
	// ListExpiredBranches returns up to limit live branches of live
	// projects whose ExpiresAt is not after now and that are neither
	// default nor protected and have no live children, earliest expiry
	// first.
	ListExpiredBranches(ctx context.Context, now time.Time, limit int) ([]Branch, error)
	// ListArchivableBranches returns the branches f selects that may be
	// archived now, oldest first: live, of a live project, neither
	// archived nor protected, on a ready timeline without unarchived
	// live child timelines, with no Time Travel compute and every live
	// endpoint idle (init, idle or failed), created before
	// f.CreatedBefore, and neither the branch nor any of its endpoints
	// updated since f.IdleSince.
	ListArchivableBranches(ctx context.Context, f ArchivableFilter) ([]Branch, error)
	// ListProjectArchivableBranches returns up to limit oldest unarchived,
	// non-default, non-protected, childless, idle branches of projectID.
	ListProjectArchivableBranches(ctx context.Context, projectID string, limit int) ([]Branch, error)
	// UpdateBranch writes the mutable fields of a live branch: Name,
	// Protected, ExpiresAt, TTL and UpdatedAt.
	UpdateBranch(ctx context.Context, b *Branch) error
	// SwapBranchTimeline moves a live branch from oldTimeline to
	// b.CurrentTimelineID and writes b.ParentID, b.ExpiresAt and
	// b.UpdatedAt, if its current timeline is still oldTimeline; otherwise
	// it returns ErrNotFound.
	SwapBranchTimeline(ctx context.Context, b *Branch, oldTimeline pgident.TimelineID) error
	// MoveChildBranches makes the live children of fromID children of toID.
	MoveChildBranches(ctx context.Context, fromID, toID string, at time.Time) error
	// CreateBranchRestore records a restore; its Operation must exist.
	CreateBranchRestore(ctx context.Context, r *BranchRestore) error
	// CreateTimeTravelCompute inserts c. Another compute of the same
	// endpoint, timeline and LSN returns ErrAlreadyExists.
	CreateTimeTravelCompute(ctx context.Context, c *TimeTravelCompute) error
	// GetTimeTravelCompute returns the Time Travel compute with computeID.
	GetTimeTravelCompute(ctx context.Context, computeID string) (TimeTravelCompute, error)
	// GetTimeTravelComputeAt returns the Time Travel compute of an
	// endpoint at an LSN of a timeline.
	GetTimeTravelComputeAt(ctx context.Context, endpointID string, timeline pgident.TimelineID, lsn pgident.Lsn) (TimeTravelCompute, error)
	// ListTimeTravelComputes returns up to limit Time Travel computes,
	// oldest first.
	ListTimeTravelComputes(ctx context.Context, limit int) ([]TimeTravelCompute, error)
	// DeleteTimeTravelCompute deletes a Time Travel compute; deleting one
	// that is gone succeeds.
	DeleteTimeTravelCompute(ctx context.Context, computeID string) error
	// CountProjectTimeTravelComputes counts active Time Travel computes of projectID.
	CountProjectTimeTravelComputes(ctx context.Context, projectID string) (int, error)
	// IsRestoredTimeline reports whether a restore created the timeline:
	// a restore of a branch, or a restore from a snapshot (the timeline's
	// SourceSnapshotID).
	IsRestoredTimeline(ctx context.Context, id pgident.TimelineID) (bool, error)
	// GetBranchRestore returns the restore of a restore_branch Operation.
	GetBranchRestore(ctx context.Context, operationID string) (BranchRestore, error)
	// CreateSchemaCopy records the schema copy of a new schema-only
	// branch; its Operation must exist.
	CreateSchemaCopy(ctx context.Context, c *SchemaCopy) error
	// GetSchemaCopy returns the schema copy of a branch, including a
	// deleted one.
	GetSchemaCopy(ctx context.Context, branchID string) (SchemaCopy, error)
	// GetSchemaCopyByCompute returns the schema copy one of whose
	// temporary computes has computeID.
	GetSchemaCopyByCompute(ctx context.Context, computeID string) (SchemaCopy, error)
	// UpdateSchemaCopy writes the fields of c that the Operation fills
	// in: the source point, the compute IDs, the verifier and the
	// progress times.
	UpdateSchemaCopy(ctx context.Context, c *SchemaCopy) error
	// CreateAnonymization records the masking state of a new anonymized
	// branch; its initialize_anonymized_branch Operation must exist.
	CreateAnonymization(ctx context.Context, a *Anonymization) error
	// GetAnonymization returns the masking state of a branch, including
	// a deleted one.
	GetAnonymization(ctx context.Context, branchID string) (Anonymization, error)
	// GetAnonymizationByCompute returns the masking state whose
	// temporary compute has computeID.
	GetAnonymizationByCompute(ctx context.Context, computeID string) (Anonymization, error)
	// UpdateAnonymization writes every field of a but its IDs and
	// CreatedAt.
	UpdateAnonymization(ctx context.Context, a *Anonymization) error
	// ListChildTimelines returns the timelines not deleted yet that
	// branch from id, oldest first.
	ListChildTimelines(ctx context.Context, id pgident.TimelineID) ([]Timeline, error)

	// CreateSnapshot inserts s; its timeline and create_snapshot
	// Operation must exist.
	CreateSnapshot(ctx context.Context, s *Snapshot) error
	// GetSnapshot returns a live snapshot.
	GetSnapshot(ctx context.Context, id string) (Snapshot, error)
	// GetSnapshotByOperation returns the snapshot, deleted or not, whose
	// create_snapshot or delete_snapshot Operation is operationID.
	GetSnapshotByOperation(ctx context.Context, operationID string) (Snapshot, error)
	// GetSnapshotByTimeline returns the snapshot, deleted or not, whose
	// own timeline is id.
	GetSnapshotByTimeline(ctx context.Context, id pgident.TimelineID) (Snapshot, error)
	// ListSnapshots returns a project's live snapshots in ID order.
	ListSnapshots(ctx context.Context, projectID string) ([]Snapshot, error)
	// CountSnapshots counts a project's live snapshots, which
	// ProjectLimits.MaxSnapshots caps.
	CountSnapshots(ctx context.Context, projectID string) (int, error)
	// UpdateSnapshot writes Name, ExpiresAt and UpdatedAt of a live
	// snapshot.
	UpdateSnapshot(ctx context.Context, s *Snapshot) error
	// SoftDeleteSnapshot sets deleted_at and the delete_snapshot
	// Operation of a live snapshot. Its timeline then becomes an orphan
	// owned by the source branch (OrphanedTimeline) once nothing branches
	// from it.
	SoftDeleteSnapshot(ctx context.Context, id, operationID string, at time.Time) error
	// ListExpiredSnapshots returns up to limit live snapshots of live
	// projects whose ExpiresAt is not after now, earliest expiry first.
	ListExpiredSnapshots(ctx context.Context, now time.Time, limit int) ([]Snapshot, error)
	// SetSnapshotLogicalSize records a snapshot's logical size, deleted
	// or not. An unknown snapshot wraps ErrNotFound.
	SetSnapshotLogicalSize(ctx context.Context, id string, size int64) error
	// SetSnapshotIncrementalSize records a scheduled snapshot's incremental size in bytes.
	SetSnapshotIncrementalSize(ctx context.Context, id string, size int64) error
	// ListSnapshotSizes returns the live snapshots with a known logical
	// size whose timeline is not deleted, of those of projectIDs that are
	// live, ordered by project and snapshot ID.
	ListSnapshotSizes(ctx context.Context, projectIDs []string) ([]SnapshotSize, error)
	// ListBackupSchedules returns a branch's backup schedule, daily,
	// weekly, monthly.
	ListBackupSchedules(ctx context.Context, branchID string) ([]BackupSchedule, error)
	// ReplaceBackupSchedules replaces a branch's backup schedule with ss
	// (none clears it). Each entry's BranchID and ProjectID must match.
	ReplaceBackupSchedules(ctx context.Context, branchID string, ss []BackupSchedule) error
	// ListDueBackupSchedules returns up to limit schedule entries of live
	// branches of live projects whose NextAt is not after now, earliest
	// first.
	ListDueBackupSchedules(ctx context.Context, now time.Time, limit int) ([]BackupSchedule, error)
	// SetBackupScheduleNext moves one entry's NextAt.
	SetBackupScheduleNext(ctx context.Context, branchID string, f BackupFrequency, next, at time.Time) error

	// ListBranchOrphanedTimelines returns the orphaned timelines (see
	// OrphanedTimeline) a branch owns, oldest first.
	ListBranchOrphanedTimelines(ctx context.Context, branchID string) ([]Timeline, error)
	// ListOrphanedTimelines returns up to limit orphaned timelines created
	// before before, oldest first, each with one owner branch.
	ListOrphanedTimelines(ctx context.Context, before time.Time, limit int) ([]OrphanedTimeline, error)
	// SoftDeleteBranch sets deleted_at on a live branch.
	SoftDeleteBranch(ctx context.Context, id string, at time.Time) error
	// CopyBranchAccess copies the parent's roles and databases, deleted
	// ones included, to a new child branch (architecture §4.5).
	CopyBranchAccess(ctx context.Context, parentID, childID string, at time.Time) error

	// CreateEndpoint inserts e. A second read_write endpoint on a branch
	// returns ErrAlreadyExists.
	CreateEndpoint(ctx context.Context, e *Endpoint) error
	// GetEndpoint returns a live endpoint.
	GetEndpoint(ctx context.Context, id string) (Endpoint, error)
	// ListEndpoints returns a project's live endpoints in ID order, only
	// those of branchID if it is not empty.
	ListEndpoints(ctx context.Context, projectID, branchID string) ([]Endpoint, error)
	// UpdateEndpointSettings writes Bounds, SuspendTimeoutSeconds,
	// PgSettings and UpdatedAt of a live endpoint. It leaves the compute state alone.
	UpdateEndpointSettings(ctx context.Context, e *Endpoint) error
	// SoftDeleteEndpoint sets deleted_at on a live endpoint.
	SoftDeleteEndpoint(ctx context.Context, id string, at time.Time) error
	// GetEndpointByComputeID returns the live endpoint whose current
	// compute is computeID.
	GetEndpointByComputeID(ctx context.Context, computeID string) (Endpoint, error)
	// TransitionEndpoint writes e's State, ComputeID, ImageVersion,
	// LastStartedAt and UpdatedAt and bumps the stored generation if it is still from, and
	// reports whether it did. Callers move e with Endpoint.Transition
	// first, which sets e.Generation to from+1. In the same transaction it
	// appends to the compute event log: "start" when a new compute ID
	// starts, "suspend" when a compute ID is given up (entering idle, or
	// replaced by a restart).
	TransitionEndpoint(ctx context.Context, e *Endpoint, from uint64) (bool, error)
	// ListEndpointsByState returns up to limit live endpoints of every
	// project whose compute is in one of states, least recently updated
	// first. The scale-to-zero and reaper sweeps page through them.
	ListEndpointsByState(ctx context.Context, states []ComputeState, limit int) ([]Endpoint, error)
	// CountActiveComputes counts a project's running computes on
	// non-default branches (ComputeState.IsRunning), which
	// ProjectLimits.MaxActiveComputes caps.
	CountActiveComputes(ctx context.Context, projectID string) (int, error)

	// ListRoles returns a branch's live roles by name.
	ListRoles(ctx context.Context, branchID string) ([]Role, error)
	// GetRole returns one live role of a branch.
	GetRole(ctx context.Context, branchID, name string) (Role, error)
	// CountRoles counts a branch's live roles.
	CountRoles(ctx context.Context, branchID string) (int, error)
	// PutRole creates a role, or replaces a live role's verifier. A
	// deleted role of that name comes back as a new role.
	PutRole(ctx context.Context, branchID, name, verifier string, at time.Time) error
	// DeleteRole tombstones a live role. Deleted roles stay listed by
	// ListDeletedRoles so every later spec drops them (delete_role).
	DeleteRole(ctx context.Context, branchID, name string, at time.Time) error
	// ListDeletedRoles returns the names of a branch's deleted roles.
	ListDeletedRoles(ctx context.Context, branchID string) ([]string, error)
	// ListDatabases returns a branch's live databases by name.
	ListDatabases(ctx context.Context, branchID string) ([]Database, error)
	// GetDatabase returns one live database of a branch.
	GetDatabase(ctx context.Context, branchID, name string) (Database, error)
	// CreateDatabase inserts d; a live database of that name returns
	// ErrAlreadyExists, a deleted one comes back as a new database. The
	// owner must be a role of the branch.
	CreateDatabase(ctx context.Context, branchID string, d *Database) error
	// DeleteDatabase tombstones a live database, like DeleteRole.
	DeleteDatabase(ctx context.Context, branchID, name string, at time.Time) error
	// ListDeletedDatabases returns the names of a branch's deleted
	// databases.
	ListDeletedDatabases(ctx context.Context, branchID string) ([]string, error)
	// ListIPAllowRules returns a project's IP allowlist by pattern.
	ListIPAllowRules(ctx context.Context, projectID string) ([]IPAllowRule, error)
	// ReplaceIPAllowRules replaces a project's IP allowlist with rules,
	// whose patterns must be distinct.
	ReplaceIPAllowRules(ctx context.Context, projectID string, rules []IPAllowRule, at time.Time) error
	// TelemetryStore holds the projects' telemetry exports.
	TelemetryStore
	// DataAPIStore holds the branches' Data APIs.
	DataAPIStore

	// CreateOperation inserts op. Its status must be OperationScheduling.
	CreateOperation(ctx context.Context, op *Operation) error
	// GetOperation returns an Operation of a project.
	GetOperation(ctx context.Context, projectID, id string) (Operation, error)
	// ListOperations pages through a project's Operations, newest first,
	// starting below beforeID (all when empty).
	ListOperations(ctx context.Context, projectID, beforeID string, limit int) ([]Operation, error)
	// ListUnfinishedOperations returns a project's non-terminal Operations
	// in ID order.
	ListUnfinishedOperations(ctx context.Context, projectID string) ([]Operation, error)
	// ListStaleOperations returns up to limit unfinished Operations of any
	// project last updated before before, least recently updated first.
	// The stuck-operation sweep checks their jobs.
	ListStaleOperations(ctx context.Context, before time.Time, limit int) ([]Operation, error)
	// UpdateOperationStatus writes op's Status, Error and UpdatedAt if the
	// stored status is still from, and reports whether it did. Callers move
	// op with Operation.Transition first; the compare-and-set keeps two
	// writers (a job and a cancel request) from overwriting each other.
	UpdateOperationStatus(ctx context.Context, op *Operation, from OperationStatus) (bool, error)
	// HasEarlierUnfinishedOperation reports whether an unfinished Operation
	// with a smaller ID must finish before op may run (the ordering group
	// of OperationJob): one on the same branch, or one without a branch.
	// For op without a branch, any earlier unfinished Operation of the
	// project counts.
	HasEarlierUnfinishedOperation(ctx context.Context, op *Operation) (bool, error)

	// GetIdempotencyRecord returns the record for (principal, key) unless it
	// expired at now.
	GetIdempotencyRecord(ctx context.Context, principal, key string, now time.Time) (IdempotencyRecord, error)
	// PutIdempotencyRecord inserts r, or replaces an expired record with the
	// same key. It returns false if a live record already holds the key.
	PutIdempotencyRecord(ctx context.Context, r *IdempotencyRecord) (bool, error)

	// InsertUsageSamples stores samples received at receivedAt, resolving
	// each to its project and branch (UsageSample). It skips a sample
	// whose (Source, IdempotencyKey) is already stored and one that
	// resolves to no project, and returns how many it inserted.
	InsertUsageSamples(ctx context.Context, samples []UsageSample, receivedAt time.Time) (int, error)
	// ClaimUsageSamples locks up to limit samples received before cutoff
	// and not aggregated yet, in ID order, skipping samples another
	// transaction holds.
	ClaimUsageSamples(ctx context.Context, cutoff time.Time, limit int) ([]UsageSample, error)
	// MarkUsageSamplesAggregated records that the samples are counted.
	MarkUsageSamplesAggregated(ctx context.Context, ids []int64, at time.Time) error
	// PurgeUsage deletes samples aggregated before before and webhook
	// messages that finished (delivered or abandoned) before it. It
	// returns how many rows it deleted.
	PurgeUsage(ctx context.Context, before time.Time) (int, error)

	// EnqueueWebhookMessages stores pending messages, due at once.
	EnqueueWebhookMessages(ctx context.Context, msgs []WebhookMessage) error
	// ClaimWebhookMessages returns up to limit pending messages due at now,
	// oldest (by creation) first, and moves their next attempt to now+lease so that no
	// other sender picks them up while this one delivers them.
	ClaimWebhookMessages(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]WebhookMessage, error)
	// RecordWebhookAttempt stores the outcome of an attempt: delivered,
	// retried at a.NextAttemptAt, or abandoned.
	RecordWebhookAttempt(ctx context.Context, a WebhookAttempt) error
	// GetWebhookMessage returns one message.
	GetWebhookMessage(ctx context.Context, id string) (WebhookMessage, error)
}

// ListProjectsParams selects a page of projects.
type ListProjectsParams struct {
	// AfterID is the last ID of the previous page; empty for the first.
	AfterID     string
	Limit       int
	ShowDeleted bool
	// OwnerPrincipal, when non-empty, returns only projects owned by it.
	OwnerPrincipal string
}

// BranchCounts are the counts ProjectLimits caps.
type BranchCounts struct {
	Total      int
	Unarchived int
	Roots      int
}

// IdempotencyRecord remembers the outcome of a mutating request so a retry
// with the same Idempotency-Key replays it (architecture §4.3).
type IdempotencyRecord struct {
	// Principal is the authenticated caller; keys are scoped to it.
	Principal   string
	Key         string
	RequestHash []byte
	Response    []byte
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// MaintenanceFilter selects projects for ListMaintenanceCandidates.
type MaintenanceFilter struct {
	// Image is the current compute image.
	Image         string
	MaxCU         computeplan.CU
	StartedBefore time.Time
	Limit         int
}

// ArchivableFilter selects branches for ListArchivableBranches.
type ArchivableFilter struct {
	CreatedBefore time.Time
	IdleSince     time.Time
	// BranchID, if set, selects only that branch.
	BranchID string
	Limit    int
}
