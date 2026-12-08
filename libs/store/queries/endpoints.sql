-- name: CreateEndpoint :exec
INSERT INTO endpoints (id, project_id, branch_id, type, min_cu, max_cu, suspend_timeout_seconds, pg_settings, state, created_at, updated_at)
VALUES (@id, @project_id, @branch_id, @type, @min_cu, @max_cu, @suspend_timeout_seconds, @pg_settings, 'init', @created_at, @created_at);

-- name: GetEndpoint :one
SELECT * FROM endpoints WHERE id = @id AND deleted_at IS NULL;

-- name: GetEndpointByComputeID :one
SELECT * FROM endpoints WHERE compute_id = @compute_id;

-- A state change wins only if nobody changed the endpoint since it was read
-- (generation compare-and-swap).
-- name: TransitionEndpoint :execrows
UPDATE endpoints
SET state = @state, generation = generation + 1, compute_id = @compute_id,
    last_started_at = coalesce(@last_started_at, last_started_at), updated_at = @updated_at
WHERE id = @id AND generation = @generation;

-- name: ListRunningEndpoints :many
SELECT * FROM endpoints
WHERE state IN ('starting', 'active', 'restarting', 'suspending') AND deleted_at IS NULL
ORDER BY id;

-- name: CountActiveComputes :one
-- Admission control counts running computes on non-default branches only.
SELECT count(*) FROM endpoints e JOIN branches b ON b.id = e.branch_id
WHERE e.project_id = @project_id AND e.deleted_at IS NULL AND NOT b.is_default
  AND e.state IN ('starting', 'active', 'restarting', 'suspending');

-- name: InsertComputeEvent :exec
INSERT INTO compute_events (id, project_id, branch_id, endpoint_id, compute_id, kind, cu, at)
VALUES (@id, @project_id, @branch_id, @endpoint_id, @compute_id, @kind, @cu, @at);
