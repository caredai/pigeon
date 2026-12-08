package computeplan

import (
	"errors"
	"fmt"
	"time"
)

// Scale-to-zero timeout values, in seconds (Neon's suspend_timeout_seconds).
const (
	// SuspendDefault (0) asks for the default timeout.
	SuspendDefault = 0
	// SuspendDisabled (-1) turns scale to zero off.
	SuspendDisabled = -1

	DefaultSuspendSeconds = 300
	MinSuspendSeconds     = 60
	MaxSuspendSeconds     = 604800 // one week
)

// ErrInvalidSuspendTimeout wraps every suspend timeout validation error.
var ErrInvalidSuspendTimeout = errors.New("invalid suspend_timeout_seconds")

// SuspendPolicy is the resolved scale-to-zero setting of a compute.
type SuspendPolicy struct {
	// Enabled is false when the compute never suspends.
	Enabled bool
	// After is the idle time before suspension, when Enabled.
	After time.Duration
}

// ResolveSuspendTimeout validates seconds for a compute with bounds b and
// returns the effective policy: 0 means DefaultSuspendSeconds, -1 disables
// suspension, other values must be within MinSuspendSeconds..MaxSuspendSeconds.
// Fixed-size computes must use -1.
func ResolveSuspendTimeout(seconds int64, b Bounds, l Limits) (SuspendPolicy, error) {
	if b.IsFixedSize(l) && seconds != SuspendDisabled {
		return SuspendPolicy{}, fmt.Errorf("%w: fixed-size computes (above %v) must disable suspension (-1)", ErrInvalidSuspendTimeout, l.MaxAutoscalingCU)
	}
	switch {
	case seconds == SuspendDisabled:
		return SuspendPolicy{}, nil
	case seconds == SuspendDefault:
		return SuspendPolicy{Enabled: true, After: DefaultSuspendSeconds * time.Second}, nil
	case seconds >= MinSuspendSeconds && seconds <= MaxSuspendSeconds:
		return SuspendPolicy{Enabled: true, After: time.Duration(seconds) * time.Second}, nil
	default:
		return SuspendPolicy{}, fmt.Errorf("%w: %d is not -1, 0, or %d–%d", ErrInvalidSuspendTimeout, seconds, MinSuspendSeconds, MaxSuspendSeconds)
	}
}
