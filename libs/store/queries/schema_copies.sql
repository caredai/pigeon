-- name: CreateSchemaCopy :exec
INSERT INTO schema_branch_copies (branch_id, operation_id, project_id, source_branch_id, created_at)
VALUES (@branch_id, @operation_id, @project_id, @source_branch_id, @created_at);

-- name: GetSchemaCopy :one
SELECT * FROM schema_branch_copies WHERE branch_id = @branch_id;

-- name: GetSchemaCopyByCompute :one
SELECT * FROM schema_branch_copies
WHERE source_compute_id = @compute_id::text OR target_compute_id = @compute_id::text;

-- name: UpdateSchemaCopy :execrows
UPDATE schema_branch_copies SET
    source_timeline_id = @source_timeline_id,
    source_lsn = @source_lsn,
    source_compute_id = @source_compute_id,
    target_compute_id = @target_compute_id,
    role_verifier = @role_verifier,
    load_started_at = @load_started_at,
    loaded_at = @loaded_at,
    finished_at = @finished_at
WHERE branch_id = @branch_id;
