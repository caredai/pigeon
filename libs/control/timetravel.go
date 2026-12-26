package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/caredai/pigeon/libs/computeplan"
	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// ErrWrongLsnOrTimestamp: a Time Travel connection asked for an LSN or
// timestamp outside the history storage still holds, or in the future.
// The hook maps it onto the proxy's WRONG_LSN_OR_TIMESTAMP reason.
var ErrWrongLsnOrTimestamp = errors.New("wrong lsn or timestamp")

// TimeTravelBounds are the fixed CU of every Time Travel compute.
var TimeTravelBounds = computeplan.Bounds{Min: core.TimeTravelComputeBounds, Max: core.TimeTravelComputeBounds}

// TimeTravelTarget is the point in a branch's history a Time Travel
// connection reads: an LSN, or else a timestamp.
type TimeTravelTarget struct {
	Lsn       pgident.Lsn
	Timestamp time.Time
}

// WakeTimeTravel returns a ready read-only compute that serves
// endpointID's branch as of target (the proxy's neon_lsn and
// neon_timestamp options, architecture §4.4). The compute runs beside the
// endpoint's own one, under core.TimeTravelRuntimeKey, and the sweeper
// stops it once it is idle (Sweeper.ReapTimeTravel). A timestamp resolves
// to the last commit at or before it. A target outside the readable
// history returns ErrWrongLsnOrTimestamp. Concurrent calls for the same
// point share one wake-up.
func (c *Computes) WakeTimeTravel(ctx context.Context, endpointID string, target TimeTravelTarget) (Wake, error) {
	if c.cfg.History == nil {
		return Wake{}, fmt.Errorf("%w: time travel is not available", ErrWrongLsnOrTimestamp)
	}
	var (
		ep   core.Endpoint
		p    core.Project
		b    core.Branch
		anon core.Anonymization
	)
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if ep, err = tx.GetEndpoint(ctx, endpointID); err != nil {
			return err
		}
		if p, err = tx.GetProject(ctx, ep.ProjectID); err != nil {
			return err
		}
		if b, err = tx.GetBranch(ctx, ep.BranchID); err != nil || b.Kind != core.BranchAnonymized {
			return err
		}
		anon, err = tx.GetAnonymization(ctx, b.ID)
		return err
	})
	if err != nil {
		return Wake{}, err
	}
	if err := checkProject(&p); err != nil {
		return Wake{}, err
	}
	if b.Kind == core.BranchAnonymized && (anon.State != core.AnonymizationAnonymized || !anon.MaskedLsn.IsValid()) {
		// Its history before the masking holds the unmasked data.
		return Wake{}, fmt.Errorf("%w: anonymized branch %s is %s; time travel needs a finished masking run", ErrWrongLsnOrTimestamp, b.ID, anon.State)
	}
	if b.Archived {
		// Storage answers history questions only about unarchived
		// timelines.
		if err := c.unarchiveBranch(ctx, &p, &b); err != nil {
			return Wake{}, err
		}
	}
	timeline := b.CurrentTimelineID
	lsn, err := c.resolveTarget(ctx, p.TenantID, timeline, target)
	if err != nil {
		return Wake{}, err
	}
	if b.Kind == core.BranchAnonymized && lsn < anon.MaskedLsn {
		return Wake{}, fmt.Errorf("%w: anonymized branch %s holds unmasked data before LSN %s", ErrWrongLsnOrTimestamp, b.ID, anon.MaskedLsn)
	}
	key := core.TimeTravelRuntimeKey(ep.ID, timeline, lsn)

	c.mu.Lock()
	f, ok := c.ttFlights[key]
	if !ok {
		f = &wakeFlight{done: make(chan struct{})}
		c.ttFlights[key] = f
		go func() {
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.cfg.WakeTimeout)
			defer cancel()
			f.res, f.err = c.wakeTimeTravel(wctx, ep, timeline, lsn)
			c.mu.Lock()
			delete(c.ttFlights, key)
			c.mu.Unlock()
			close(f.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.res, f.err
	case <-ctx.Done():
		return Wake{}, ctx.Err()
	}
}

