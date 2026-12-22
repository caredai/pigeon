-- name: CreateProject :exec
INSERT INTO projects (id, name, region_id, tenant_id, pg_version, history_retention_seconds, limits, defaults, maintenance_window, owner_principal, preload_libraries, cron_database_name, created_at, updated_at)
VALUES (@id, @name, @region_id, @tenant_id, @pg_version, @history_retention_seconds, @limits, @defaults, @maintenance_window, @owner_principal, @preload_libraries, @cron_database_name, @created_at, @created_at);

-- name: GetProject :one
SELECT * FROM projects WHERE id = @id;

-- name: GetProjectForUpdate :one
SELECT * FROM projects WHERE id = @id FOR UPDATE;

-- Keyset pagination: pass the last id of the previous page, or the nil
-- UUID for the first page.
-- name: ListProjects :many
SELECT * FROM projects
WHERE id > @after_id
  AND (deleted_at IS NULL OR @show_deleted::boolean)
  AND (@owner_principal::text = '' OR owner_principal = @owner_principal::text)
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
    protected_child_passwords = @protected_child_passwords, maintenance_window = @maintenance_window,
    preload_libraries = @preload_libraries, cron_database_name = @cron_database_name,
    updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;

-- name: SetMaintenanceScheduledFor :execrows
UPDATE projects SET maintenance_scheduled_for = @scheduled_for
WHERE id = @id AND deleted_at IS NULL;

-- name: SetProjectStorageUsed :exec
UPDATE projects SET storage_used_bytes = @storage_used_bytes
WHERE id = @id;

-- Projects the maintenance sweep looks at (core.Tx.ListMaintenanceCandidates).
-- name: ListMaintenanceCandidates :many
SELECT p.id FROM projects p
WHERE p.deleted_at IS NULL AND (
    p.maintenance_scheduled_for IS NOT NULL OR EXISTS (
        SELECT 1 FROM endpoints e
        WHERE e.project_id = p.id AND e.deleted_at IS NULL AND e.state = 'active'
          AND e.max_cu <= @max_cu AND e.image_version IS DISTINCT FROM @image::text
          AND e.last_started_at <= @started_before))
ORDER BY p.id
LIMIT @batch;

-- Endpoints above MaintenanceMaxCU (16 CU) on an older image that need
-- per-compute maintenance notices.
-- name: ListLargeMaintenanceEndpoints :many
SELECT e.* FROM endpoints e
JOIN projects p ON p.id = e.project_id
WHERE p.deleted_at IS NULL AND e.deleted_at IS NULL AND e.state = 'active'
  AND e.max_cu > @max_cu AND e.image_version IS DISTINCT FROM @image::text
  AND e.last_started_at <= @started_before
ORDER BY e.project_id, e.id
LIMIT @batch;

-- name: GetProjectByTenant :one
SELECT * FROM projects WHERE tenant_id = @tenant_id;

-- name: PurgeSnapshots :exec
UPDATE snapshots SET deleted_at = @deleted_at, updated_at = @deleted_at
WHERE project_id = @project_id AND deleted_at IS NULL;

-- name: PurgeBackupSchedules :exec
DELETE FROM backup_schedules WHERE project_id = @project_id;
