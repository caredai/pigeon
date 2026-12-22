-- name: CreateTimeline :exec
INSERT INTO timelines (timeline_id, project_id, ancestor_timeline_id, ancestor_lsn, source_snapshot_id, created_at)
VALUES (@timeline_id, @project_id, @ancestor_timeline_id, @ancestor_lsn, @source_snapshot_id, @created_at);

-- name: GetTimeline :one
SELECT * FROM timelines WHERE timeline_id = @timeline_id;

-- name: ListChildTimelines :many
SELECT * FROM timelines
WHERE ancestor_timeline_id = @timeline_id AND deleted_at IS NULL
ORDER BY created_at, timeline_id;

-- ancestor_lsn is only set for a branch-mode timeline (the CHECK keeps it
-- NULL on a root).
-- name: MarkTimelineReady :execrows
UPDATE timelines
SET state = 'ready',
    ancestor_lsn = CASE WHEN ancestor_timeline_id IS NULL THEN NULL ELSE @ancestor_lsn::bigint END
WHERE timeline_id = @timeline_id;

-- name: MarkTimelineDeleted :execrows
UPDATE timelines SET deleted_at = @deleted_at WHERE timeline_id = @timeline_id AND deleted_at IS NULL;

-- name: SetTimelineArchived :execrows
UPDATE timelines SET archived = @archived WHERE timeline_id = @timeline_id;

-- name: SetCurrentBranchArchived :exec
UPDATE branches SET archived = @archived WHERE current_timeline_id = @timeline_id AND deleted_at IS NULL;

-- name: DetachTimeline :execrows
UPDATE timelines SET ancestor_timeline_id = NULL, ancestor_lsn = NULL WHERE timeline_id = @timeline_id;

-- name: SetTimelineDropSlotsPending :execrows
UPDATE timelines SET drop_slots_pending = @pending WHERE timeline_id = @timeline_id;

-- name: MarkProjectTimelinesDeleted :execrows
UPDATE timelines SET deleted_at = @deleted_at WHERE project_id = @project_id AND deleted_at IS NULL;

-- name: CreateBranch :exec
INSERT INTO branches (id, project_id, name, kind, parent_id, current_timeline_id, is_default, protected, expires_at, ttl_seconds, created_at, updated_at, snapshot_restored_at)
VALUES (@id, @project_id, @name, @kind, @parent_id, @current_timeline_id, @is_default, @protected, @expires_at, @ttl_seconds, @created_at, @created_at, @snapshot_restored_at);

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
SET current_timeline_id = @new_timeline_id, parent_id = @parent_id, expires_at = @expires_at, updated_at = @updated_at,
    snapshot_restored_at = @snapshot_restored_at,
    archived = (SELECT t.archived FROM timelines t WHERE t.timeline_id = @new_timeline_id)
WHERE id = @id AND current_timeline_id = @old_timeline_id AND deleted_at IS NULL;

-- name: MoveChildBranches :execrows
UPDATE branches SET parent_id = @to_id, updated_at = @updated_at
WHERE parent_id = @from_id AND deleted_at IS NULL;

-- name: CreateBranchRestore :exec
INSERT INTO branch_restores (operation_id, project_id, branch_id, source_branch_id, source_snapshot_id,
                             old_timeline_id, new_timeline_id, backup_branch_id, backup_branch_name, created_at)
VALUES (@operation_id, @project_id, @branch_id, @source_branch_id, @source_snapshot_id,
        @old_timeline_id, @new_timeline_id, @backup_branch_id, @backup_branch_name, @created_at);

-- name: IsRestoredTimeline :one
SELECT EXISTS (SELECT 1 FROM branch_restores WHERE new_timeline_id = @timeline_id
               UNION ALL
               SELECT 1 FROM timelines WHERE timeline_id = @timeline_id AND source_snapshot_id IS NOT NULL);

-- name: GetBranchRestore :one
SELECT * FROM branch_restores WHERE operation_id = @operation_id;