// resolveTarget turns target into an LSN of timeline and checks that a
// compute can read the timeline there.
func (c *Computes) resolveTarget(ctx context.Context, tenant pgident.TenantID, timeline pgident.TimelineID, target TimeTravelTarget) (pgident.Lsn, error) {
	lsn := target.Lsn
	if !lsn.IsValid() {
		if target.Timestamp.IsZero() {
			return 0, fmt.Errorf("%w: neither an LSN nor a timestamp", ErrWrongLsnOrTimestamp)
		}
		if target.Timestamp.After(now()) {
			return 0, fmt.Errorf("%w: timestamp %s is in the future", ErrWrongLsnOrTimestamp, target.Timestamp.Format(time.RFC3339))
		}
		at, err := c.cfg.History.LsnByTimestamp(ctx, tenant, timeline, target.Timestamp)
		if err != nil {
			return 0, historyErr(err)
		}
		switch at.Kind {
		case core.LsnPresent, core.LsnFuture:
			lsn = at.Lsn
		default:
			return 0, fmt.Errorf("%w: timestamp %s is older than the history kept", ErrWrongLsnOrTimestamp, target.Timestamp.Format(time.RFC3339))
		}
	}
	low, last, err := c.cfg.History.ReadableLsns(ctx, tenant, timeline)
	if err != nil {
		return 0, historyErr(err)
	}
	if lsn < low || lsn > last {
		return 0, fmt.Errorf("%w: LSN %s is outside the readable history %s to %s", ErrWrongLsnOrTimestamp, lsn, low, last)
	}
	return lsn, nil
}

// historyErr maps a HistoryReader error: storage trouble may pass on
// retry, anything else means the request cannot be served.
func historyErr(err error) error {
	if errors.Is(err, core.ErrStorageUnavailable) {
		return fmt.Errorf("%w: %w", ErrComputeNotReady, err)
	}
	if errors.Is(err, core.ErrNotFound) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrWrongLsnOrTimestamp, err)
}

func (c *Computes) wakeTimeTravel(ctx context.Context, ep core.Endpoint, timeline pgident.TimelineID, lsn pgident.Lsn) (Wake, error) {
	tt, cold, err := c.timeTravelRow(ctx, ep, timeline, lsn)
	if err != nil {
		return Wake{}, err
	}
	inst, err := c.runtime.InspectCompute(ctx, tt.RuntimeKey)
	switch {
	case err == nil && inst.ComputeID == tt.ComputeID && inst.Phase == core.ComputePhaseRunning && inst.PostgresAddr != "":
		return Wake{Endpoint: ep, Compute: inst}, nil
	case err != nil && !errors.Is(err, core.ErrNotFound):
		return Wake{}, fmt.Errorf("%w: inspect %s: %w", ErrComputeNotReady, tt.RuntimeKey, err)
	}
	launch := core.ComputeLaunch{
		EndpointID: tt.RuntimeKey, ProjectID: tt.ProjectID, BranchID: tt.BranchID, ComputeID: tt.ComputeID,
		Bounds: TimeTravelBounds, SpecURL: c.cfg.SpecURL, Image: c.cfg.Image,
		SkipWarmPool: !cold,
	}
	if c.cfg.SpecToken != nil {
		tok, err := c.cfg.SpecToken(tt.ComputeID)
		if err != nil {
			return Wake{}, fmt.Errorf("control: spec token for %s: %w", tt.ComputeID, err)
		}
		launch.SpecToken = tok
	}
	inst, err = c.runtime.StartCompute(ctx, launch)
	if err == nil && inst.WarmClaimed && c.cfg.Configure != nil {
		var cc ComputeConfig
		if cc, err = c.ComputeConfig(ctx, tt.ComputeID); err == nil {
			err = c.cfg.Configure(ctx, inst, cc)
		}
	}
	if err == nil {
		var failed bool
		inst, failed, err = c.pollReady(ctx, tt.RuntimeKey, tt.ComputeID, inst)
		if !failed && err == nil {
			return Wake{Endpoint: ep, Compute: inst, Cold: true}, nil
		}
		if !failed {
			return Wake{}, err
		}
	} else if !errors.Is(err, core.ErrComputeUnavailable) {
		return Wake{}, fmt.Errorf("%w: start %s: %w", ErrComputeNotReady, tt.RuntimeKey, err)
	}
	// The compute failed: remove it and its row, so the next attempt
	// starts a fresh one.
	c.cfg.Log.Warn("time travel compute failed", "endpoint_id", ep.ID, "compute_id", tt.ComputeID, "lsn", lsn, "cold", cold, "err", err)
	_ = c.runtime.StopCompute(ctx, tt.RuntimeKey)
	_ = c.store.InTx(ctx, func(tx core.Tx) error { return tx.DeleteTimeTravelCompute(ctx, tt.ComputeID) })
	return Wake{}, fmt.Errorf("%w: time travel compute %s: %w", ErrComputeNotReady, tt.ComputeID, err)
}

