package core

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
)

// ComputeRuntime materializes endpoint computes: NeonVM in production
// (libs/runtime/neonvm), Docker for local development and CI
// (libs/runtime/docker). A runtime runs compute_ctl, which pulls its
// ComputeSpec from Pigeon (GET /compute/api/v2/computes/{compute_id}/spec,
// architecture §5.1 item 4); the runtime itself knows nothing about the
// spec. Readiness is not the runtime's concern: callers poll compute_ctl's
// /status on HTTPAddr. Each endpoint has at most one compute.
type ComputeRuntime interface {
	// StartCompute ensures a compute for c.EndpointID runs with
	// c.ComputeID. It is idempotent for the same ComputeID; a compute of
	// the endpoint with another ComputeID, or one that has exited, is
	// replaced. It returns once the compute is scheduled, not when
	// Postgres accepts connections.
	StartCompute(ctx context.Context, c ComputeLaunch) (ComputeInstance, error)
	// StopCompute deletes the endpoint's compute. Stopping an endpoint
	// without a compute is not an error. Suspend calls compute_ctl's
	// /terminate before this so the final LSN is known.
	StopCompute(ctx context.Context, endpointID string) error
	// InspectCompute returns the endpoint's compute, or ErrNotFound.
	InspectCompute(ctx context.Context, endpointID string) (ComputeInstance, error)
	// ListComputes returns every compute the runtime manages, so
	// reapers can find computes whose endpoint is idle or gone.
	ListComputes(ctx context.Context) ([]ComputeInstance, error)
	// ResizeCompute changes the CU bounds of the endpoint's running
	// compute computeID without restarting it. It returns once the
	// runtime has accepted the bounds, not when the compute has scaled
	// into them: ComputeInstance.Resizing reports that. It is idempotent,
	// and a no-op when the compute already runs with b. It returns
	// ErrRestartRequired when the compute cannot take b live (the
	// caller restarts it instead), and ErrNotFound when the endpoint has
	// no compute with computeID.
	ResizeCompute(ctx context.Context, endpointID, computeID string, b computeplan.Bounds) error
}

// ErrRestartRequired is returned by ResizeCompute when the new bounds take
// effect only in a new compute.
var ErrRestartRequired = errors.New("restart required")

// ComputeLaunch is what a runtime needs to start a compute.
type ComputeLaunch struct {
	EndpointID string
	ProjectID  string
	BranchID   string
	// ComputeID is fresh for every start; compute_ctl presents it when it
	// pulls the spec.
	ComputeID string
	Bounds    computeplan.Bounds
	// SpecURL is the control-plane base URL compute_ctl pulls its spec
	// from (compute_ctl --control-plane-uri), as reachable from the
	// compute.
	SpecURL string
	// SpecToken is the bearer token for the spec pull
	// (NEON_CONTROL_PLANE_TOKEN in the compute's environment).
	SpecToken string
	// Image overrides the runtime's default compute image; empty uses the
	// default.
	Image string
	// SkipWarmPool disables claiming a pre-booted warm-pool VM for this
	// start (used when a secondary waiter joins an already-starting
	// compute so at most one caller claims from the warm pool).
	SkipWarmPool bool
}

// ErrComputeUnavailable is wrapped by StartCompute when the compute cannot be
// started for a reason retrying will not fix soon, such as a missing image.
var ErrComputeUnavailable = errors.New("compute unavailable")

// ErrTransient is wrapped by a data-plane step (an Anonymizer, for
// example) whose failure a retry may well not see: a lost connection, a
// compute that is shutting down, a serialization failure. Other errors of
// such steps are final.
var ErrTransient = errors.New("transient failure")

// ComputePhase is the runtime's view of a compute, after NeonVM's
// VirtualMachine phases.
type ComputePhase string

const (
	// ComputePhasePending: created, not running yet.
	ComputePhasePending ComputePhase = "pending"
	// ComputePhaseRunning: compute_ctl is running; Postgres may still be
	// starting.
	ComputePhaseRunning ComputePhase = "running"
	// ComputePhaseSucceeded: exited cleanly, e.g. after /terminate.
	ComputePhaseSucceeded ComputePhase = "succeeded"
	// ComputePhaseFailed: exited with an error or was killed.
	ComputePhaseFailed ComputePhase = "failed"
)

// WarmComputePrefix marks compute IDs booted into the NeonVM warm pool
// (compute_ctl starts in Empty state and waits for /configure).
const WarmComputePrefix = "warm-"

// ComputeInstance is a compute as a runtime reports it. Addresses are
// "host:port" strings reachable by the proxy and Pigeon; they are empty
// until the compute has one, and PoolerAddr is empty when the runtime runs
// no PgBouncer.
type ComputeInstance struct {
	EndpointID string
	ProjectID  string
	BranchID   string
	ComputeID  string
	// AuthComputeID is the --compute-id compute_ctl booted with when it
	// differs from ComputeID (a claimed warm-pool VM). Empty means use
	// ComputeID; callers should use AuthID().
	AuthComputeID string
	// WarmClaimed reports that StartCompute claimed a pre-booted warm VM
	// in Empty state, so the caller should push the spec via /configure.
	WarmClaimed bool
	Phase       ComputePhase
	// PostgresAddr is Postgres (:5432), PoolerAddr PgBouncer (:6432),
	// HTTPAddr compute_ctl's external server (:3080).
	PostgresAddr string
	PoolerAddr   string
	HTTPAddr     string
	// SecondaryIP is an additional IP address the compute may originate
	// traffic from (e.g. runner podIP when NeonVM routes over extraNetIP).
	SecondaryIP string
	Image       string
	StartedAt   time.Time
	// Bounds are the CU bounds the compute runs with, zero when the
	// runtime does not track them.
	Bounds computeplan.Bounds
	// Resizing reports that the compute has not yet scaled into its
	// latest bounds (see ResizeCompute).
	Resizing bool
	// Error describes a failed compute.
	Error string
}

// AuthID returns the compute ID that compute_ctl validates in its JWTs.
func (c ComputeInstance) AuthID() string {
	if c.AuthComputeID != "" {
		return c.AuthComputeID
	}
	return c.ComputeID
}
