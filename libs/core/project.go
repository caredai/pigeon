package core

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/pgident"
)

// ErrInvalidArgument wraps every validation error in core; the API layer
// maps it to INVALID_ARGUMENT.
var ErrInvalidArgument = errors.New("invalid argument")

// ErrLimitExceeded wraps errors caused by a ProjectLimits cap; the API layer
// maps it to FAILED_PRECONDITION (or RESOURCE_EXHAUSTED for counts).
var ErrLimitExceeded = errors.New("limit exceeded")

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidArgument, fmt.Sprintf(format, args...))
}

func limitf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrLimitExceeded, fmt.Sprintf(format, args...))
}

// PgVersionGA is the only PostgreSQL major version offered to users.
const PgVersionGA = 19

// PgVersionBaseline is kept for internal verification only (the v17
// baseline, architecture §2); it is never offered to users.
const PgVersionBaseline = 17

// ValidatePgVersion checks a project's PostgreSQL major version. Version 17
// passes only when allowBaseline is set (internal projects).
func ValidatePgVersion(v int, allowBaseline bool) error {
	if v == PgVersionGA || (allowBaseline && v == PgVersionBaseline) {
		return nil
	}
	return invalidf("pg_version %d is not supported", v)
}

// SoftDeleteRetention is how long a deleted project stays recoverable.
const SoftDeleteRetention = 7 * 24 * time.Hour

// Project maps 1:1 to a Neon tenant in this region. PgVersion and RegionID
// never change after creation.
type Project struct {
	ID        string
	Name      string
	RegionID  string
	TenantID  pgident.TenantID
	PgVersion int
	// HistoryRetention is pushed to the pageserver as pitr_interval.
	HistoryRetention time.Duration
	Limits           ProjectLimits
	Defaults         ProjectDefaults
	CreatedAt        time.Time
	UpdatedAt        time.Time
	// DeletedAt is set on soft delete.
	DeletedAt *time.Time
	// PurgedAt is set once delete_tenant removed the tenant from storage
	// after SoftDeleteRetention. The project row stays as a tombstone.
	PurgedAt *time.Time
	// LogicalReplication runs every compute with wal_level=logical. It is
	// one-way: once set, it stays set.
	LogicalReplication bool
	// ProtectedChildPasswords gives a child branch of a protected branch
	// new passwords for the roles it inherits.
	ProtectedChildPasswords bool
	// MaintenanceWindow is when maintenance may restart the project's
	// computes; nil uses the server's default window.
	MaintenanceWindow *MaintenanceWindow
	// MaintenanceScheduledFor is the start of the window in which
	// maintenance will restart computes, once it has given notice; nil
	// when none is scheduled.
	MaintenanceScheduledFor *time.Time
	// OwnerPrincipal is the authenticated caller that created the project
	// (JWT principal; empty when created with the static API key).
	OwnerPrincipal string
	// StorageUsedBytes is the latest metered storage total across the
	// project's timelines and snapshots.
	StorageUsedBytes int64
	// PreloadLibraries overrides the server's default shared_preload_libraries
	// (after neon); nil uses the server default.
	PreloadLibraries []string
	// CronDatabaseName sets cron.database_name on computes; empty uses
	// pg_cron's default.
	CronDatabaseName string
}

// IsDeleted reports whether the project was soft-deleted.
func (p *Project) IsDeleted() bool { return p.DeletedAt != nil }

// IsPurged reports whether the project's tenant was deleted from storage.
func (p *Project) IsPurged() bool { return p.PurgedAt != nil }

// CheckStorageQuota returns ErrLimitExceeded if the project has a storage
// quota and its latest metered usage has reached or exceeded it.
func (p *Project) CheckStorageQuota() error {
	if p.Limits.StorageQuotaBytes > 0 && p.StorageUsedBytes >= p.Limits.StorageQuotaBytes {
		return limitf("project %s storage quota exceeded (%d >= %d bytes)", p.ID, p.StorageUsedBytes, p.Limits.StorageQuotaBytes)
	}
	return nil
}

// Recoverable reports whether a soft-deleted project can still be restored
// at now.
func (p *Project) Recoverable(now time.Time) bool {
	return p.DeletedAt != nil && p.PurgedAt == nil && now.Before(p.DeletedAt.Add(SoftDeleteRetention))
}

