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

-- The branch-expiry sweep: live branches of live projects whose expiry
-- passed, without live children. The schema already keeps expires_at off
-- default and protected branches; the filter repeats it so such a row can
-- never block the batch.
-- name: ListExpiredBranches :many
SELECT * FROM branches b
WHERE b.expires_at <= @now AND b.deleted_at IS NULL
  AND NOT b.is_default AND NOT b.protected
  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = b.project_id AND p.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM branches c WHERE c.parent_id = b.id AND c.deleted_at IS NULL)
ORDER BY b.expires_at, b.id
LIMIT @batch;

-- name: UpdateBranch :execrows
UPDATE branches
SET name = @name, protected = @protected, expires_at = @expires_at, ttl_seconds = @ttl_seconds, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;
