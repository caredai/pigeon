package control

import (
	"context"
	"errors"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// AttachResult is what NotifyAttach did.
type AttachResult struct {
	// Moved is true when the shards' pageservers or layout changed, and
	// false for a repeated notification.
	Moved bool
	// Operations are the apply_config Operations that push the new
	// pageserver connection info to running computes.
	Operations []core.Operation
}

// NotifyAttach records where storage_controller attached a tenant's
// shards (its notify-attach hook, architecture §5.1) and, if that moved
// them, schedules apply_config for every compute of the tenant's project
// that is starting, active or restarting, read-only ones included: each
// needs the new pageserver_connection_info. Computes started later pull
// it with their spec. All of this commits in one transaction, so once it
// returns nil the change is durable and its delivery is River's job.
//
// storage_controller retries a notification until it gets a 2xx, so a
// repeat must be harmless: one that matches the stored placement
// schedules nothing. The apply_config Operations skip the conflict check
// (they would otherwise fail with ErrLocked behind any Operation on the
// endpoint): an Operation on the same branch, or on the whole project,
// that was scheduled earlier still runs first, and apply_config reads the
// endpoint's state and configuration when it runs, so it is right after a
// start, a restart or a suspend.
//
// A tenant without a project, or of a deleted project, is recorded and
// otherwise ignored.
func (s *Service) NotifyAttach(ctx context.Context, ts core.TenantShards) (AttachResult, error) {
	ts.UpdatedAt = now()
	if err := ts.Validate(); err != nil {
		return AttachResult{}, err
	}
	var out AttachResult
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		out = AttachResult{Operations: []core.Operation{}}
		// The project lock orders this against a compute start: either the
		// start commits first and its endpoint is starting here, or it
		// commits later and its compute pulls the new placement.
		p, err := tx.GetProjectByTenant(ctx, ts.TenantID)
		switch {
		case errors.Is(err, core.ErrNotFound):
		case err != nil:
			return err
		default:
			if p, err = tx.LockProject(ctx, p.ID); err != nil {
				return err
			}
		}
		old, err := tx.GetTenantShards(ctx, ts.TenantID)
		switch {
		case err == nil:
			out.Moved = !old.SamePlacement(&ts)
			if !out.Moved && old.PreferredAZ == ts.PreferredAZ {
				return nil
			}
		case errors.Is(err, core.ErrNotFound):
			out.Moved = true
		default:
			return err
		}
		if err := tx.PutTenantShards(ctx, &ts); err != nil {
			return err
		}
		if !out.Moved || p.ID == "" || p.IsDeleted() {
			return nil
		}
		eps, err := tx.ListEndpoints(ctx, p.ID, "")
		if err != nil {
			return err
		}
		var ops []pendingOp
		for _, e := range eps {
			switch e.State {
			case core.ComputeStarting, core.ComputeActive, core.ComputeRestarting:
				ops = append(ops, newOp(ts.UpdatedAt, p.ID, e.BranchID, e.ID, core.ActionApplyConfig))
			}
		}
		out.Operations, err = s.create(ctx, tx, ops...)
		return err
	})
	if err != nil {
		return AttachResult{}, fmt.Errorf("control: notify-attach of tenant %s: %w", ts.TenantID, err)
	}
	return out, nil
}

// SafekeepersResult is what NotifySafekeepers did.
type SafekeepersResult struct {
	// Changed is true when the notification carried a newer generation
	// than the stored one, and false for a repeat or a stale one.
	Changed bool
	// Operations are the apply_config Operations that push the new
	// safekeepers to running computes of the timeline.
	Operations []core.Operation
}

// NotifySafekeepers records a timeline's safekeepers and membership
// generation as storage_controller reported them (its notify-safekeepers
// hook, architecture §5.1) and, if the generation is newer than the
// stored one, schedules apply_config for every compute that is starting,
// active or restarting on a live branch whose current timeline it is.
// Read-only computes are included: they stream WAL from the safekeepers
// too. All of this commits in one transaction, like NotifyAttach, whose
// reasoning about locks and conflict checks applies unchanged.
//
// storage_controller sends a generation at most once successfully and
// retries until it gets a 2xx, and notifications of one timeline may
// overtake each other, so only a strictly newer generation counts: a
// repeat or an older one changes nothing (compute_hook.rs
// ComputeHookTimeline::update does the same on the sending side).
//
// A timeline without a project, or of a deleted project, is recorded and
// otherwise ignored.
func (s *Service) NotifySafekeepers(ctx context.Context, ts core.TimelineSafekeepers) (SafekeepersResult, error) {
	ts.UpdatedAt = now()
	if err := ts.Validate(); err != nil {
		return SafekeepersResult{}, err
	}
	var out SafekeepersResult
	err := s.store.InTx(ctx, func(tx core.Tx) error {
		out = SafekeepersResult{Operations: []core.Operation{}}
		p, err := tx.GetProjectByTenant(ctx, ts.TenantID)
		switch {
		case errors.Is(err, core.ErrNotFound):
		case err != nil:
			return err
		default:
			if p, err = tx.LockProject(ctx, p.ID); err != nil {
				return err
			}
		}
		old, err := tx.GetTimelineSafekeepers(ctx, ts.TimelineID)
		switch {
		case err == nil:
			if old.Generation >= ts.Generation {
				return nil
			}
		case !errors.Is(err, core.ErrNotFound):
			return err
		}
		out.Changed = true
		if err := tx.PutTimelineSafekeepers(ctx, &ts); err != nil {
			return err
		}
		if p.ID == "" || p.IsDeleted() {
			return nil
		}
		branches, err := tx.ListBranches(ctx, p.ID)
		if err != nil {
			return err
		}
		var ops []pendingOp
		for _, b := range branches {
			if b.CurrentTimelineID != ts.TimelineID {
				continue
			}
			eps, err := tx.ListEndpoints(ctx, p.ID, b.ID)
			if err != nil {
				return err
			}
			for _, e := range eps {
				switch e.State {
				case core.ComputeStarting, core.ComputeActive, core.ComputeRestarting:
					ops = append(ops, newOp(ts.UpdatedAt, p.ID, e.BranchID, e.ID, core.ActionApplyConfig))
				}
			}
		}
		out.Operations, err = s.create(ctx, tx, ops...)
		return err
	})
	if err != nil {
		return SafekeepersResult{}, fmt.Errorf("control: notify-safekeepers of timeline %s: %w", ts.TimelineID, err)
	}
	return out, nil
}

// Placements reads the tenant placements NotifyAttach recorded and the
// timeline safekeepers NotifySafekeepers recorded; compute specs take
// their pageservers and safekeepers from them.
type Placements struct{ store core.Store }

// NewPlacements returns Placements over store.
func NewPlacements(store core.Store) Placements { return Placements{store: store} }

// TenantShards returns where a tenant's shards are attached, or
// core.ErrNotFound if storage_controller has not reported it.
func (p Placements) TenantShards(ctx context.Context, tenant pgident.TenantID) (core.TenantShards, error) {
	var ts core.TenantShards
	err := p.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ts, err = tx.GetTenantShards(ctx, tenant)
		return err
	})
	return ts, err
}

// TimelineSafekeepers returns a timeline's safekeepers, or core.ErrNotFound
// if storage_controller has not reported them.
func (p Placements) TimelineSafekeepers(ctx context.Context, timeline pgident.TimelineID) (core.TimelineSafekeepers, error) {
	var ts core.TimelineSafekeepers
	err := p.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		ts, err = tx.GetTimelineSafekeepers(ctx, timeline)
		return err
	})
	return ts, err
}