-- Orphaned timelines (architecture §4.1, "Orphaned timelines"): not
-- deleted, of a live project, with no live branch on them and no live
-- child timeline, and not the timeline an unfinished restore creates. Each
-- has an owner branch whose delete_timeline deletes it: a deleted branch
-- it was current on, a branch a restore replaced it on or created it
-- for, or the source branch of a deleted snapshot whose timeline it is (a
-- live snapshot's timeline has no owner). The two queries share this
-- predicate; keep them in step. This one returns the orphans a branch's
-- delete_timeline deletes.
-- name: ListBranchOrphanedTimelines :many
SELECT t.* FROM timelines t
WHERE t.timeline_id IN (
        SELECT b.current_timeline_id FROM branches b WHERE b.id = @branch_id AND b.deleted_at IS NOT NULL
        UNION ALL
        SELECT r.old_timeline_id FROM branch_restores r WHERE r.branch_id = @branch_id
        UNION ALL
        SELECT r.new_timeline_id FROM branch_restores r WHERE r.branch_id = @branch_id
        UNION ALL
        SELECT s.timeline_id FROM snapshots s WHERE s.source_branch_id = @branch_id AND s.deleted_at IS NOT NULL)
  AND t.deleted_at IS NULL
  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = t.project_id AND p.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM branches b WHERE b.current_timeline_id = t.timeline_id AND b.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM timelines c WHERE c.ancestor_timeline_id = t.timeline_id AND c.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM branch_restores r JOIN operations o ON o.id = r.operation_id
                  WHERE r.new_timeline_id = t.timeline_id
                    AND o.status IN ('scheduling', 'running', 'error', 'cancelling'))
ORDER BY t.created_at, t.timeline_id;

-- The orphan sweep: orphans created before @before, oldest first, each
-- with one owner branch (the smallest ID if it has several).
-- name: ListOrphanedTimelines :many
SELECT sqlc.embed(t), o.branch_id FROM timelines t
CROSS JOIN LATERAL (
    SELECT owner.branch_id FROM (
        SELECT b.id AS branch_id FROM branches b WHERE b.current_timeline_id = t.timeline_id AND b.deleted_at IS NOT NULL
        UNION ALL
        SELECT r.branch_id FROM branch_restores r WHERE r.old_timeline_id = t.timeline_id
        UNION ALL
        SELECT r.branch_id FROM branch_restores r WHERE r.new_timeline_id = t.timeline_id
        UNION ALL
        SELECT s.source_branch_id FROM snapshots s WHERE s.timeline_id = t.timeline_id AND s.deleted_at IS NOT NULL) owner
    ORDER BY owner.branch_id
    LIMIT 1) o
WHERE t.deleted_at IS NULL AND t.created_at < @before
  AND EXISTS (SELECT 1 FROM projects p WHERE p.id = t.project_id AND p.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM branches b WHERE b.current_timeline_id = t.timeline_id AND b.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM timelines c WHERE c.ancestor_timeline_id = t.timeline_id AND c.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM branch_restores r JOIN operations op ON op.id = r.operation_id
                  WHERE r.new_timeline_id = t.timeline_id
                    AND op.status IN ('scheduling', 'running', 'error', 'cancelling'))
ORDER BY t.created_at, t.timeline_id
LIMIT @batch;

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

-- name: ListProjectArchivableBranches :many
SELECT b.* FROM branches b
WHERE b.project_id = @project_id AND b.deleted_at IS NULL
  AND NOT b.archived AND NOT b.is_default AND NOT b.protected
  AND NOT EXISTS (SELECT 1 FROM branches c WHERE c.parent_id = b.id AND c.deleted_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM endpoints e WHERE e.branch_id = b.id AND e.deleted_at IS NULL
                  AND e.state IN ('starting', 'active', 'restarting', 'suspending'))
ORDER BY b.updated_at, b.id
LIMIT @batch;

-- Branches the archiver may archive (core.Tx.ListArchivableBranches).
-- name: ListArchivableBranches :many
SELECT b.* FROM branches b
JOIN projects p ON p.id = b.project_id AND p.deleted_at IS NULL
JOIN timelines t ON t.timeline_id = b.current_timeline_id AND t.state = 'ready' AND NOT t.archived
WHERE b.deleted_at IS NULL AND NOT b.archived AND NOT b.protected
  AND b.created_at < @created_before AND b.updated_at < @idle_since
  AND (sqlc.narg(branch_id)::uuid IS NULL OR b.id = sqlc.narg(branch_id)::uuid)
  AND NOT EXISTS (
      SELECT 1 FROM timelines c
      WHERE c.ancestor_timeline_id = b.current_timeline_id AND c.deleted_at IS NULL AND NOT c.archived)
  AND NOT EXISTS (
      SELECT 1 FROM endpoints e
      WHERE e.branch_id = b.id AND e.deleted_at IS NULL
        AND (e.state NOT IN ('init', 'idle', 'failed') OR e.updated_at >= @idle_since))
  AND NOT EXISTS (SELECT 1 FROM time_travel_computes tt WHERE tt.branch_id = b.id)
ORDER BY b.created_at, b.id
LIMIT @batch;
