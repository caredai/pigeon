package store

import (
	"context"
	"fmt"

	"github.com/caredai/pigeon/libs/core"
	"github.com/caredai/pigeon/libs/pgident"
	"github.com/caredai/pigeon/libs/store/db"
)

// GetProjectByTenant implements core.Tx.
func (t *Tx) GetProjectByTenant(ctx context.Context, tenant pgident.TenantID) (core.Project, error) {
	r, err := t.q.GetProjectByTenant(ctx, tenant.String())
	if err != nil {
		return core.Project{}, mapErr(err, "project of tenant %s", tenant)
	}
	return toProject(r)
}

// GetTenantShards implements core.Tx.
func (t *Tx) GetTenantShards(ctx context.Context, tenant pgident.TenantID) (core.TenantShards, error) {
	rows, err := t.q.GetTenantShards(ctx, tenant.String())
	if err != nil {
		return core.TenantShards{}, mapErr(err, "shards of tenant %s", tenant)
	}
	if len(rows) == 0 {
		return core.TenantShards{}, fmt.Errorf("store: shards of tenant %s: %w", tenant, core.ErrNotFound)
	}
	first := rows[0]
	ts := core.TenantShards{
		TenantID:    tenant,
		Count:       uint8(first.ShardCount),  //nolint:gosec // CHECK: 0..255
		StripeSize:  uint32(first.StripeSize), //nolint:gosec // CHECK: below 2^32
		PreferredAZ: first.PreferredAz,
		Shards:      make([]core.TenantShard, 0, len(rows)),
		UpdatedAt:   first.UpdatedAt.UTC(),
	}
	for _, r := range rows {
		ts.Shards = append(ts.Shards, core.TenantShard{
			Number:        uint8(r.ShardNumber), //nolint:gosec // CHECK: 0..255
			NodeID:        uint64(r.NodeID),     //nolint:gosec // CHECK: positive
			PageserverURL: r.PageserverUrl,
		})
	}
	return ts, nil
}

// PutTenantShards implements core.Tx: it deletes the tenant's rows and
// inserts one per shard.
func (t *Tx) PutTenantShards(ctx context.Context, ts *core.TenantShards) error {
	if err := ts.Validate(); err != nil {
		return err
	}
	tenant := ts.TenantID.String()
	if err := t.q.DeleteTenantShards(ctx, tenant); err != nil {
		return mapErr(err, "replace shards of tenant %s", tenant)
	}
	for _, sh := range ts.Shards {
		if sh.NodeID > 1<<63-1 {
			return fmt.Errorf("store: tenant %s shard %d: node ID %d: %w", tenant, sh.Number, sh.NodeID, core.ErrInvalidArgument)
		}
		err := t.q.InsertTenantShard(ctx, db.InsertTenantShardParams{
			TenantID:      tenant,
			ShardNumber:   int16(sh.Number),
			ShardCount:    int16(ts.Count),
			StripeSize:    int64(ts.StripeSize),
			NodeID:        int64(sh.NodeID), //nolint:gosec // checked above
			PageserverUrl: sh.PageserverURL,
			PreferredAz:   ts.PreferredAZ,
			UpdatedAt:     ts.UpdatedAt,
		})
		if err != nil {
			return mapErr(err, "replace shards of tenant %s", tenant)
		}
	}
	return nil
}
