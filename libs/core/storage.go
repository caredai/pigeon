package core

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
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
	// and other parameters wraps ErrStorageRejected. A repeat reports the
	// safekeeper set storage holds now, which may be newer than the one
	// the first call reported.
	CreateTimeline(ctx context.Context, tenant pgident.TenantID, t TimelineSpec) (StorageTimeline, error)
	// DeleteTimeline deletes a timeline; deleting one that does not exist
	// (or whose tenant does not) succeeds. Storage refuses a timeline that
	// still has child timelines, for example while a child's deletion is
	// under way, with a retryable error.
	DeleteTimeline(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error
	// LeaseLsn holds lsn of timeline against GC on every shard for a few
	// minutes, so a timeline branched there right after cannot lose its
	// history; leasing it again extends the lease. An LSN storage no
	// longer holds wraps ErrStorageRejected.
	LeaseLsn(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, lsn pgident.Lsn) error
	// DetachAncestor makes timeline a root timeline: storage copies the
	// history it reads from its ancestor, whose other children stay where
	// they are. Repeating it on a detached timeline succeeds. A timeline
	// storage cannot detach (for example one whose ancestor has an
	// ancestor itself) wraps ErrStorageRejected.
	DetachAncestor(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) error
	// TimelineLogicalSize computes the logical size of timeline at its
	// last record LSN from scratch: the size of every relation it reads,
	// its ancestors' included. It reads every relation's size, so it is
	// slow on large timelines, and it needs the timeline loaded, so it
	// fails on an archived timeline storage has offloaded. A missing
	// tenant or timeline wraps ErrNotFound.
	TimelineLogicalSize(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (int64, error)
	TimelineArchiver
}

// TimelineArchiver archives and unarchives timelines in storage.
type TimelineArchiver interface {
	// SetTimelineArchived archives or unarchives a timeline; repeating
	// either succeeds. Storage refuses, wrapping ErrStorageRejected, to
	// archive a timeline with an unarchived child timeline, or to
	// unarchive one whose ancestor is archived.
	SetTimelineArchived(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, archived bool) error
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
	// Safekeepers is the safekeeper set storage placed the timeline on,
	// or nil when storage does not place timelines on safekeepers itself
	// (storage_controller without --timelines-onto-safekeepers); computes
	// then fall back to the statically configured safekeepers.
	Safekeepers *TimelineSafekeepers
}

// HistoryReader answers read-only questions about a timeline's history.
// Unlike Storage it runs in API requests, not in Operations.
type HistoryReader interface {
	// LsnByTimestamp finds the LSN of timeline at ts within the history
	// the pageserver still holds for it (its own WAL, from its branch
	// point or the GC cutoff, whichever is later), and leases that LSN
	// briefly so GC keeps it until a timeline branches from it. A missing
	// tenant or timeline wraps ErrNotFound; any error that may pass on
	// retry wraps ErrStorageUnavailable.
	LsnByTimestamp(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, ts time.Time) (LsnAtTime, error)
	// ReadableLsns returns the range of LSNs a compute can read timeline
	// at: from the oldest storage still holds to the last record. Errors
	// wrap as for LsnByTimestamp.
	ReadableLsns(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (min, last pgident.Lsn, err error)
}

// LsnKind says where a timestamp fell in a timeline's history
// (pageserver/src/pgdatadir_mapping.rs LsnForTimestamp).
type LsnKind string

const (
	// LsnPresent: commits exist before and after the timestamp; Lsn is
	// the last commit at or before it.
	LsnPresent LsnKind = "present"
	// LsnFuture: every commit in the history is older than the
	// timestamp; Lsn is the last commit.
	LsnFuture LsnKind = "future"
	// LsnPast: the timestamp is older than the history kept; Lsn is the
	// earliest point a branch can start from.
	LsnPast LsnKind = "past"
	// LsnNoData: the history holds no commit with a timestamp; Lsn is the
	// earliest point a branch can start from.
	LsnNoData LsnKind = "nodata"
)

// LsnAtTime is the answer of HistoryReader.LsnByTimestamp.
type LsnAtTime struct {
	Lsn  pgident.Lsn
	Kind LsnKind
}

// ErrStorageUnavailable is wrapped by HistoryReader errors that may pass
// on retry: storage is unreachable, busy, or failed internally.
var ErrStorageUnavailable = errors.New("storage unavailable")

// ErrStorageRejected is wrapped by Storage errors that retrying cannot fix:
// a conflicting timeline, a branch point outside the history window, an
// archived ancestor, a malformed request.
var ErrStorageRejected = errors.New("storage rejected the request")

// TenantShards is where storage placed a tenant: the pageserver of each
// shard, as storage_controller reports it with notify-attach (architecture
// §5.1). Compute specs take their pageserver_connection_info from it.
type TenantShards struct {
	TenantID pgident.TenantID
	// Count is the shard count: 0 for an unsharded tenant (one shard,
	// number 0), otherwise the number of shards (at least 2).
	Count uint8
	// StripeSize is in 8 KiB pages; 0 for an unsharded tenant.
	StripeSize uint32
	// PreferredAZ is the availability zone storage prefers for the
	// tenant's computes; empty if none.
	PreferredAZ string
	// Shards are ordered by Number.
	Shards    []TenantShard
	UpdatedAt time.Time
}

// TenantShard is the pageserver one shard is attached to.
type TenantShard struct {
	Number uint8
	// NodeID is the pageserver's storage_controller node ID.
	NodeID uint64
	// PageserverURL is the pageserver's libpq address,
	// postgres[ql]://[user@]host:port.
	PageserverURL string
}

// Validate checks that ts describes every shard of one tenant exactly once
// and orders them by number.
func (ts *TenantShards) Validate() error {
	if ts.TenantID.IsZero() {
		return invalidf("tenant ID is required")
	}
	want := max(int(ts.Count), 1)
	switch {
	case ts.Count == 1:
		return invalidf("tenant %s: a 1-shard tenant is unsharded (count 0)", ts.TenantID)
	case ts.Count == 0 && ts.StripeSize != 0:
		return invalidf("tenant %s: an unsharded tenant has no stripe size", ts.TenantID)
	case ts.Count > 1 && ts.StripeSize == 0:
		return invalidf("tenant %s: a sharded tenant needs a stripe size", ts.TenantID)
	case len(ts.Shards) != want:
		return invalidf("tenant %s: %d shards listed, want %d", ts.TenantID, len(ts.Shards), want)
	}
	slices.SortFunc(ts.Shards, func(a, b TenantShard) int { return int(a.Number) - int(b.Number) })
	for i, sh := range ts.Shards {
		if int(sh.Number) != i {
			return invalidf("tenant %s: shard %d is missing or listed twice", ts.TenantID, i)
		}
		if sh.NodeID == 0 {
			return invalidf("tenant %s: shard %d has no node", ts.TenantID, i)
		}
		if !strings.HasPrefix(sh.PageserverURL, "postgresql://") && !strings.HasPrefix(sh.PageserverURL, "postgres://") {
			return invalidf("tenant %s: shard %d: pageserver URL %q is not a postgres:// URL", ts.TenantID, i, sh.PageserverURL)
		}
	}
	return nil
}

// SamePlacement reports whether ts and o put the tenant's shards on the
// same pageservers with the same layout, so computes need no new
// connection info. PreferredAZ and UpdatedAt do not count.
func (ts *TenantShards) SamePlacement(o *TenantShards) bool {
	return ts.TenantID == o.TenantID && ts.Count == o.Count && ts.StripeSize == o.StripeSize &&
		slices.Equal(ts.Shards, o.Shards)
}

// TimelineSafekeepers is the safekeeper set of a timeline and its
// membership generation, as storage_controller reports it with
// notify-safekeepers (architecture §5.1). Compute specs take their
// safekeeper_connstrings and safekeepers_generation from it.
type TimelineSafekeepers struct {
	TenantID   pgident.TenantID
	TimelineID pgident.TimelineID
	// Generation is the membership generation, at least 1; a set with a
	// lower generation than the stored one is stale.
	Generation uint32
	// Safekeepers are ordered by NodeID. During a membership change they
	// are the union of the old and the new members (the joint
	// configuration), as storage_controller sends them.
	Safekeepers []TimelineSafekeeper
	UpdatedAt   time.Time
}

// TimelineSafekeeper is one safekeeper of a timeline.
type TimelineSafekeeper struct {
	// NodeID is the safekeeper's storage_controller node ID.
	NodeID uint64
	// Addr is the safekeeper's libpq address for computes, host:port.
	Addr string
}

// Validate checks that ts names a timeline, a generation and distinct
// safekeepers with addresses, and orders them by node ID.
func (ts *TimelineSafekeepers) Validate() error {
	switch {
	case ts.TenantID.IsZero() || ts.TimelineID.IsZero():
		return invalidf("tenant and timeline IDs are required")
	case ts.Generation == 0:
		return invalidf("timeline %s: safekeeper generation 0 is invalid", ts.TimelineID)
	case len(ts.Safekeepers) == 0:
		return invalidf("timeline %s: no safekeepers", ts.TimelineID)
	}
	slices.SortFunc(ts.Safekeepers, func(a, b TimelineSafekeeper) int { return cmp.Compare(a.NodeID, b.NodeID) })
	for i, sk := range ts.Safekeepers {
		switch {
		case sk.NodeID == 0:
			return invalidf("timeline %s: safekeeper without a node ID", ts.TimelineID)
		case i > 0 && ts.Safekeepers[i-1].NodeID == sk.NodeID:
			return invalidf("timeline %s: safekeeper %d listed twice", ts.TimelineID, sk.NodeID)
		case sk.Addr == "" || strings.Contains(sk.Addr, "/"):
			return invalidf("timeline %s: safekeeper %d: address %q is not host:port", ts.TimelineID, sk.NodeID, sk.Addr)
		}
	}
	return nil
}

// Addrs returns the safekeepers' addresses in node ID order.
func (ts *TimelineSafekeepers) Addrs() []string {
	out := make([]string, 0, len(ts.Safekeepers))
	for _, sk := range ts.Safekeepers {
		out = append(out, sk.Addr)
	}
	return out
}