// PurgeAt is when the purge job may delete the tenant, or zero if the
// project is not deleted.
func (p *Project) PurgeAt() time.Time {
	if p.DeletedAt == nil {
		return time.Time{}
	}
	return p.DeletedAt.Add(SoftDeleteRetention)
}

// ProjectLimits are the hard caps the upstream platform pushes (architecture
// §5.2). A zero count or size means "no cap beyond the platform's own".
type ProjectLimits struct {
	MinCU                    computeplan.CU
	MaxCU                    computeplan.CU
	AllowFixedSizeCompute    bool
	SuspendTimeoutMin        time.Duration
	SuspendTimeoutMax        time.Duration
	AllowDisableSuspend      bool
	MaxActiveComputes        int
	HistoryRetentionMax      time.Duration
	StorageQuotaBytes        int64
	MaxSchemaOnlyBranchBytes int64
	MaxBranches              int
	MaxUnarchivedBranches    int
	MaxRootBranches          int
	MaxReadReplicasPerBranch int
	MaxRolesPerBranch        int
	// MaxSnapshots caps the project's snapshots, manual and scheduled
	// (architecture §4.1).
	MaxSnapshots int
	// Suspended makes Pigeon refuse connections and suspend every compute.
	Suspended bool
}

// MaxHistoryRetention is the longest history window (pitr_interval) a
// project may keep: Neon's largest plan offers 30 days
// (docs/neon/postgres/04-backup-and-restore/pitr-and-time-travel.md).
const MaxHistoryRetention = 30 * 24 * time.Hour

// maxClusterSizeMiB is the largest neon.max_cluster_size (an int GUC in
// MiB) that max_schema_only_branch_bytes may translate to.
const maxClusterSizeMiB = math.MaxInt32

// Validate checks every field of the limits on its own, against the
// technical compute rules pl, and against each other:
//   - min_cu and max_cu are 0 (no cap) or sizes pl offers (0.25, 0.5 or
//     whole CU from pl.MinCU to pl.MaxFixedCU), min_cu ≤ max_cu, and at
//     least one compute size satisfies both (with allow_fixed_size_compute
//     counted in);
//   - the suspend timeout bounds are 0 or whole seconds within
//     computeplan's 60 s–7 d, and min ≤ max;
//   - counts are not negative, max_roles_per_branch is at most
//     MaxRolesPerBranch, and max_unarchived_branches and max_root_branches
//     do not exceed max_branches;
//   - history_retention_max is whole seconds up to MaxHistoryRetention,
//     sizes are not negative, max_schema_only_branch_bytes fits
//     neon.max_cluster_size and does not exceed storage_quota_bytes.
func (l ProjectLimits) Validate(pl computeplan.Limits) error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, invalidf("limits: "+format, args...)) }
	for name, c := range map[string]computeplan.CU{"min_cu": l.MinCU, "max_cu": l.MaxCU} {
		if c != 0 && (!computeplan.ValidSize(c) || c < pl.MinCU || c > pl.MaxFixedCU) {
			bad("%s %v must be 0 or 0.25, 0.5 or a whole number of CU from %v to %v", name, float64(c), float64(pl.MinCU), float64(pl.MaxFixedCU))
		}
	}
	if l.MaxCU > 0 && l.MinCU > l.MaxCU {
		bad("min_cu %v is above max_cu %v", float64(l.MinCU), float64(l.MaxCU))
	} else if len(errs) == 0 && !l.anyComputeFits(pl) {
		bad("no compute size fits min_cu %v, max_cu %v and allow_fixed_size_compute %t", float64(l.MinCU), float64(l.MaxCU), l.AllowFixedSizeCompute)
	}
	for name, d := range map[string]time.Duration{"suspend_timeout_min": l.SuspendTimeoutMin, "suspend_timeout_max": l.SuspendTimeoutMax} {
		if d != 0 && (d%time.Second != 0 || d < computeplan.MinSuspendSeconds*time.Second || d > computeplan.MaxSuspendSeconds*time.Second) {
			bad("%s %v must be 0 or whole seconds from %ds to %ds", name, d, computeplan.MinSuspendSeconds, computeplan.MaxSuspendSeconds)
		}
	}
	if l.SuspendTimeoutMax > 0 && l.SuspendTimeoutMin > l.SuspendTimeoutMax {
		bad("suspend timeout range %v–%v", l.SuspendTimeoutMin, l.SuspendTimeoutMax)
	}
	for _, c := range []struct {
		name string
		n    int
	}{
		{"max_active_computes", l.MaxActiveComputes},
		{"max_branches", l.MaxBranches},
		{"max_unarchived_branches", l.MaxUnarchivedBranches},
		{"max_root_branches", l.MaxRootBranches},
		{"max_read_replicas_per_branch", l.MaxReadReplicasPerBranch},
		{"max_roles_per_branch", l.MaxRolesPerBranch},
		{"max_snapshots", l.MaxSnapshots},
	} {
		if c.n < 0 {
			bad("%s is negative", c.name)
		}
	}
	if l.MaxRolesPerBranch > MaxRolesPerBranch {
		bad("max_roles_per_branch above %d", MaxRolesPerBranch)
	}
	if l.MaxBranches > 0 {
		if l.MaxUnarchivedBranches > l.MaxBranches {
			bad("max_unarchived_branches %d is above max_branches %d", l.MaxUnarchivedBranches, l.MaxBranches)
		}
		if l.MaxRootBranches > l.MaxBranches {
			bad("max_root_branches %d is above max_branches %d", l.MaxRootBranches, l.MaxBranches)
		}
	}
	if l.HistoryRetentionMax < 0 || l.HistoryRetentionMax%time.Second != 0 || l.HistoryRetentionMax > MaxHistoryRetention {
		bad("history_retention_max %v must be whole seconds from 0 to %v", l.HistoryRetentionMax, MaxHistoryRetention)
	}
	if l.StorageQuotaBytes < 0 || l.MaxSchemaOnlyBranchBytes < 0 {
		bad("negative storage size")
	}
	if l.MaxSchemaOnlyBranchBytes > maxClusterSizeMiB<<20 {
		bad("max_schema_only_branch_bytes above %d MiB", maxClusterSizeMiB)
	}
	if l.StorageQuotaBytes > 0 && l.MaxSchemaOnlyBranchBytes > l.StorageQuotaBytes {
		bad("max_schema_only_branch_bytes %d is above storage_quota_bytes %d", l.MaxSchemaOnlyBranchBytes, l.StorageQuotaBytes)
	}
	return errors.Join(errs...)
}

