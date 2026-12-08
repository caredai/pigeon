-- name: GetTimelineSafekeepers :many
SELECT * FROM timeline_safekeepers WHERE timeline_id = @timeline_id ORDER BY node_id;

-- name: DeleteTimelineSafekeepers :exec
DELETE FROM timeline_safekeepers WHERE timeline_id = @timeline_id;

-- name: DeleteTenantSafekeepers :exec
DELETE FROM timeline_safekeepers WHERE tenant_id = @tenant_id;

-- name: InsertTimelineSafekeeper :exec
INSERT INTO timeline_safekeepers (timeline_id, node_id, tenant_id, generation, addr, updated_at)
VALUES (@timeline_id, @node_id, @tenant_id, @generation, @addr, @updated_at);
