package hook

import (
	"context"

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

// Topology locates a timeline's storage. storage_controller pushes it with
// notify-attach and notify-safekeepers (architecture §5.1 item 2); until
// Pigeon persists those, StaticTopology serves single-pageserver setups.
type Topology interface {
	Storage(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID) (Storage, error)
}

// StaticTopology places every tenant on the same unsharded storage.
type StaticTopology Storage

// Storage implements Topology.
func (t StaticTopology) Storage(context.Context, pgident.TenantID, pgident.TimelineID) (Storage, error) {
	return Storage(t), nil
}
