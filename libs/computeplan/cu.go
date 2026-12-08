// Package computeplan holds the pure rules for sizing a compute: compute-unit
// (CU) bounds, the scale-to-zero timeout, and the PostgreSQL and PgBouncer
// parameters Neon derives from the CU bounds (architecture §4.2).
//
// Defaults follow Neon's documentation; an operator can override them through
// Limits. The package has no I/O.
package computeplan

import (
	"errors"
	"fmt"
	"math"
)

// CU is a compute size in compute units. 1 CU = 1 vCPU + 4 GiB RAM, which
// must match the autoscaler-agent's scaling.computeUnit.
type CU float64

// RAMPerCU is the memory of one CU.
const RAMPerCU = 4 << 30

// VCPUsPerCU is the vCPUs of one CU. Metering divides the autoscaler-agent's
// vCPU-seconds by it to get CU-seconds.
const VCPUsPerCU = 1

// RAMBytes is the memory of a compute of size c.
func (c CU) RAMBytes() int64 { return int64(float64(c) * RAMPerCU) }

func (c CU) String() string { return fmt.Sprintf("%g CU", float64(c)) }

// Limits are the platform-wide bounds on compute sizes.
type Limits struct {
	// MinCU is the smallest allowed size.
	MinCU CU
	// MaxAutoscalingCU is the largest size that autoscales.
	MaxAutoscalingCU CU
	// MaxSpan is the largest allowed max_cu - min_cu.
	MaxSpan CU
	// MinFixedCU and MaxFixedCU bound fixed-size computes (min_cu == max_cu,
	// no autoscaling).
	MinFixedCU, MaxFixedCU CU
}

// DefaultLimits are Neon's: autoscaling 0.25–16 CU with a span of at most 8,
// and fixed-size computes from 18 to 56 CU.
var DefaultLimits = Limits{
	MinCU:            0.25,
	MaxAutoscalingCU: 16,
	MaxSpan:          8,
	MinFixedCU:       18,
	MaxFixedCU:       56,
}

// Bounds are a compute's CU bounds.
type Bounds struct {
	Min, Max CU
}

// IsFixedSize reports whether b is a fixed-size compute larger than any
// autoscaling one.
func (b Bounds) IsFixedSize(l Limits) bool { return b.Min == b.Max && b.Max > l.MaxAutoscalingCU }

// ErrInvalidBounds wraps every CU bounds validation error.
var ErrInvalidBounds = errors.New("invalid compute size")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidBounds, fmt.Sprintf(format, args...))
}

// ValidSize reports whether c is a size Neon offers: 0.25, 0.5, or a whole
// number of CU.
func ValidSize(c CU) bool { return validSize(c) }

func validSize(c CU) bool {
	if c == 0.25 || c == 0.5 {
		return true
	}
	return c >= 1 && float64(c) == math.Trunc(float64(c))
}

// Validate checks b against l: both sizes valid, min ≤ max, and either an
// autoscaling range within MaxAutoscalingCU and MaxSpan, or a fixed size
// between MinFixedCU and MaxFixedCU.
func (b Bounds) Validate(l Limits) error {
	if !validSize(b.Min) || !validSize(b.Max) {
		return invalid("sizes must be 0.25, 0.5 or a whole number of CU, got %v–%v", b.Min, b.Max)
	}
	if b.Min < l.MinCU {
		return invalid("min_cu %v is below %v", b.Min, l.MinCU)
	}
	if b.Min > b.Max {
		return invalid("min_cu %v is above max_cu %v", b.Min, b.Max)
	}
	if b.Max <= l.MaxAutoscalingCU {
		if b.Max-b.Min > l.MaxSpan {
			return invalid("max_cu - min_cu is %v, above %v", b.Max-b.Min, l.MaxSpan)
		}
		return nil
	}
	if b.Min != b.Max {
		return invalid("computes above %v are fixed-size: min_cu must equal max_cu", l.MaxAutoscalingCU)
	}
	if b.Max < l.MinFixedCU || b.Max > l.MaxFixedCU {
		return invalid("fixed-size computes are %v–%v, got %v", l.MinFixedCU, l.MaxFixedCU, b.Max)
	}
	return nil
}
