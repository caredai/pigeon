-- name: GetTenantShards :many
SELECT * FROM tenant_shards WHERE tenant_id = @tenant_id ORDER BY shard_number;

-- name: DeleteTenantShards :exec
DELETE FROM tenant_shards WHERE tenant_id = @tenant_id;

-- name: InsertTenantShard :exec
INSERT INTO tenant_shards (tenant_id, shard_number, shard_count, stripe_size, node_id, pageserver_url, preferred_az, updated_at)
VALUES (@tenant_id, @shard_number, @shard_count, @stripe_size, @node_id, @pageserver_url, @preferred_az, @updated_at);
