-- name: InsertUsageSamples :execrows
-- Resolves each sample to a project: the pageserver's by tenant (and its
-- branch by the branch's current timeline), the proxy's and the
-- autoscaler-agent's by endpoint. A Time Travel compute reports its
-- runtime key (<endpoint>-tt-<12 hex>), which counts on its endpoint.
-- Deleted rows still resolve: usage before a deletion counts. samples is
-- a JSON array of objects with the columns of u.
INSERT INTO usage_samples (source, idempotency_key, metric, project_id, branch_id, endpoint_id, timeline_id,
                           start_time, at, value, received_at)
SELECT u.source, u.idempotency_key, u.metric,
       coalesce(p.id, e.project_id),
       coalesce(b.id, e.branch_id),
       e.id,
       nullif(u.timeline_id, ''),
       u.start_time, u.at, u.value, sqlc.arg(received_at)::timestamptz
FROM jsonb_to_recordset(sqlc.arg(samples)::jsonb)
       AS u(source text, idempotency_key text, metric text, tenant_id text, timeline_id text, endpoint_id text,
            start_time timestamptz, at timestamptz, value bigint)
LEFT JOIN projects p ON u.tenant_id <> '' AND p.tenant_id = u.tenant_id
LEFT JOIN branches b ON u.timeline_id <> '' AND b.project_id = p.id AND b.current_timeline_id = u.timeline_id
LEFT JOIN endpoints e ON u.endpoint_id <> '' AND e.id = regexp_replace(u.endpoint_id, '-tt-[0-9a-f]{12}$', '')
WHERE coalesce(p.id, e.project_id) IS NOT NULL
ON CONFLICT (source, idempotency_key) DO NOTHING;

-- name: ClaimUsageSamples :many
SELECT s.id, s.source, s.idempotency_key, s.metric, s.project_id, s.branch_id, s.endpoint_id, s.timeline_id,
       s.start_time, s.at, s.value,
       coalesce(t.ancestor_timeline_id IS NULL, false)::boolean AS root
FROM usage_samples s
LEFT JOIN timelines t ON t.timeline_id = s.timeline_id
WHERE s.aggregated_at IS NULL AND s.received_at < sqlc.arg(cutoff)
ORDER BY s.id
LIMIT sqlc.arg(batch)
FOR UPDATE OF s SKIP LOCKED;

-- name: MarkUsageSamplesAggregated :exec
UPDATE usage_samples SET aggregated_at = sqlc.arg(at) WHERE id = ANY(sqlc.arg(ids)::bigint[]);

-- name: PurgeUsageSamples :execrows
DELETE FROM usage_samples WHERE aggregated_at < sqlc.arg(before);

-- name: PurgeWebhookMessages :execrows
DELETE FROM webhook_messages WHERE finished_at < sqlc.arg(before);

-- name: EnqueueWebhookMessage :exec
INSERT INTO webhook_messages (id, type, body, created_at, next_attempt_at)
VALUES (sqlc.arg(id), sqlc.arg(type), sqlc.arg(body), sqlc.arg(created_at), sqlc.arg(created_at));

-- name: ClaimWebhookMessages :many
UPDATE webhook_messages m
SET next_attempt_at = sqlc.arg(lease_until)
WHERE m.id IN (
    SELECT d.id FROM webhook_messages d
    WHERE d.status = 'pending' AND d.next_attempt_at <= sqlc.arg(now)
    ORDER BY d.created_at, d.id
    LIMIT sqlc.arg(batch)
    FOR UPDATE SKIP LOCKED
)
RETURNING m.*;

-- name: RecordWebhookDelivered :execrows
UPDATE webhook_messages
SET status = 'delivered', attempts = attempts + 1, finished_at = sqlc.arg(at), last_error = ''
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: RecordWebhookFailed :execrows
UPDATE webhook_messages
SET attempts = attempts + 1, last_error = sqlc.arg(last_error),
    next_attempt_at = coalesce(sqlc.narg(next_attempt_at), next_attempt_at),
    status = CASE WHEN sqlc.narg(next_attempt_at)::timestamptz IS NULL THEN 'abandoned' ELSE 'pending' END,
    finished_at = CASE WHEN sqlc.narg(next_attempt_at)::timestamptz IS NULL THEN sqlc.arg(at)::timestamptz END
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: GetWebhookMessage :one
SELECT * FROM webhook_messages WHERE id = $1;
