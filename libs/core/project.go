package core

import (
	"errors"
	"fmt"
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
}

// IsDeleted reports whether the project was soft-deleted.
func (p *Project) IsDeleted() bool { return p.DeletedAt != nil }

// IsPurged reports whether the project's tenant was deleted from storage.
func (p *Project) IsPurged() bool { return p.PurgedAt != nil }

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
	// Suspended makes Pigeon refuse connections and suspend every compute.
	Suspended bool
}

// Validate checks the limits for internal consistency.
func (l ProjectLimits) Validate() error {
	if l.MinCU < 0 || l.MaxCU < 0 || (l.MaxCU > 0 && l.MinCU > l.MaxCU) {
		return invalidf("limits: compute range %v–%v", l.MinCU, l.MaxCU)
	}
	if l.SuspendTimeoutMin < 0 || l.SuspendTimeoutMax < 0 ||
		(l.SuspendTimeoutMax > 0 && l.SuspendTimeoutMin > l.SuspendTimeoutMax) {
		return invalidf("limits: suspend timeout range %v–%v", l.SuspendTimeoutMin, l.SuspendTimeoutMax)
	}
	for name, n := range map[string]int{
		"max_active_computes": l.MaxActiveComputes, "max_branches": l.MaxBranches,
		"max_unarchived_branches": l.MaxUnarchivedBranches, "max_root_branches": l.MaxRootBranches,
		"max_read_replicas_per_branch": l.MaxReadReplicasPerBranch, "max_roles_per_branch": l.MaxRolesPerBranch,
	} {
		if n < 0 {
			return invalidf("limits: %s is negative", name)
		}
	}
	if l.MaxRolesPerBranch > MaxRolesPerBranch {
		return invalidf("limits: max_roles_per_branch above %d", MaxRolesPerBranch)
	}
	if l.HistoryRetentionMax < 0 || l.StorageQuotaBytes < 0 || l.MaxSchemaOnlyBranchBytes < 0 {
		return invalidf("limits: negative retention or size")
	}
	return nil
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
	if d < 0 {
		return invalidf("history retention is negative")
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
// (architecture §4.5), plus Pigeon's own SchemaRestoreRole.
var (
	reservedRoleNames     = []string{"neon_superuser", "cloud_admin", "zenith_admin", "public", "none", "web_access", "token_roles", SchemaRestoreRole}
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
