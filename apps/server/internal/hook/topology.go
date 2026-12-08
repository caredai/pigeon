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

// StoredTopology takes each tenant's pageservers from the placement
// storage_controller reported with notify-attach (architecture §5.1). The
// safekeepers and the storage token still come from Static: Pigeon does
// not consume notify-safekeepers. A tenant with no placement yet gets
// Static's pageservers if Fallback is set, and an error otherwise (the
// spec pull answers 503, apply_config retries).
type StoredTopology struct {
	Shards   ShardSource
	Static   StaticTopology
	Fallback bool
}

// Storage implements Topology.
func (t StoredTopology) Storage(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (Storage, error) {
	st := Storage(t.Static)
	ts, err := t.Shards.TenantShards(ctx, tenant)
	switch {
	case errors.Is(err, core.ErrNotFound) && t.Fallback:
		return st, nil
	case errors.Is(err, core.ErrNotFound):
		return Storage{}, fmt.Errorf("storage_controller has not reported where tenant %s is attached", tenant)
	case err != nil:
		return Storage{}, err
	}
	st.Pageservers = make([]computespec.Shard, 0, len(ts.Shards))
	for _, sh := range ts.Shards {
		st.Pageservers = append(st.Pageservers, computespec.Shard{
			Number: sh.Number, Count: ts.Count, PageserverID: sh.NodeID, LibpqURL: sh.PageserverURL,
		})
	}
	st.StripeSize = ts.StripeSize
	return st, nil
}
