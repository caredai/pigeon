package hook

import (
	"context"
	"errors"
	"fmt"

	"github.com/caredai/pigeon/libs/control"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/neon/computespec"
	"github.com/caredai/pigeon/libs/pgident"
)

// Storage is where a timeline's data lives, as a compute needs it.
type Storage struct {
	Pageservers []computespec.Shard
	StripeSize  uint32
	// Safekeepers are "host:port" of the timeline's safekeepers.
	Safekeepers           []string
	SafekeepersGeneration uint32
	// StorageAuthToken is the tenant-scoped JWT computes present to
	// pageservers and safekeepers; empty when they run without auth.
	StorageAuthToken string
}

// Topology locates a timeline's storage. The spec pull and apply_config
// (compute_ctl /configure) both build specs from it.
type Topology interface {
	Storage(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (Storage, error)
}

// StaticTopology places every tenant on the same unsharded storage: the
// local single-pageserver setup.
type StaticTopology Storage

// Storage implements Topology.
func (t StaticTopology) Storage(context.Context, pgident.TenantID, pgident.TimelineID) (Storage, error) {
	return Storage(t), nil
}

// ShardSource reads the placements storage_controller reported with
// notify-attach; control.Placements implements it.
type ShardSource interface {
	TenantShards(ctx context.Context, tenant pgident.TenantID) (core.TenantShards, error)
}

var _ ShardSource = control.Placements{}

// SafekeeperSource reads the safekeepers storage_controller reported with
// notify-safekeepers; control.Placements implements it.
type SafekeeperSource interface {
	TimelineSafekeepers(ctx context.Context, timeline pgident.TimelineID) (core.TimelineSafekeepers, error)
}

var _ SafekeeperSource = control.Placements{}

// StoredTopology takes each tenant's pageservers from the placement
// storage_controller reported with notify-attach, and, if Safekeepers is
// set, each timeline's safekeepers and their generation from
// notify-safekeepers (architecture §5.1). A tenant with no placement yet
// gets Static's pageservers if Fallback is set, and an error otherwise
// (the spec pull answers 503, apply_config retries). A timeline with no
// reported safekeepers gets Static's, without a generation: that is a
// timeline whose membership storage_controller has never changed, or
// one it does not manage. StorageAuthToken is Static's (empty in
// practice); TenantTokens sets a per-tenant one.
type StoredTopology struct {
	Shards      ShardSource
	Safekeepers SafekeeperSource
	Static      StaticTopology
	Fallback    bool
}

// Storage implements Topology.
func (t StoredTopology) Storage(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (Storage, error) {
	st := Storage(t.Static)
	ts, err := t.Shards.TenantShards(ctx, tenant)
	switch {
	case errors.Is(err, core.ErrNotFound) && t.Fallback:
	case errors.Is(err, core.ErrNotFound):
		return Storage{}, fmt.Errorf("storage_controller has not reported where tenant %s is attached", tenant)
	case err != nil:
		return Storage{}, err
	default:
		st.Pageservers = make([]computespec.Shard, 0, len(ts.Shards))
		for _, sh := range ts.Shards {
			st.Pageservers = append(st.Pageservers, computespec.Shard{
				Number: sh.Number, Count: ts.Count, PageserverID: sh.NodeID, LibpqURL: sh.PageserverURL,
			})
		}
		st.StripeSize = ts.StripeSize
	}
	if t.Safekeepers == nil {
		return st, nil
	}
	sks, err := t.Safekeepers.TimelineSafekeepers(ctx, timeline)
	switch {
	case errors.Is(err, core.ErrNotFound):
	case err != nil:
		return Storage{}, err
	default:
		st.Safekeepers, st.SafekeepersGeneration = sks.Addrs(), sks.Generation
	}
	return st, nil
}

// TenantTokens sets StorageAuthToken on every Storage of Topology to the
// token Mint returns for the tenant: a "tenant" scope storage JWT
// (crypto.Signer.TenantToken), which the pageserver and safekeepers accept
// for that tenant only (../neon pageserver/src/auth.rs and
// safekeeper/src/auth.rs check_permission). compute_ctl hands it to
// PostgreSQL as NEON_AUTH_TOKEN and uses it as the libpq password for
// basebackup and LSN leases (compute_tools/src/compute.rs), so a token
// minted per spec covers that compute's lifetime only if it does not
// expire first.
type TenantTokens struct {
	Topology
	Mint func(tenant pgident.TenantID) (string, error)
}

// Storage implements Topology.
func (t TenantTokens) Storage(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (Storage, error) {
	st, err := t.Topology.Storage(ctx, tenant, timeline)
	if err != nil {
		return Storage{}, err
	}
	tok, err := t.Mint(tenant)
	if err != nil {
		return Storage{}, fmt.Errorf("storage token for tenant %s: %w", tenant, err)
	}
	st.StorageAuthToken = tok
	return st, nil
}
