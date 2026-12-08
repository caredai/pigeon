package core

import (
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
)

// EndpointType is the compute's role on its branch.
type EndpointType string

const (
	// EndpointReadWrite is the branch's primary; at most one per branch.
	EndpointReadWrite EndpointType = "read_write"
	// EndpointReadOnly is a read replica.
	EndpointReadOnly EndpointType = "read_only"
)

// ComputeState is the lifecycle state of an endpoint's compute
// (architecture §4.4).
type ComputeState string

const (
	ComputeInit       ComputeState = "init"
	ComputeStarting   ComputeState = "starting"
	ComputeActive     ComputeState = "active"
	ComputeSuspending ComputeState = "suspending"
	ComputeIdle       ComputeState = "idle"
	ComputeRestarting ComputeState = "restarting"
	ComputeFailed     ComputeState = "failed"
)

var computeTransitions = map[ComputeState][]ComputeState{
	ComputeInit:       {ComputeStarting},
	ComputeStarting:   {ComputeActive, ComputeFailed, ComputeSuspending},
	ComputeActive:     {ComputeSuspending, ComputeRestarting, ComputeFailed},
	ComputeSuspending: {ComputeIdle, ComputeFailed},
	ComputeIdle:       {ComputeStarting},
	ComputeRestarting: {ComputeActive, ComputeFailed, ComputeSuspending},
	ComputeFailed:     {ComputeStarting, ComputeSuspending},
}

// CanTransition reports whether a compute may move from s to next.
func (s ComputeState) CanTransition(next ComputeState) bool {
	for _, t := range computeTransitions[s] {
		if t == next {
			return true
		}
	}
	return false
}

// IsRunning reports whether a compute counts toward max_active_computes (for
// non-default branches). A failed compute is not counted, but its VM may
// still exist: it keeps its ComputeID until the reaper moves it through
// suspending to idle.
func (s ComputeState) IsRunning() bool {
	switch s {
	case ComputeStarting, ComputeActive, ComputeRestarting, ComputeSuspending:
		return true
	}
	return false
}

// Endpoint is a compute endpoint of a branch. Generation increases on every
// state change; writers compare-and-swap on it, so a suspend that raced with
// a wake-up loses. ComputeID is fresh for every start, and callbacks from
// compute_ctl that name an older ComputeID are rejected.
type Endpoint struct {
	ID        string
	ProjectID string
	BranchID  string
	Type      EndpointType
	Bounds    computeplan.Bounds
	// SuspendTimeoutSeconds is the raw setting: 0 default, -1 never.
	SuspendTimeoutSeconds int64
	// PgSettings are the user's postgresql.conf settings, from
	// computeplan.UserSettings; nil when there are none.
	PgSettings map[string]string
	State      ComputeState
	Generation uint64
	// ComputeID is fresh for every start; empty while idle.
	ComputeID     string
	ImageVersion  string
	LastStartedAt time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Transition moves the compute to next, bumps the generation, and returns
// the new generation. computeID must be non-empty when entering starting and
// is cleared when entering idle.
func (e *Endpoint) Transition(next ComputeState, computeID string, now time.Time) (uint64, error) {
	if !e.State.CanTransition(next) {
		return e.Generation, fmt.Errorf("core: endpoint %s: cannot go from %s to %s", e.ID, e.State, next)
	}
	switch next {
	case ComputeStarting, ComputeRestarting:
		if computeID == "" {
			return e.Generation, fmt.Errorf("core: endpoint %s: %s needs a compute ID", e.ID, next)
		}
		e.ComputeID = computeID
		e.LastStartedAt = now
	case ComputeIdle:
		e.ComputeID = ""
	}
	e.State = next
	e.Generation++
	e.UpdatedAt = now
	return e.Generation, nil
}

// IsCurrentCompute reports whether a spec request or callback from
// computeID refers to the compute that is running now.
func (e *Endpoint) IsCurrentCompute(computeID string) bool {
	return computeID != "" && computeID == e.ComputeID
}