// anyComputeFits reports whether some compute size satisfies the CU caps:
// an autoscaling size (at most pl.MaxAutoscalingCU), or, with
// AllowFixedSizeCompute, a fixed size from pl.MinFixedCU to pl.MaxFixedCU.
// The caps themselves are valid sizes.
func (l ProjectLimits) anyComputeFits(pl computeplan.Limits) bool {
	lo := max(l.MinCU, pl.MinCU)
	hi := pl.MaxFixedCU
	if l.MaxCU > 0 {
		hi = l.MaxCU
	}
	if lo <= hi && lo <= pl.MaxAutoscalingCU {
		return true
	}
	if !l.AllowFixedSizeCompute {
		return false
	}
	lo = max(lo, pl.MinFixedCU, pl.MaxAutoscalingCU+1)
	return computeplan.CU(math.Ceil(float64(lo))) <= min(hi, pl.MaxFixedCU)
}

// FitBounds moves b into the CU caps: the server's default compute size
// for a project that sets none. A result above pl.MaxAutoscalingCU becomes
// the smallest fixed size the caps allow.
func (l ProjectLimits) FitBounds(b computeplan.Bounds, pl computeplan.Limits) computeplan.Bounds {
	if l.MinCU > 0 && b.Min < l.MinCU {
		b.Min = l.MinCU
	}
	if l.MaxCU > 0 && b.Max > l.MaxCU {
		b.Max = l.MaxCU
	}
	if b.Max < b.Min {
		b.Max = b.Min
	}
	if b.Min > pl.MaxAutoscalingCU {
		fixed := computeplan.CU(math.Ceil(float64(max(b.Min, pl.MinFixedCU))))
		b = computeplan.Bounds{Min: fixed, Max: fixed}
	}
	return b
}

