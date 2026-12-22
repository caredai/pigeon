package store

import (
	"context"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// CreateTimeTravelCompute implements core.Tx.
func (t *Tx) CreateTimeTravelCompute(ctx context.Context, c *core.TimeTravelCompute) error {
	pid, err := parseID("project", c.ProjectID)
	if err != nil {
		return err
	}
	bid, err := parseID("branch", c.BranchID)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateTimeTravelCompute(ctx, db.CreateTimeTravelComputeParams{
		ComputeID: c.ComputeID, EndpointID: c.EndpointID, ProjectID: pid, BranchID: bid,
		TimelineID: c.TimelineID.String(), Lsn: int64(c.Lsn), RuntimeKey: c.RuntimeKey, CreatedAt: c.CreatedAt,
	}), "create time travel compute of endpoint %s at %s", c.EndpointID, c.Lsn)
}

// GetTimeTravelCompute implements core.Tx.
func (t *Tx) GetTimeTravelCompute(ctx context.Context, computeID string) (core.TimeTravelCompute, error) {
	r, err := t.q.GetTimeTravelCompute(ctx, computeID)
	if err != nil {
		return core.TimeTravelCompute{}, mapErr(err, "time travel compute %s", computeID)
	}
	return toTimeTravelCompute(r)
}

// GetTimeTravelComputeAt implements core.Tx.
func (t *Tx) GetTimeTravelComputeAt(ctx context.Context, endpointID string, timeline pgident.TimelineID, lsn pgident.Lsn) (core.TimeTravelCompute, error) {
	r, err := t.q.GetTimeTravelComputeAt(ctx, db.GetTimeTravelComputeAtParams{
		EndpointID: endpointID, TimelineID: timeline.String(), Lsn: int64(lsn),
	})
	if err != nil {
		return core.TimeTravelCompute{}, mapErr(err, "time travel compute of endpoint %s at %s", endpointID, lsn)
	}
	return toTimeTravelCompute(r)
}

// ListTimeTravelComputes implements core.Tx.
func (t *Tx) ListTimeTravelComputes(ctx context.Context, limit int) ([]core.TimeTravelCompute, error) {
	rows, err := t.q.ListTimeTravelComputes(ctx, int32(min(limit, 1<<30)))
	if err != nil {
		return nil, mapErr(err, "list time travel computes")
	}
	out := make([]core.TimeTravelCompute, 0, len(rows))
	for _, r := range rows {
		c, err := toTimeTravelCompute(r)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// DeleteTimeTravelCompute implements core.Tx.
func (t *Tx) DeleteTimeTravelCompute(ctx context.Context, computeID string) error {
	return mapErr(t.q.DeleteTimeTravelCompute(ctx, computeID), "delete time travel compute %s", computeID)
}

// CountProjectTimeTravelComputes implements core.Tx.
func (t *Tx) CountProjectTimeTravelComputes(ctx context.Context, projectID string) (int, error) {
	pid, err := parseID("project", projectID)
	if err != nil {
		return 0, err
	}
	n, err := t.q.CountProjectTimeTravelComputes(ctx, pid)
	return int(n), mapErr(err, "count time travel computes of project %s", projectID)
}

func toTimeTravelCompute(r db.TimeTravelCompute) (core.TimeTravelCompute, error) {
	tl, err := pgident.ParseTimelineID(r.TimelineID)
	if err != nil {
		return core.TimeTravelCompute{}, fmt.Errorf("store: time travel compute %s: %w", r.ComputeID, err)
	}
	return core.TimeTravelCompute{
		ComputeID: r.ComputeID, EndpointID: r.EndpointID, ProjectID: r.ProjectID.String(), BranchID: r.BranchID.String(),
		TimelineID: tl, Lsn: pgident.Lsn(r.Lsn), RuntimeKey: r.RuntimeKey, CreatedAt: r.CreatedAt.UTC(),
	}, nil
}
