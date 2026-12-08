package store

import (
	"context"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// CreateSchemaCopy implements core.Tx.
func (t *Tx) CreateSchemaCopy(ctx context.Context, c *core.SchemaCopy) error {
	bid, err := parseID("branch", c.BranchID)
	if err != nil {
		return err
	}
	oid, err := parseID("operation", c.OperationID)
	if err != nil {
		return err
	}
	pid, err := parseID("project", c.ProjectID)
	if err != nil {
		return err
	}
	sid, err := parseID("branch", c.SourceBranchID)
	if err != nil {
		return err
	}
	return mapErr(t.q.CreateSchemaCopy(ctx, db.CreateSchemaCopyParams{
		BranchID: bid, OperationID: oid, ProjectID: pid, SourceBranchID: sid, CreatedAt: c.CreatedAt,
	}), "create schema copy of branch %s", c.BranchID)
}

// GetSchemaCopy implements core.Tx.
func (t *Tx) GetSchemaCopy(ctx context.Context, branchID string) (core.SchemaCopy, error) {
	id, err := parseID("branch", branchID)
	if err != nil {
		return core.SchemaCopy{}, err
	}
	r, err := t.q.GetSchemaCopy(ctx, id)
	if err != nil {
		return core.SchemaCopy{}, mapErr(err, "schema copy of branch %s", branchID)
	}
	return toSchemaCopy(r)
}

// GetSchemaCopyByCompute implements core.Tx.
func (t *Tx) GetSchemaCopyByCompute(ctx context.Context, computeID string) (core.SchemaCopy, error) {
	r, err := t.q.GetSchemaCopyByCompute(ctx, computeID)
	if err != nil {
		return core.SchemaCopy{}, mapErr(err, "schema copy of compute %s", computeID)
	}
	return toSchemaCopy(r)
}

// UpdateSchemaCopy implements core.Tx.
func (t *Tx) UpdateSchemaCopy(ctx context.Context, c *core.SchemaCopy) error {
	id, err := parseID("branch", c.BranchID)
	if err != nil {
		return err
	}
	p := db.UpdateSchemaCopyParams{
		SourceComputeID: optString(c.SourceComputeID), TargetComputeID: optString(c.TargetComputeID),
		RoleVerifier:  optString(c.RoleVerifier),
		LoadStartedAt: utcPtr(c.LoadStartedAt), LoadedAt: utcPtr(c.LoadedAt), FinishedAt: utcPtr(c.FinishedAt),
		BranchID: id,
	}
	if !c.SourceTimelineID.IsZero() {
		tl, lsn := c.SourceTimelineID.String(), int64(c.SourceLsn)
		p.SourceTimelineID, p.SourceLsn = &tl, &lsn
	}
	n, err := t.q.UpdateSchemaCopy(ctx, p)
	if err != nil {
		return mapErr(err, "update schema copy of branch %s", c.BranchID)
	}
	if n == 0 {
		return fmt.Errorf("%w: schema copy of branch %s", core.ErrNotFound, c.BranchID)
	}
	return nil
}

func toSchemaCopy(r db.SchemaBranchCopy) (core.SchemaCopy, error) {
	out := core.SchemaCopy{
		BranchID: r.BranchID.String(), OperationID: r.OperationID.String(), ProjectID: r.ProjectID.String(),
		SourceBranchID: r.SourceBranchID.String(), SourceComputeID: derefString(r.SourceComputeID),
		TargetComputeID: derefString(r.TargetComputeID), RoleVerifier: derefString(r.RoleVerifier),
		LoadStartedAt: utcPtr(r.LoadStartedAt), LoadedAt: utcPtr(r.LoadedAt), FinishedAt: utcPtr(r.FinishedAt),
		CreatedAt: utc(r.CreatedAt),
	}
	if r.SourceTimelineID != nil {
		tl, err := pgident.ParseTimelineID(*r.SourceTimelineID)
		if err != nil {
			return core.SchemaCopy{}, fmt.Errorf("store: schema copy of branch %s: %w", out.BranchID, err)
		}
		out.SourceTimelineID = tl
	}
	if r.SourceLsn != nil {
		out.SourceLsn = pgident.Lsn(*r.SourceLsn)
	}
	return out, nil
}
