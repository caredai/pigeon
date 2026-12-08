package core

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// Storage is the storage port: tenants and timelines in the Neon storage
// layer, reached through storage_controller (libs/neon/storcon). Every
// method is idempotent, so an Operation handler can repeat it after a
// retry or a worker crash.
type Storage interface {
	// CreateTenant creates an unsharded tenant, or succeeds if it exists.
	CreateTenant(ctx context.Context, tenant pgident.TenantID, cfg TenantConfig) error
	// SetTenantConfig changes the tenant config fields cfg sets. It
	// returns ErrNotFound if the tenant does not exist.
	SetTenantConfig(ctx context.Context, tenant pgident.TenantID, cfg TenantConfig) error
	// DeleteTenant deletes a tenant with all its timelines; deleting a
	// tenant that does not exist succeeds.
	DeleteTenant(ctx context.Context, tenant pgident.TenantID) error
	// CreateTimeline creates a timeline, or returns the existing one if it
	// was created with the same parameters. A timeline with the same ID
	// and other parameters wraps ErrStorageRejected.
	CreateTimeline(ctx context.Context, tenant pgident.TenantID, t TimelineSpec) (StorageTimeline, error)
	// DeleteTimeline deletes a timeline; deleting one that does not exist
	// (or whose tenant does not) succeeds.
	DeleteTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error
}

// TenantConfig is the tenant config Pigeon manages.
type TenantConfig struct {
	// HistoryRetention is pushed as pitr_interval; always set it, since
	// the pageserver default is 7 days (architecture §4.1).
	HistoryRetention time.Duration
}

// TimelineSpec describes a timeline to create: a branch of
// AncestorTimelineID at AncestorLsn (zero: the ancestor's head), or with a
// zero ancestor a bootstrap timeline of PgVersion.
type TimelineSpec struct {
	ID                 pgident.TimelineID
	AncestorTimelineID pgident.TimelineID
	AncestorLsn        pgident.Lsn
	PgVersion          int
}

// StorageTimeline is a timeline as storage reports it.
type StorageTimeline struct {
	ID pgident.TimelineID
	// AncestorLsn is the branch point; zero for a root timeline.
	AncestorLsn   pgident.Lsn
	LastRecordLsn pgident.Lsn
}

// ErrStorageRejected is wrapped by Storage errors that retrying cannot fix:
// a conflicting timeline, a branch point outside the history window, an
// archived ancestor, a malformed request.
var ErrStorageRejected = errors.New("storage rejected the request")
