-- name: GetTelemetryExport :one
SELECT * FROM project_telemetry_exports WHERE project_id = @project_id;

-- name: PutTelemetryExport :exec
INSERT INTO project_telemetry_exports (project_id, otlp_endpoint, protocol, header_names, sealed_headers, resource_attributes, metrics, logs, created_at, updated_at)
VALUES (@project_id, @otlp_endpoint, @protocol, @header_names, @sealed_headers, @resource_attributes, @metrics, @logs, @created_at, @updated_at)
ON CONFLICT (project_id) DO UPDATE
SET otlp_endpoint = excluded.otlp_endpoint, protocol = excluded.protocol, header_names = excluded.header_names, sealed_headers = excluded.sealed_headers,
    resource_attributes = excluded.resource_attributes, metrics = excluded.metrics, logs = excluded.logs, updated_at = excluded.updated_at;

-- name: DeleteTelemetryExport :execrows
DELETE FROM project_telemetry_exports WHERE project_id = @project_id;

-- The exports of live projects, a page at a time.
-- name: ListTelemetryExports :many
SELECT e.* FROM project_telemetry_exports e JOIN projects p ON p.id = e.project_id
WHERE p.deleted_at IS NULL AND (sqlc.narg(after_project_id)::uuid IS NULL OR e.project_id > sqlc.narg(after_project_id))
ORDER BY e.project_id
LIMIT @max_rows;
