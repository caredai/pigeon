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

// Placements reads the tenant placements NotifyAttach recorded; compute
// specs take their pageservers from them.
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
