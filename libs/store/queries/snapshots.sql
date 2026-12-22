-- Snapshots and backup schedules (architecture §4.1). A snapshot's LSN
-- and state come from its own timeline.

-- name: CreateSnapshot :exec
INSERT INTO snapshots (id, project_id, name, source_branch_id, timeline_id, source_timestamp, frequency,
                       expires_at, operation_id, created_at, updated_at)
VALUES (@id, @project_id, @name, @source_branch_id, @timeline_id, @source_timestamp, @frequency,
        @expires_at, @operation_id, @created_at, @created_at);

-- name: GetSnapshot :one
SELECT sqlc.embed(s), sqlc.embed(t) FROM snapshots s
JOIN timelines t ON t.timeline_id = s.timeline_id
WHERE s.id = @id AND s.deleted_at IS NULL;

-- name: GetSnapshotByOperation :one
SELECT sqlc.embed(s), sqlc.embed(t) FROM snapshots s
JOIN timelines t ON t.timeline_id = s.timeline_id
WHERE s.operation_id = @operation_id OR s.delete_operation_id = @operation_id;

-- name: GetSnapshotByTimeline :one
SELECT sqlc.embed(s), sqlc.embed(t) FROM snapshots s
JOIN timelines t ON t.timeline_id = s.timeline_id
WHERE s.timeline_id = @timeline_id;

-- name: ListSnapshots :many
SELECT sqlc.embed(s), sqlc.embed(t) FROM snapshots s
JOIN timelines t ON t.timeline_id = s.timeline_id
WHERE s.project_id = @project_id AND s.deleted_at IS NULL
ORDER BY s.id;

-- name: CountSnapshots :one
SELECT count(*) FROM snapshots WHERE project_id = @project_id AND deleted_at IS NULL;

-- name: UpdateSnapshot :execrows
UPDATE snapshots SET name = @name, expires_at = @expires_at, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;

-- name: SoftDeleteSnapshot :execrows
UPDATE snapshots SET deleted_at = @deleted_at, updated_at = @deleted_at, delete_operation_id = @delete_operation_id
WHERE id = @id AND deleted_at IS NULL;

-- The snapshot expiry: live snapshots of live projects whose expiry passed.
-- name: ListExpiredSnapshots :many
SELECT sqlc.embed(s), sqlc.embed(t) FROM snapshots s
JOIN timelines t ON t.timeline_id = s.timeline_id
WHERE s.expires_at <= @now AND s.deleted_at IS NULL
  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = s.project_id AND p.deleted_at IS NULL)
ORDER BY s.expires_at, s.id
LIMIT @batch;

-- name: SetSnapshotLogicalSize :execrows
UPDATE snapshots SET logical_size = @logical_size WHERE id = @id;

-- name: SetSnapshotIncrementalSize :execrows
UPDATE snapshots SET incremental_size = @incremental_size WHERE id = @id;

-- Snapshot storage for the usage aggregator: live snapshots with a known
-- size, of those of the given projects that are live, on timelines not
-- deleted. Scheduled snapshots with an incremental_size report that instead
-- of the full logical_size.
-- name: ListSnapshotSizes :many
SELECT s.project_id, s.id, s.timeline_id, COALESCE(s.incremental_size, s.logical_size)::bigint AS logical_size FROM snapshots s
JOIN projects p ON p.id = s.project_id AND p.deleted_at IS NULL
JOIN timelines t ON t.timeline_id = s.timeline_id AND t.deleted_at IS NULL
WHERE s.project_id = ANY(@project_ids::uuid[]) AND s.deleted_at IS NULL AND COALESCE(s.incremental_size, s.logical_size) IS NOT NULL
ORDER BY s.project_id, s.id;

-- name: ListBackupSchedules :many
SELECT * FROM backup_schedules WHERE branch_id = @branch_id;

-- name: DeleteBackupSchedules :exec
DELETE FROM backup_schedules WHERE branch_id = @branch_id;

-- name: InsertBackupSchedule :exec
INSERT INTO backup_schedules (branch_id, project_id, frequency, hour, weekday, day_of_month, retention_seconds,
                              next_at, created_at, updated_at)
VALUES (@branch_id, @project_id, @frequency, @hour, @weekday, @day_of_month, @retention_seconds,
        @next_at, @created_at, @updated_at);

-- The backup scheduler: entries due, of live branches of live projects.
-- name: ListDueBackupSchedules :many
SELECT bs.* FROM backup_schedules bs
JOIN branches b ON b.id = bs.branch_id AND b.deleted_at IS NULL
JOIN projects p ON p.id = bs.project_id AND p.deleted_at IS NULL
WHERE bs.next_at <= @now
ORDER BY bs.next_at, bs.branch_id, bs.frequency
LIMIT @batch;

-- name: SetBackupScheduleNext :execrows
UPDATE backup_schedules SET next_at = @next_at, updated_at = @updated_at
WHERE branch_id = @branch_id AND frequency = @frequency;
