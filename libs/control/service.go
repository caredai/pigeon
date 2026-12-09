// Package control holds Pigeon's application services: the Project, Branch
// and Endpoint lifecycles over the core ports, the Operation model with its
// resource locks and conflict matrix, and Idempotency-Key handling
// (architecture §4.3). It depends only on core, computeplan and pgident;
// apps/server wires the concrete Store and Jobs in.
//
// Every mutating method runs in one Store transaction that writes the
// business rows, creates the Operations the change needs, enqueues one job
// per Operation, and stores the idempotency record.
package control

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// Config holds the region-wide settings of the services.
type Config struct {
	// RegionID is stamped on every new project.
	RegionID string
	// ComputeLimits are the technical CU rules; zero means
	// computeplan.DefaultLimits.
	ComputeLimits computeplan.Limits
	// AllowBaselinePgVersion lets projects use the internal v17 baseline.
	AllowBaselinePgVersion bool
	// DefaultBranchName names a new project's root branch; default "main".
	DefaultBranchName string
	// IdempotencyTTL is how long a stored response is replayed; default
	// DefaultIdempotencyTTL.
	IdempotencyTTL time.Duration
	// Invalidator, if set, is told after commit which cached
	// access-control answers a change made stale (architecture §5.1).
	Invalidator core.CacheInvalidator
	// RoleSecret generates role passwords; CreateRole and
	// ResetRolePassword fail without it.
	RoleSecret RoleSecretFunc
	// History resolves restore timestamps to LSNs; RestoreBranch with a
	// source timestamp fails without it.
	History core.HistoryReader
	// Secrets seals telemetry export headers; without it an export can
	// have no headers. AllowInsecureTelemetry accepts http export URLs.
	Secrets                core.SecretBox
	AllowInsecureTelemetry bool
	// DataAPIURL is the base URL of the Data API gateway, which REST URLs
	// start with; empty refuses EnableDataAPI (it also needs Secrets and
	// RoleSecret).
	DataAPIURL string
	// OnOperationCreated, if set, is called for every new Operation in
	// the transaction that creates it (status scheduling), after the row
	// is written; its error rolls the transaction back. The job runner
	// reports the later status changes (jobs.Config.OnOperationStatus).
	OnOperationCreated func(ctx context.Context, tx core.Tx, op core.Operation) error
	// OnMaintenanceCancelled, if set, is told in the same transaction when
	// UpdateProject withdraws a maintenance schedule by changing the
	// window.
	OnMaintenanceCancelled MaintenanceCancelHook
	// SnapshotRestoreCooldown is how long after a restore from a snapshot
	// the children of the restored branch cannot be reset from it
	// (architecture §4.1); zero means core.DefaultSnapshotRestoreCooldown
	// and a negative value turns the rule off.
	SnapshotRestoreCooldown time.Duration
}

// DefaultIdempotencyTTL keeps idempotency records for a day.
const DefaultIdempotencyTTL = 24 * time.Hour

// invalidate passes invs to the Invalidator. Callers run it after the
// mutation committed; a replayed idempotent request repeats it, which is
// harmless.
func (s *Service) invalidate(ctx context.Context, invs ...core.Invalidation) {
	if s.cfg.Invalidator != nil {
		s.cfg.Invalidator.Invalidate(ctx, invs...)
	}
}

// Default page sizes for list methods.
const (
	DefaultPageSize = 100
	MaxPageSize     = 1000
)

// Service implements the control-plane use cases. It is safe for concurrent
// use; concurrency control lives in the Store (project row locks) and the
// Operation conflict matrix.
type Service struct {
	store core.Store
	jobs  core.Jobs
	cfg   Config
}

// New returns a Service over store and jobs.
func New(store core.Store, jobs core.Jobs, cfg Config) *Service {
	if cfg.ComputeLimits == (computeplan.Limits{}) {
		cfg.ComputeLimits = computeplan.DefaultLimits
	}
	if cfg.DefaultBranchName == "" {
		cfg.DefaultBranchName = "main"
	}
	if cfg.IdempotencyTTL <= 0 {
		cfg.IdempotencyTTL = DefaultIdempotencyTTL
	}
	if cfg.SnapshotRestoreCooldown == 0 {
		cfg.SnapshotRestoreCooldown = core.DefaultSnapshotRestoreCooldown
	}
	return &Service{store: store, jobs: jobs, cfg: cfg}
}

// now is the service clock, truncated to the metadata store's microsecond
// precision so a stored and a fresh value compare equal.
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// newID returns a UUIDv7 string.
func newID() string { return uuid.NewV7().String() }

var lowerBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// randomSuffix returns n random characters from [a-z2-7].
func randomSuffix(n int) string {
	b := make([]byte, (n*5+7)/8)
	_, _ = rand.Read(b)
	return lowerBase32.EncodeToString(b)[:n]
}

// newEndpointID returns "ep-" and 16 random characters.
func newEndpointID() string { return "ep-" + randomSuffix(16) }

// newBranchName names a branch created without a name.
func newBranchName() string { return "br-" + randomSuffix(12) }

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", core.ErrInvalidArgument, fmt.Sprintf(format, args...))
}

func limitf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", core.ErrLimitExceeded, fmt.Sprintf(format, args...))
}

func notFoundf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", core.ErrNotFound, fmt.Sprintf(format, args...))
}

func pageSize(n int) int {
	switch {
	case n <= 0:
		return DefaultPageSize
	case n > MaxPageSize:
		return MaxPageSize
	}
	return n
}

// validateEndpointID returns ErrInvalidArgument for a malformed ID.
func validateEndpointID(id string) error {
	if err := pgident.ValidateEndpointID(id); err != nil {
		return fmt.Errorf("%w: %w", core.ErrInvalidArgument, err)
	}
	return nil
}

// validateName checks a display name's length in characters.
func validateName(kind, name string, maxLen int) error {
	if n := len([]rune(name)); n == 0 || n > maxLen || strings.TrimSpace(name) == "" {
		return invalidf("%s name must be 1–%d characters", kind, maxLen)
	}
	return nil
}
