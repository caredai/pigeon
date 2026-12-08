package store

import (
	"context"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// GetTimelineSafekeepers implements core.Tx.
func (t *Tx) GetTimelineSafekeepers(ctx context.Context, timeline pgident.TimelineID) (core.TimelineSafekeepers, error) {
	rows, err := t.q.GetTimelineSafekeepers(ctx, timeline.String())
	if err != nil {
		return core.TimelineSafekeepers{}, mapErr(err, "safekeepers of timeline %s", timeline)
	}
	if len(rows) == 0 {
		return core.TimelineSafekeepers{}, fmt.Errorf("store: safekeepers of timeline %s: %w", timeline, core.ErrNotFound)
	}
	first := rows[0]
	tenant, err := pgident.ParseTenantID(first.TenantID)
	if err != nil {
		return core.TimelineSafekeepers{}, fmt.Errorf("store: safekeepers of timeline %s: %w", timeline, err)
	}
	ts := core.TimelineSafekeepers{
		TenantID:    tenant,
		TimelineID:  timeline,
		Generation:  uint32(first.Generation), //nolint:gosec // CHECK: below 2^32
		Safekeepers: make([]core.TimelineSafekeeper, 0, len(rows)),
		UpdatedAt:   first.UpdatedAt.UTC(),
	}
	for _, r := range rows {
		ts.Safekeepers = append(ts.Safekeepers, core.TimelineSafekeeper{
			NodeID: uint64(r.NodeID), //nolint:gosec // CHECK: positive
			Addr:   r.Addr,
		})
	}
	return ts, nil
}

// PutTimelineSafekeepers implements core.Tx: it deletes the timeline's
// rows and inserts one per safekeeper.
func (t *Tx) PutTimelineSafekeepers(ctx context.Context, ts *core.TimelineSafekeepers) error {
	if err := ts.Validate(); err != nil {
		return err
	}
	timeline := ts.TimelineID.String()
	if err := t.q.DeleteTimelineSafekeepers(ctx, timeline); err != nil {
		return mapErr(err, "replace safekeepers of timeline %s", timeline)
	}
	for _, sk := range ts.Safekeepers {
		if sk.NodeID > 1<<63-1 {
			return fmt.Errorf("store: timeline %s: safekeeper node ID %d: %w", timeline, sk.NodeID, core.ErrInvalidArgument)
		}
		err := t.q.InsertTimelineSafekeeper(ctx, db.InsertTimelineSafekeeperParams{
			TimelineID: timeline,
			NodeID:     int64(sk.NodeID), //nolint:gosec // checked above
			TenantID:   ts.TenantID.String(),
			Generation: int64(ts.Generation),
			Addr:       sk.Addr,
			UpdatedAt:  ts.UpdatedAt,
		})
		if err != nil {
			return mapErr(err, "replace safekeepers of timeline %s", timeline)
		}
	}
	return nil
}
