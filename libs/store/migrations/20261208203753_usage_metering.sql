-- Create "usage_samples" table
CREATE TABLE "usage_samples" (
  "id" bigint NOT NULL GENERATED ALWAYS AS IDENTITY,
  "source" text NOT NULL,
  "idempotency_key" text NOT NULL,
  "metric" text NOT NULL,
  "project_id" uuid NOT NULL,
  "branch_id" uuid NULL,
  "endpoint_id" text NULL,
  "timeline_id" text NULL,
  "start_time" timestamptz NULL,
  "at" timestamptz NOT NULL,
  "value" bigint NOT NULL,
  "received_at" timestamptz NOT NULL,
  "aggregated_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "usage_samples_source_idempotency_key_key" UNIQUE ("source", "idempotency_key"),
  CONSTRAINT "usage_samples_idempotency_key_check" CHECK (idempotency_key <> ''::text),
  CONSTRAINT "usage_samples_source_check" CHECK (source = ANY (ARRAY['pageserver'::text, 'proxy'::text, 'autoscaler'::text])),
  CONSTRAINT "usage_samples_timeline_id_check" CHECK (timeline_id ~ '^[0-9a-f]{32}$'::text),
  CONSTRAINT "usage_samples_value_check" CHECK (value >= 0)
);
-- Create index "usage_samples_aggregated_idx" to table: "usage_samples"
CREATE INDEX "usage_samples_aggregated_idx" ON "usage_samples" ("aggregated_at") WHERE (aggregated_at IS NOT NULL);
-- Create index "usage_samples_pending_idx" to table: "usage_samples"
CREATE INDEX "usage_samples_pending_idx" ON "usage_samples" ("id") WHERE (aggregated_at IS NULL);
-- Create "webhook_messages" table
CREATE TABLE "webhook_messages" (
  "id" uuid NOT NULL,
  "type" text NOT NULL,
  "body" bytea NOT NULL,
  "created_at" timestamptz NOT NULL,
  "status" text NOT NULL DEFAULT 'pending',
  "attempts" integer NOT NULL DEFAULT 0,
  "next_attempt_at" timestamptz NOT NULL,
  "finished_at" timestamptz NULL,
  "last_error" text NOT NULL DEFAULT '',
  PRIMARY KEY ("id"),
  CONSTRAINT "webhook_messages_attempts_check" CHECK (attempts >= 0),
  CONSTRAINT "webhook_messages_check" CHECK ((status = 'pending'::text) = (finished_at IS NULL)),
  CONSTRAINT "webhook_messages_status_check" CHECK (status = ANY (ARRAY['pending'::text, 'delivered'::text, 'abandoned'::text])),
  CONSTRAINT "webhook_messages_type_check" CHECK (type <> ''::text)
);
-- Create index "webhook_messages_finished_idx" to table: "webhook_messages"
CREATE INDEX "webhook_messages_finished_idx" ON "webhook_messages" ("finished_at") WHERE (finished_at IS NOT NULL);
-- Create index "webhook_messages_pending_idx" to table: "webhook_messages"
CREATE INDEX "webhook_messages_pending_idx" ON "webhook_messages" ("created_at", "id") WHERE (status = 'pending'::text);
