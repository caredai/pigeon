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

-- name: RecoverProject :execrows
UPDATE projects SET deleted_at = NULL, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NOT NULL AND purged_at IS NULL;

-- name: ListProjectsToPurge :many
SELECT * FROM projects
WHERE deleted_at < @before AND purged_at IS NULL
ORDER BY deleted_at
LIMIT @batch;

-- name: MarkProjectPurged :execrows
UPDATE projects SET purged_at = @purged_at, updated_at = @purged_at
WHERE id = @id AND deleted_at IS NOT NULL AND purged_at IS NULL;

-- name: PurgeBranches :exec
UPDATE branches SET deleted_at = @deleted_at, updated_at = @deleted_at
WHERE project_id = @project_id AND deleted_at IS NULL;

-- name: PurgeEndpoints :exec
UPDATE endpoints SET deleted_at = @deleted_at, updated_at = @deleted_at
WHERE project_id = @project_id AND deleted_at IS NULL;

-- Databases reference roles (ON DELETE RESTRICT), so they go first.
-- name: PurgeDatabases :exec
DELETE FROM databases
WHERE branch_id IN (SELECT id FROM branches WHERE project_id = @project_id);

-- name: PurgeRoles :exec
DELETE FROM roles
WHERE branch_id IN (SELECT id FROM branches WHERE project_id = @project_id);

-- name: PurgeIPAllowRules :exec
DELETE FROM ip_allow_rules WHERE project_id = @project_id;

-- name: UpdateProject :execrows
UPDATE projects
SET name = @name, history_retention_seconds = @history_retention_seconds, limits = @limits, defaults = @defaults,
    logical_replication = logical_replication OR @logical_replication,
    protected_child_passwords = @protected_child_passwords, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;

-- name: GetProjectByTenant :one
SELECT * FROM projects WHERE tenant_id = @tenant_id;
