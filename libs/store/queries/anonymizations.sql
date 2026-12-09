-- name: CreateAnonymization :exec
INSERT INTO branch_anonymizations (
    branch_id, project_id, source_branch_id, state, status_message, rules, rules_pending,
    init_operation_id, operation_id, created_at, updated_at
) VALUES (
    @branch_id, @project_id, @source_branch_id, @state, @status_message, @rules, @rules_pending,
    @init_operation_id, @operation_id, @created_at, @updated_at
);

-- name: GetAnonymization :one
SELECT * FROM branch_anonymizations WHERE branch_id = @branch_id;

-- name: GetAnonymizationByCompute :one
SELECT * FROM branch_anonymizations WHERE compute_id = @compute_id::text;

-- name: UpdateAnonymization :execrows
UPDATE branch_anonymizations SET
    state = @state,
    status_message = @status_message,
    failed_at = @failed_at,
    rules = @rules,
    rules_pending = @rules_pending,
    operation_id = @operation_id,
    compute_id = @compute_id,
    role_verifier = @role_verifier,
    started_at = @started_at,
    anonymized_at = @anonymized_at,
    masked_lsn = @masked_lsn,
    updated_at = @updated_at
WHERE branch_id = @branch_id;
