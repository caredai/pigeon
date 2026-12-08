-- name: CreateProject :exec
INSERT INTO projects (id, name, region_id, tenant_id, pg_version, history_retention_seconds, limits, defaults, created_at, updated_at)
VALUES (@id, @name, @region_id, @tenant_id, @pg_version, @history_retention_seconds, @limits, @defaults, @created_at, @created_at);

-- name: GetProject :one
SELECT * FROM projects WHERE id = @id;

-- name: GetProjectForUpdate :one
SELECT * FROM projects WHERE id = @id FOR UPDATE;

-- Keyset pagination: pass the last id of the previous page, or the nil
-- UUID for the first page.
-- name: ListProjects :many
SELECT * FROM projects
WHERE id > @after_id AND (deleted_at IS NULL OR @show_deleted::boolean)
ORDER BY id
LIMIT @page_size;

-- name: UpdateProjectLimits :exec
UPDATE projects SET limits = @limits, updated_at = @updated_at WHERE id = @id;

-- name: SoftDeleteProject :execrows
UPDATE projects SET deleted_at = @deleted_at, updated_at = @deleted_at
WHERE id = @id AND deleted_at IS NULL;

-- name: ListProjectsToPurge :many
SELECT id, tenant_id FROM projects WHERE deleted_at < @before ORDER BY deleted_at LIMIT @batch;

-- name: UpdateProject :execrows
UPDATE projects
SET name = @name, history_retention_seconds = @history_retention_seconds, limits = @limits, defaults = @defaults, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;
