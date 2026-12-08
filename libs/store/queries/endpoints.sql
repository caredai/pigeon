-- name: CreateEndpoint :exec
INSERT INTO endpoints (id, project_id, branch_id, type, min_cu, max_cu, suspend_timeout_seconds, pg_settings, state, created_at, updated_at)
VALUES (@id, @project_id, @branch_id, @type, @min_cu, @max_cu, @suspend_timeout_seconds, @pg_settings, 'init', @created_at, @created_at);

-- name: GetEndpoint :one
SELECT * FROM endpoints WHERE id = @id AND deleted_at IS NULL;

-- name: GetEndpointByComputeID :one
SELECT * FROM endpoints WHERE compute_id = @compute_id;

-- A state change wins only if nobody changed the endpoint since it was read
-- (generation compare-and-swap). It returns the compute ID it replaced, for
-- the compute event log; no row means the swap lost.
-- name: TransitionEndpoint :one
WITH old AS (
    SELECT c.id, c.compute_id FROM endpoints c WHERE c.id = @id AND c.generation = @generation FOR UPDATE
)
UPDATE endpoints e
SET state = @state, generation = e.generation + 1, compute_id = @compute_id, image_version = @image_version,
    last_started_at = coalesce(@last_started_at, e.last_started_at), updated_at = @updated_at
FROM old
WHERE e.id = old.id
RETURNING old.compute_id AS old_compute_id, e.project_id, e.branch_id, e.min_cu;

-- name: ListEndpointsByState :many
SELECT * FROM endpoints
WHERE state = ANY(@states::text[]) AND deleted_at IS NULL
ORDER BY updated_at, id
LIMIT @max_rows;

-- name: CountActiveComputes :one
-- Admission control counts running computes on non-default branches only.
SELECT count(*) FROM endpoints e JOIN branches b ON b.id = e.branch_id
WHERE e.project_id = @project_id AND e.deleted_at IS NULL AND NOT b.is_default
  AND e.state IN ('starting', 'active', 'restarting', 'suspending');

-- name: InsertComputeEvent :exec
INSERT INTO compute_events (id, project_id, branch_id, endpoint_id, compute_id, kind, cu, at)
VALUES (@id, @project_id, @branch_id, @endpoint_id, @compute_id, @kind, @cu, @at);

-- All of a project's live endpoints, or only one branch's.
-- name: ListEndpoints :many
SELECT * FROM endpoints
WHERE project_id = @project_id AND deleted_at IS NULL
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
ORDER BY id;

-- name: UpdateEndpointSettings :execrows
UPDATE endpoints
SET min_cu = @min_cu, max_cu = @max_cu, suspend_timeout_seconds = @suspend_timeout_seconds, pg_settings = @pg_settings, updated_at = @updated_at
WHERE id = @id AND deleted_at IS NULL;

-- name: SoftDeleteEndpoint :execrows
UPDATE endpoints SET deleted_at = @deleted_at, updated_at = @deleted_at WHERE id = @id AND deleted_at IS NULL;
