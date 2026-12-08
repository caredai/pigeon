package core

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/caredai/pigeon/libs/pgident"
)

// TimeTravelCompute is a read-only compute at a fixed LSN of an endpoint's
// branch, started when the proxy asks for a connection with neon_lsn or
// neon_timestamp (architecture §4.4). It runs beside the endpoint's own
// compute under RuntimeKey, never changes, and is stopped after a short
// idle period. One exists per endpoint, timeline and LSN.
type TimeTravelCompute struct {
	ComputeID  string
	EndpointID string
	ProjectID  string
	BranchID   string
	TimelineID pgident.TimelineID
	Lsn        pgident.Lsn
	// RuntimeKey is the endpoint ID the runtime knows the compute by
	// (TimeTravelRuntimeKey).
	RuntimeKey string
	CreatedAt  time.Time
}

// TimeTravelRuntimeKey names the runtime instance of the Time Travel
// compute of endpointID at lsn of timeline: the endpoint ID, "-tt-" and
// 12 hex digits of a hash of the timeline and LSN. It stays a valid
// endpoint ID (lowercase, digits and dashes) and short enough for runtime
// object names and labels.
func TimeTravelRuntimeKey(endpointID string, timeline pgident.TimelineID, lsn pgident.Lsn) string {
	sum := sha256.Sum256([]byte(timeline.String() + "/" + strconv.FormatUint(uint64(lsn), 16)))
	return endpointID + "-tt-" + hex.EncodeToString(sum[:6])
}

// TimeTravelComputeBounds are the fixed CU of a Time Travel compute.
const TimeTravelComputeBounds = 0.5
