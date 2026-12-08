-- name: UpsertRole :exec
INSERT INTO roles (branch_id, name, scram_verifier, created_at, updated_at)
VALUES (@branch_id, @name, @scram_verifier, @now, @now)
ON CONFLICT (branch_id, name) DO UPDATE SET scram_verifier = excluded.scram_verifier, updated_at = excluded.updated_at;

-- name: ListRoles :many
SELECT * FROM roles WHERE branch_id = @branch_id ORDER BY name;

-- name: GetRole :one
SELECT * FROM roles WHERE branch_id = @branch_id AND name = @name;

-- name: CountRoles :one
SELECT count(*) FROM roles WHERE branch_id = @branch_id;

-- Child branches inherit the parent's roles.
-- name: CopyRoles :exec
INSERT INTO roles (branch_id, name, scram_verifier, created_at, updated_at)
SELECT @child_id::uuid, r.name, r.scram_verifier, @now::timestamptz, @now::timestamptz FROM roles r WHERE r.branch_id = @parent_id::uuid;

-- name: CreateDatabase :exec
INSERT INTO databases (branch_id, name, owner_name, created_at) VALUES (@branch_id, @name, @owner_name, @now);

-- name: ListDatabases :many
SELECT * FROM databases WHERE branch_id = @branch_id ORDER BY name;

-- name: CopyDatabases :exec
INSERT INTO databases (branch_id, name, owner_name, created_at)
SELECT @child_id::uuid, d.name, d.owner_name, @now::timestamptz FROM databases d WHERE d.branch_id = @parent_id::uuid;

-- name: ListIPAllowRules :many
SELECT * FROM ip_allow_rules WHERE project_id = @project_id ORDER BY pattern;
