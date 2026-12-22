-- name: CreateTimeTravelCompute :exec
INSERT INTO time_travel_computes (compute_id, endpoint_id, project_id, branch_id, timeline_id, lsn, runtime_key, created_at)
VALUES (@compute_id, @endpoint_id, @project_id, @branch_id, @timeline_id, @lsn, @runtime_key, @created_at);

-- name: GetTimeTravelCompute :one
SELECT * FROM time_travel_computes WHERE compute_id = @compute_id;

-- name: GetTimeTravelComputeAt :one
SELECT * FROM time_travel_computes WHERE endpoint_id = @endpoint_id AND timeline_id = @timeline_id AND lsn = @lsn;

-- name: ListTimeTravelComputes :many
SELECT * FROM time_travel_computes ORDER BY created_at, compute_id LIMIT @lim;

-- name: DeleteTimeTravelCompute :exec
DELETE FROM time_travel_computes WHERE compute_id = @compute_id;

-- name: CountProjectTimeTravelComputes :one
SELECT count(*) FROM time_travel_computes WHERE project_id = @project_id;