// timeTravelRow returns the row of ep's compute at lsn of timeline,
// creating it if there is none; created reports the latter.
func (c *Computes) timeTravelRow(ctx context.Context, ep core.Endpoint, timeline pgident.TimelineID, lsn pgident.Lsn) (core.TimeTravelCompute, bool, error) {
	for range 2 {
		var (
			tt      core.TimeTravelCompute
			created bool
		)
		err := c.store.InTx(ctx, func(tx core.Tx) error {
			var err error
			tt, err = tx.GetTimeTravelComputeAt(ctx, ep.ID, timeline, lsn)
			if !errors.Is(err, core.ErrNotFound) {
				return err
			}
			capN := c.cfg.MaxTimeTravelPerProject
			if capN == 0 {
				capN = DefaultMaxTimeTravelPerProject
			}
			if capN > 0 {
				n, err := tx.CountProjectTimeTravelComputes(ctx, ep.ProjectID)
				if err != nil {
					return err
				}
				if n >= capN {
					return limitf("project %s already has %d active time travel computes", ep.ProjectID, n)
				}
			}
			tt = core.TimeTravelCompute{
				ComputeID: newComputeID(), EndpointID: ep.ID, ProjectID: ep.ProjectID, BranchID: ep.BranchID,
				TimelineID: timeline, Lsn: lsn, RuntimeKey: core.TimeTravelRuntimeKey(ep.ID, timeline, lsn), CreatedAt: now(),
			}
			created = true
			return tx.CreateTimeTravelCompute(ctx, &tt)
		})
		if errors.Is(err, core.ErrAlreadyExists) {
			continue // another replica created it: read it
		}
		return tt, created, err
	}
	return core.TimeTravelCompute{}, false, fmt.Errorf("%w: time travel compute of %s at %s changed during wake-up", ErrComputeBusy, ep.ID, lsn)
}

// timeTravelConfig returns the configuration of the Time Travel compute
// with computeID; notFound is returned if there is none.
func (c *Computes) timeTravelConfig(ctx context.Context, tx core.Tx, computeID string, notFound error) (ComputeConfig, error) {
	tt, err := tx.GetTimeTravelCompute(ctx, computeID)
	if errors.Is(err, core.ErrNotFound) {
		return ComputeConfig{}, notFound
	}
	if err != nil {
		return ComputeConfig{}, err
	}
	ep, err := tx.GetEndpoint(ctx, tt.EndpointID)
	if err != nil {
		return ComputeConfig{}, err
	}
	out, err := c.loadConfig(ctx, tx, ep)
	if err != nil {
		return ComputeConfig{}, err
	}
	out.Branch.CurrentTimelineID = tt.TimelineID
	out.Endpoint.ComputeID = tt.ComputeID
	out.Endpoint.Bounds = TimeTravelBounds
	out.StaticLsn = tt.Lsn
	out.InheritedData = false
	// The sweeper stops it; compute_ctl never suspends itself.
	out.SuspendTimeoutSeconds = int64(computeplan.SuspendDisabled)
	out.Settings = computeplan.PostgresSettings(TimeTravelBounds, c.cfg.ComputeLimits)
	out.PgBouncer = computeplan.PgBouncerSettings(TimeTravelBounds)
	// Like Neon, Time Travel computes export no tenant telemetry.
	out.LogsExportHost = ""
	return out, nil
}
