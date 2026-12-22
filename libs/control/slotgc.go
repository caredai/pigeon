package control

import (
	"context"
	"errors"
	"time"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
)

// DefaultSlotIdleTimeout is how long an inactive logical replication slot may
// sit unused before Pigeon drops it (40 h, matching Neon's guardrail).
const DefaultSlotIdleTimeout = 40 * time.Hour

// dropPendingSlots drops inherited or stale logical replication slots when a
// primary compute starts on a timeline flagged with DropSlotsPending.
func (c *Computes) dropPendingSlots(ctx context.Context, ep core.Endpoint, inst core.ComputeInstance) {
	var (
		tlID    pgident.TimelineID
		pending bool
	)
	err := c.store.ReadTx(ctx, func(tx core.Tx) error {
		b, err := tx.GetBranch(ctx, ep.BranchID)
		if err != nil {
			return err
		}
		tl, err := tx.GetTimeline(ctx, b.CurrentTimelineID)
		if err != nil {
			return err
		}
		tlID, pending = tl.ID, tl.DropSlotsPending
		return nil
	})
	if err != nil || !pending {
		return
	}
	if err := c.cfg.SlotCleaner.DropAllSlots(ctx, inst); err != nil {
		c.cfg.Log.WarnContext(ctx, "control: failed to drop pending replication slots",
			"endpoint_id", ep.ID, "timeline_id", tlID.String(), "err", err)
		return
	}
	if err := c.store.InTx(ctx, func(tx core.Tx) error {
		return tx.SetTimelineDropSlotsPending(ctx, tlID, false)
	}); err != nil {
		c.cfg.Log.WarnContext(ctx, "control: failed to clear drop_slots_pending",
			"endpoint_id", ep.ID, "timeline_id", tlID.String(), "err", err)
	}
}

// CleanInactiveSlots enforces the 40h inactive logical replication slot
// guardrail across both running and suspended computes:
//   - Active primary computes of logical_replication projects: invokes
//     SlotCleaner.DropInactiveSlots(ctx, inst, SlotIdleTimeout).
//   - Idle (suspended) primary computes of logical_replication projects whose
//     compute has been idle for at least SlotIdleTimeout: marks their branch's
//     current timeline with DropSlotsPending so stale slots are dropped the
//     moment the compute next starts.
func (s *Sweeper) CleanInactiveSlots(ctx context.Context) (int, error) {
	idleFor := s.cfg.SlotIdleTimeout
	if idleFor <= 0 {
		idleFor = DefaultSlotIdleTimeout
	}
	at := s.cfg.Now()
	cutoff := at.Add(-idleFor)

	var active, idle []core.Endpoint
	err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
		var err error
		if active, err = tx.ListEndpointsByState(ctx, []core.ComputeState{core.ComputeActive}, s.cfg.BatchSize); err != nil {
			return err
		}
		idle, err = tx.ListEndpointsByState(ctx, []core.ComputeState{core.ComputeIdle}, s.cfg.BatchSize)
		return err
	})
	if err != nil {
		return 0, err
	}

	cleaned := 0
	var errs []error
	projLogical := map[string]bool{}
	isLogical := func(projectID string) (bool, error) {
		if v, ok := projLogical[projectID]; ok {
			return v, nil
		}
		var v bool
		err := s.svc.store.ReadTx(ctx, func(tx core.Tx) error {
			p, err := tx.GetProject(ctx, projectID)
			if err != nil {
				return err
			}
			v = !p.IsDeleted() && p.LogicalReplication
			return nil
		})
		if errors.Is(err, core.ErrNotFound) {
			projLogical[projectID] = false
			return false, nil
		}
		if err != nil {
			return false, err
		}
		projLogical[projectID] = v
		return v, nil
	}

	if s.cfg.SlotCleaner != nil && s.runtime != nil {
		for _, ep := range active {
			if ep.Type != core.EndpointReadWrite {
				continue
			}
			ok, err := isLogical(ep.ProjectID)
			if err != nil || !ok {
				if err != nil {
					errs = append(errs, err)
				}
				continue
			}
			inst, err := s.runtime.InspectCompute(ctx, ep.ID)
			if err != nil || inst.Phase != core.ComputePhaseRunning || inst.PostgresAddr == "" {
				continue
			}
			if err := s.cfg.SlotCleaner.DropInactiveSlots(ctx, inst, idleFor); err != nil {
				errs = append(errs, err)
				continue
			}
			cleaned++
		}
	}

	for _, ep := range idle {
		if ep.Type != core.EndpointReadWrite || ep.UpdatedAt.After(cutoff) {
			continue
		}
		ok, err := isLogical(ep.ProjectID)
		if err != nil || !ok {
			if err != nil {
				errs = append(errs, err)
			}
			continue
		}
		flagged := false
		err = s.svc.store.InTx(ctx, func(tx core.Tx) error {
			b, err := tx.GetBranch(ctx, ep.BranchID)
			if err != nil {
				return err
			}
			tl, err := tx.GetTimeline(ctx, b.CurrentTimelineID)
			if err != nil {
				return err
			}
			if tl.DropSlotsPending {
				return nil
			}
			flagged = true
			return tx.SetTimelineDropSlotsPending(ctx, tl.ID, true)
		})
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			errs = append(errs, err)
			continue
		}
		if flagged {
			cleaned++
		}
	}
	return cleaned, errors.Join(errs...)
}
