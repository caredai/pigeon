-- Creates a role or replaces its verifier. A tombstoned role comes back
-- as a new role.
-- name: UpsertRole :exec
INSERT INTO roles (branch_id, name, scram_verifier, created_at, updated_at)
VALUES (@branch_id, @name, @scram_verifier, @now, @now)
ON CONFLICT (branch_id, name) DO UPDATE SET
    scram_verifier = excluded.scram_verifier,
    updated_at = excluded.updated_at,
    created_at = CASE WHEN roles.deleted_at IS NULL THEN roles.created_at ELSE excluded.created_at END,
    deleted_at = NULL;

-- name: ListRoles :many
SELECT * FROM roles WHERE branch_id = @branch_id AND deleted_at IS NULL ORDER BY name;

-- name: ListDeletedRoles :many
SELECT name FROM roles WHERE branch_id = @branch_id AND deleted_at IS NOT NULL ORDER BY name;

-- name: GetRole :one
SELECT * FROM roles WHERE branch_id = @branch_id AND name = @name AND deleted_at IS NULL;

-- name: CountRoles :one
SELECT count(*) FROM roles WHERE branch_id = @branch_id AND deleted_at IS NULL;

-- name: SoftDeleteRole :execrows
UPDATE roles SET deleted_at = @deleted_at, updated_at = @deleted_at
WHERE branch_id = @branch_id AND name = @name AND deleted_at IS NULL;

-- Child branches inherit the parent's roles, tombstones included: the
-- child's data may still hold a role deleted from the parent.
-- name: CopyRoles :exec
INSERT INTO roles (branch_id, name, scram_verifier, created_at, updated_at, deleted_at)
SELECT @child_id::uuid, r.name, r.scram_verifier, @now::timestamptz, @now::timestamptz, r.deleted_at
FROM roles r WHERE r.branch_id = @parent_id::uuid;

-- Creates a database. A tombstoned database comes back as a new one; a
-- live one changes no row.
-- name: UpsertDatabase :execrows
INSERT INTO databases (branch_id, name, owner_name, created_at) VALUES (@branch_id, @name, @owner_name, @now)
ON CONFLICT (branch_id, name) DO UPDATE SET
    owner_name = excluded.owner_name, created_at = excluded.created_at, deleted_at = NULL
WHERE databases.deleted_at IS NOT NULL;

-- name: ListDatabases :many
SELECT * FROM databases WHERE branch_id = @branch_id AND deleted_at IS NULL ORDER BY name;

-- name: ListDeletedDatabases :many
SELECT name FROM databases WHERE branch_id = @branch_id AND deleted_at IS NOT NULL ORDER BY name;

-- name: GetDatabase :one
SELECT * FROM databases WHERE branch_id = @branch_id AND name = @name AND deleted_at IS NULL;

-- name: SoftDeleteDatabase :execrows
UPDATE databases SET deleted_at = @deleted_at
WHERE branch_id = @branch_id AND name = @name AND deleted_at IS NULL;

-- name: CopyDatabases :exec
INSERT INTO databases (branch_id, name, owner_name, created_at, deleted_at)
SELECT @child_id::uuid, d.name, d.owner_name, @now::timestamptz, d.deleted_at
FROM databases d WHERE d.branch_id = @parent_id::uuid;

-- name: ListIPAllowRules :many
SELECT * FROM ip_allow_rules WHERE project_id = @project_id ORDER BY pattern COLLATE "C";

-- name: DeleteIPAllowRules :exec
DELETE FROM ip_allow_rules WHERE project_id = @project_id;

-- name: InsertIPAllowRule :exec
INSERT INTO ip_allow_rules (project_id, pattern, protected_branches_only, created_at)
VALUES (@project_id, @pattern, @protected_branches_only, @now);
