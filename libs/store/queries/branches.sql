-- name: CreateTimeline :exec
INSERT INTO timelines (timeline_id, project_id, ancestor_timeline_id, ancestor_lsn, created_at)
VALUES (@timeline_id, @project_id, @ancestor_timeline_id, @ancestor_lsn, @created_at);

-- name: GetTimeline :one
SELECT * FROM timelines WHERE timeline_id = @timeline_id;

-- ancestor_lsn is only set for a branch-mode timeline (the CHECK keeps it
-- NULL on a root).
-- name: MarkTimelineReady :execrows
UPDATE timelines
SET state = 'ready',
    ancestor_lsn = CASE WHEN ancestor_timeline_id IS NULL THEN NULL ELSE @ancestor_lsn::bigint END
WHERE timeline_id = @timeline_id;

-- name: MarkTimelineDeleted :execrows
UPDATE timelines SET deleted_at = @deleted_at WHERE timeline_id = @timeline_id AND deleted_at IS NULL;

-- name: MarkProjectTimelinesDeleted :execrows
UPDATE timelines SET deleted_at = @deleted_at WHERE project_id = @project_id AND deleted_at IS NULL;

-- name: CreateBranch :exec
INSERT INTO branches (id, project_id, name, kind, parent_id, current_timeline_id, is_default, protected, expires_at, ttl_seconds, created_at, updated_at)
VALUES (@id, @project_id, @name, @kind, @parent_id, @current_timeline_id, @is_default, @protected, @expires_at, @ttl_seconds, @created_at, @created_at);

-- name: GetBranch :one
SELECT * FROM branches WHERE id = @id AND deleted_at IS NULL;

-- name: GetBranchWithDeleted :one
SELECT * FROM branches WHERE id = @id;

-- name: ListBranches :many
SELECT * FROM branches WHERE project_id = @project_id AND deleted_at IS NULL ORDER BY id;

-- name: CountBranches :one
SELECT count(*) AS total,
       count(*) FILTER (WHERE NOT archived) AS unarchived,
       count(*) FILTER (WHERE parent_id IS NULL) AS roots
FROM branches WHERE project_id = @project_id AND deleted_at IS NULL;

-- name: HasChildBranches :one
SELECT EXISTS (SELECT 1 FROM branches WHERE parent_id = @id::uuid AND deleted_at IS NULL);

-- The restore swap: compare-and-swap on the old timeline so two restores
-- cannot both win.
-- name: SwapBranchTimeline :execrows
UPDATE branches
SET current_timeline_id = @new_timeline_id, parent_id = @parent_id, expires_at = @expires_at, updated_at = @updated_at
WHERE id = @id AND current_timeline_id = @old_timeline_id AND deleted_at IS NULL;

-- name: SoftDeleteBranch :execrows
UPDATE branches SET deleted_at = @deleted_at, updated_at = @deleted_at WHERE id = @id AND deleted_at IS NULL;

-- name: ListExpiredBranches :many
SELECT id, project_id FROM branches
WHERE expires_at <= @now AND deleted_at IS NULL ORDER BY expires_at LIMIT @batch;

-- name: UpdateBranch :execrows
UPDATE branches
SET name = @name, protected = @protected, expires_at = @expires_at, ttl_seconds = @ttl_seconds, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;
