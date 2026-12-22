-- name: GetDataAPI :one
SELECT * FROM data_apis WHERE branch_id = @branch_id;

-- name: PutDataAPI :exec
INSERT INTO data_apis (
    branch_id, project_id, database, provider_name, jwks_urls, jwks, jwt_audience, jwt_audiences, schemas, anon_role,
    max_rows, schema_auto_reload, status, error, generation, authenticator_verifier,
    sealed_authenticator_password, admin_verifier, sealed_admin_password, created_at, updated_at)
VALUES (
    @branch_id, @project_id, @database, @provider_name, @jwks_urls, @jwks, @jwt_audience, @jwt_audiences, @schemas, @anon_role,
    @max_rows, @schema_auto_reload, @status, @error, @generation, @authenticator_verifier,
    @sealed_authenticator_password, @admin_verifier, @sealed_admin_password, @created_at, @updated_at)
ON CONFLICT (branch_id) DO UPDATE
SET database = excluded.database, provider_name = excluded.provider_name, jwks_urls = excluded.jwks_urls,
    jwks = excluded.jwks, jwt_audience = excluded.jwt_audience, jwt_audiences = excluded.jwt_audiences, schemas = excluded.schemas,
    anon_role = excluded.anon_role, max_rows = excluded.max_rows, schema_auto_reload = excluded.schema_auto_reload,
    status = excluded.status, error = excluded.error, generation = excluded.generation,
    authenticator_verifier = excluded.authenticator_verifier,
    sealed_authenticator_password = excluded.sealed_authenticator_password,
    admin_verifier = excluded.admin_verifier, sealed_admin_password = excluded.sealed_admin_password,
    updated_at = excluded.updated_at;

-- name: SetDataAPIStatus :execrows
UPDATE data_apis SET status = @status, error = @error, updated_at = @updated_at
WHERE branch_id = @branch_id AND generation = @generation;

-- name: DeleteDataAPI :exec
DELETE FROM data_apis WHERE branch_id = @branch_id;

-- name: ListDataAPIs :many
SELECT * FROM data_apis WHERE project_id = @project_id ORDER BY branch_id;