// CheckCompute checks a compute's size bounds and suspend timeout against
// the technical rules (pl) and then against these limits.
func (l ProjectLimits) CheckCompute(b computeplan.Bounds, suspendSeconds int64, pl computeplan.Limits) (computeplan.SuspendPolicy, error) {
	if err := b.Validate(pl); err != nil {
		return computeplan.SuspendPolicy{}, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
	}
	policy, err := computeplan.ResolveSuspendTimeout(suspendSeconds, b, pl)
	if err != nil {
		return computeplan.SuspendPolicy{}, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
	}
	if l.MinCU > 0 && b.Min < l.MinCU {
		return policy, limitf("min_cu %v is below the project minimum %v", b.Min, l.MinCU)
	}
	if l.MaxCU > 0 && b.Max > l.MaxCU {
		return policy, limitf("max_cu %v is above the project maximum %v", b.Max, l.MaxCU)
	}
	if b.IsFixedSize(pl) && !l.AllowFixedSizeCompute {
		return policy, limitf("fixed-size computes are not allowed")
	}
	if !policy.Enabled {
		// Fixed-size computes must disable suspension, so that case is
		// governed by AllowFixedSizeCompute alone.
		if !b.IsFixedSize(pl) && !l.AllowDisableSuspend {
			return policy, limitf("disabling suspension is not allowed")
		}
		return policy, nil
	}
	if l.SuspendTimeoutMin > 0 && policy.After < l.SuspendTimeoutMin {
		return policy, limitf("suspend timeout %v is below the project minimum %v", policy.After, l.SuspendTimeoutMin)
	}
	if l.SuspendTimeoutMax > 0 && policy.After > l.SuspendTimeoutMax {
		return policy, limitf("suspend timeout %v is above the project maximum %v", policy.After, l.SuspendTimeoutMax)
	}
	return policy, nil
}

// CheckHistoryRetention checks a history window against the limits.
func (l ProjectLimits) CheckHistoryRetention(d time.Duration) error {
	if d < 0 || d%time.Second != 0 || d > MaxHistoryRetention {
		return invalidf("history retention %v must be whole seconds from 0 to %v", d, MaxHistoryRetention)
	}
	if l.HistoryRetentionMax > 0 && d > l.HistoryRetentionMax {
		return limitf("history retention %v is above the project maximum %v", d, l.HistoryRetentionMax)
	}
	return nil
}

// ProjectDefaults apply to newly created computes only.
type ProjectDefaults struct {
	Bounds                computeplan.Bounds
	SuspendTimeoutSeconds int64
}

// Validate checks the defaults against the limits, as if creating a compute.
func (d ProjectDefaults) Validate(l ProjectLimits, pl computeplan.Limits) error {
	_, err := l.CheckCompute(d.Bounds, d.SuspendTimeoutSeconds, pl)
	return err
}

// reservedRoleNames and reservedDatabaseNames come from Neon's API rules
// (architecture §4.5), plus Pigeon's own SchemaRestoreRole and the Data
// API's roles (DataAPIAuthenticatorRole, ...).
var (
	reservedRoleNames = []string{
		"neon_superuser", "cloud_admin", "zenith_admin", "public", "none", "web_access", "token_roles", SchemaRestoreRole,
		DataAPIAuthenticatorRole, DataAPIAnonymousRole, DataAPIAuthenticatedRole, DataAPIAdminRole,
	}
	reservedDatabaseNames = []string{"postgres", "template0", "template1"}
)

// MaxRolesPerBranch is Neon's per-branch role cap.
const MaxRolesPerBranch = 500

// maxIdentifierBytes is PostgreSQL's NAMEDATALEN - 1.
const maxIdentifierBytes = 63

func validateIdentifier(kind, name string) error {
	if name == "" || len(name) > maxIdentifierBytes {
		return invalidf("%s name must be 1–%d bytes", kind, maxIdentifierBytes)
	}
	for _, r := range name {
		if r == 0 {
			return invalidf("%s name contains NUL", kind)
		}
	}
	return nil
}

// ValidateRoleName rejects names PostgreSQL or Neon reserve.
func ValidateRoleName(name string) error {
	if err := validateIdentifier("role", name); err != nil {
		return err
	}
	if len(name) >= 3 && name[:3] == "pg_" || slices.Contains(reservedRoleNames, name) {
		return invalidf("role name %q is reserved", name)
	}
	return nil
}

// ValidateDatabaseName rejects names PostgreSQL or Neon reserve.
func ValidateDatabaseName(name string) error {
	if err := validateIdentifier("database", name); err != nil {
		return err
	}
	if slices.Contains(reservedDatabaseNames, name) {
		return invalidf("database name %q is reserved", name)
	}
	return nil
}
