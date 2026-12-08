-- name: CreateOperation :exec
INSERT INTO operations (id, project_id, branch_id, endpoint_id, action, status, depends_on, created_at, updated_at)
VALUES (@id, @project_id, @branch_id, @endpoint_id, @action, 'scheduling', sqlc.narg(depends_on), @created_at, @created_at);

-- name: GetOperation :one
SELECT * FROM operations WHERE project_id = @project_id AND id = @id;

-- Newest first. Pass the last id of the previous page, or the max UUID.
-- name: ListOperations :many
SELECT * FROM operations
WHERE project_id = @project_id AND id < @before_id
ORDER BY id DESC
LIMIT @page_size;

-- name: UpdateOperationStatus :execrows
UPDATE operations
SET status = @status, error = @error, attempt = attempt + (@status = 'running')::int, updated_at = @updated_at
WHERE id = @id AND status = @from_status;

-- name: ListUnfinishedOperations :many
SELECT * FROM operations
WHERE project_id = @project_id AND status IN ('scheduling', 'running', 'error', 'cancelling')
ORDER BY id;

-- name: ListStaleOperations :many
SELECT * FROM operations
WHERE status IN ('scheduling', 'running', 'error', 'cancelling') AND updated_at < @before
ORDER BY updated_at
LIMIT @max_rows;

-- The Operations that must finish before Operation @id may run: earlier
-- unfinished ones on the same branch or without a branch, or, for an
-- Operation without a branch (NULL @branch_id), all earlier unfinished
-- ones of the project.
-- name: HasEarlierUnfinishedOperation :one
SELECT EXISTS (
    SELECT 1 FROM operations
    WHERE project_id = @project_id AND id < @id
      AND status IN ('scheduling', 'running', 'error', 'cancelling')
      AND (branch_id IS NULL OR sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
);

-- Inserts a key, or takes over an expired one that was not purged yet.
-- Returns 0 rows if a live record holds the key.
-- name: PutIdempotencyKey :execrows
INSERT INTO idempotency_keys (principal, key, request_hash, response, created_at, expires_at)
VALUES (@principal, @key, @request_hash, @response, @created_at, @expires_at)
ON CONFLICT (principal, key) DO UPDATE
SET request_hash = excluded.request_hash, response = excluded.response,
    created_at = excluded.created_at, expires_at = excluded.expires_at
WHERE idempotency_keys.expires_at <= excluded.created_at;

-- name: GetIdempotencyKey :one
SELECT * FROM idempotency_keys WHERE principal = @principal AND key = @key AND expires_at > @now;
