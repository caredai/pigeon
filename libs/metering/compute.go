package metering

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
)

// Defaults for the zero fields of ComputeReporterConfig.
const (
	DefaultComputeUsageWindow   = time.Minute
	DefaultComputeUsageLookback = 10
)

// computeUsageKeyPrefix sets the reporter's idempotency keys apart from the
// autoscaler-agent's (UUIDs).
const computeUsageKeyPrefix = "pigeon-runtime/"

// ComputeReporterConfig configures a ComputeReporter.
type ComputeReporterConfig struct {
	Store   core.Store
	Runtime core.ComputeRuntime
	// Window is the length of one reported interval; windows are aligned
	// to the Unix epoch.
	Window time.Duration
	// Lookback is how many past windows every run reports, so a run that
	// was missed (a leader change, a slow tick) loses nothing as long as
	// the compute still runs. Repeats are dropped by idempotency key.
	Lookback int
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Now defaults to time.Now.
	Now func() time.Time
}

// ComputeReporter stands in for the autoscaler-agent on a runtime that has
// none (Docker): it reports effective_compute_seconds for every running
// compute into the same usage samples the agent's pushes feed (architecture
// §5.1 item 6). The runtime does not autoscale: a container gets the
// endpoint's maximum CU (docker.Config.EnforceLimits caps it there), so a
// compute counts at that size for the whole time it runs, as the agent
// bills what a VM is allocated.
//
// Each run reports, per running compute, the last Lookback closed windows
// it was running in, clipped to the compute's start. A window is keyed by
// compute ID and window start, so it is stored once however many runs
// report it; the part of a window after the last run before a compute
// stops is not reported.
//
// A compute counts when it is the current compute of a live endpoint (at
// the endpoint's maximum CU) or a Time Travel compute (at its fixed size,
// on its runtime key, which the store resolves to its endpoint). Other
// computes, such as the temporary ones of anonymization and schema-only
// branches, resolve to no endpoint and are not counted, as with the agent.
type ComputeReporter struct {
	cfg ComputeReporterConfig
}

// NewComputeReporter checks cfg and returns a ComputeReporter.
func NewComputeReporter(cfg ComputeReporterConfig) (*ComputeReporter, error) {
	if cfg.Store == nil || cfg.Runtime == nil {
		return nil, errors.New("metering: Store and Runtime are required")
	}
	if cfg.Window < 0 || cfg.Lookback < 0 {
		return nil, errors.New("metering: Window and Lookback must not be negative")
	}
	if cfg.Window == 0 {
		cfg.Window = DefaultComputeUsageWindow
	}
	if cfg.Lookback == 0 {
		cfg.Lookback = DefaultComputeUsageLookback
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &ComputeReporter{cfg: cfg}, nil
}

// Run reports the closed windows of the running computes and returns how
// many samples it stored (repeats not counted).
func (r *ComputeReporter) Run(ctx context.Context) (int, error) {
	now := r.cfg.Now().UTC()
	computes, err := r.cfg.Runtime.ListComputes(ctx)
	if err != nil {
		return 0, err
	}
	var running []core.ComputeInstance
	for _, c := range computes {
		if c.Phase == core.ComputePhaseRunning && c.ComputeID != "" && c.EndpointID != "" && !c.StartedAt.IsZero() {
			running = append(running, c)
		}
	}
	if len(running) == 0 {
		return 0, nil
	}
	sizes := make([]computeplan.CU, len(running))
	err = r.cfg.Store.ReadTx(ctx, func(tx core.Tx) error {
		for i, c := range running {
			if sizes[i], err = computeSize(ctx, tx, c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	end := now.Truncate(r.cfg.Window)
	var samples []core.UsageSample
	counted := 0
	for i, c := range running {
		if sizes[i] <= 0 {
			continue
		}
		counted++
		samples = append(samples, windowSamples(c, sizes[i], end, r.cfg.Window, r.cfg.Lookback)...)
	}
	if len(samples) == 0 {
		return 0, nil
	}
	inserted := 0
	err = r.cfg.Store.InTx(ctx, func(tx core.Tx) error {
		inserted, err = tx.InsertUsageSamples(ctx, samples, now)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("metering: store compute usage: %w", err)
	}
	r.cfg.Log.DebugContext(ctx, "compute usage reported", "computes", counted, "samples", len(samples), "inserted", inserted)
	return inserted, nil
}

// computeSize is the CU c counts at, or 0 when it does not count.
func computeSize(ctx context.Context, tx core.Tx, c core.ComputeInstance) (computeplan.CU, error) {
	e, err := tx.GetEndpointByComputeID(ctx, c.ComputeID)
	switch {
	case err == nil:
		if e.ID != c.EndpointID {
			return 0, nil
		}
		return e.Bounds.Max, nil
	case !errors.Is(err, core.ErrNotFound):
		return 0, err
	}
	tt, err := tx.GetTimeTravelCompute(ctx, c.ComputeID)
	switch {
	case err == nil:
		if tt.RuntimeKey != c.EndpointID {
			return 0, nil
		}
		return core.TimeTravelComputeBounds, nil
	case errors.Is(err, core.ErrNotFound):
		return 0, nil
	}
	return 0, err
}

// windowSamples are c's samples for the lookback windows that end at or
// before end.
func windowSamples(c core.ComputeInstance, cu computeplan.CU, end time.Time, window time.Duration, lookback int) []core.UsageSample {
	var out []core.UsageSample
	for i := lookback; i >= 1; i-- {
		ws := end.Add(-time.Duration(i) * window)
		we := ws.Add(window)
		start := ws
		if c.StartedAt.After(start) {
			start = c.StartedAt.UTC()
		}
		if !start.Before(we) {
			continue
		}
		value := int64(math.Round(float64(cu) * computeplan.VCPUsPerCU * we.Sub(start).Seconds()))
		if value <= 0 {
			continue
		}
		out = append(out, core.UsageSample{
			Source:         core.UsageSourceAutoscaler,
			IdempotencyKey: computeUsageKeyPrefix + c.ComputeID + "/" + strconv.FormatInt(ws.Unix(), 10),
			Metric:         core.MetricEffectiveComputeSeconds,
			EndpointID:     c.EndpointID,
			StartTime:      start,
			At:             we,
			Value:          value,
		})
	}
	return out
}
