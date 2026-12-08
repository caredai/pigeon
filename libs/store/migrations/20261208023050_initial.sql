-- Create "idempotency_keys" table
CREATE TABLE "idempotency_keys" (
  "principal" text NOT NULL,
  "key" text NOT NULL,
  "request_hash" bytea NOT NULL,
  "response" bytea NOT NULL,
  "created_at" timestamptz NOT NULL,
  "expires_at" timestamptz NOT NULL,
  PRIMARY KEY ("principal", "key"),
  CONSTRAINT "idempotency_keys_key_check" CHECK ((length(key) >= 1) AND (length(key) <= 255))
);
-- Create index "idempotency_keys_expiry_idx" to table: "idempotency_keys"
CREATE INDEX "idempotency_keys_expiry_idx" ON "idempotency_keys" ("expires_at");
-- Create "projects" table
CREATE TABLE "projects" (
  "id" uuid NOT NULL,
  "name" text NOT NULL,
  "region_id" text NOT NULL,
  "tenant_id" text NOT NULL,
  "pg_version" integer NOT NULL,
  "history_retention_seconds" bigint NOT NULL,
  "limits" jsonb NOT NULL,
  "defaults" jsonb NOT NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  "deleted_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "projects_tenant_id_key" UNIQUE ("tenant_id"),
  CONSTRAINT "projects_history_retention_seconds_check" CHECK (history_retention_seconds >= 0),
  CONSTRAINT "projects_name_check" CHECK ((length(name) >= 1) AND (length(name) <= 64)),
  CONSTRAINT "projects_pg_version_check" CHECK (pg_version = ANY (ARRAY[17, 19])),
  CONSTRAINT "projects_tenant_id_check" CHECK (tenant_id ~ '^[0-9a-f]{32}$'::text)
);
-- Create index "projects_purge_idx" to table: "projects"
CREATE INDEX "projects_purge_idx" ON "projects" ("deleted_at") WHERE (deleted_at IS NOT NULL);
-- Create "timelines" table
CREATE TABLE "timelines" (
  "timeline_id" text NOT NULL,
  "project_id" uuid NOT NULL,
  "ancestor_timeline_id" text NULL,
  "ancestor_lsn" bigint NULL,
  "archived" boolean NOT NULL DEFAULT false,
  "created_at" timestamptz NOT NULL,
  "deleted_at" timestamptz NULL,
  PRIMARY KEY ("timeline_id"),
  CONSTRAINT "timelines_ancestor_timeline_id_fkey" FOREIGN KEY ("ancestor_timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "timelines_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "timelines_ancestor_lsn_check" CHECK (ancestor_lsn >= 0),
  CONSTRAINT "timelines_check" CHECK ((ancestor_timeline_id IS NULL) = (ancestor_lsn IS NULL)),
  CONSTRAINT "timelines_timeline_id_check" CHECK (timeline_id ~ '^[0-9a-f]{32}$'::text)
);
-- Create index "timelines_ancestor_idx" to table: "timelines"
CREATE INDEX "timelines_ancestor_idx" ON "timelines" ("ancestor_timeline_id") WHERE (ancestor_timeline_id IS NOT NULL);
-- Create index "timelines_project_idx" to table: "timelines"
CREATE INDEX "timelines_project_idx" ON "timelines" ("project_id");
-- Create "branches" table
CREATE TABLE "branches" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "name" text NOT NULL,
  "kind" text NOT NULL,
  "parent_id" uuid NULL,
  "current_timeline_id" text NOT NULL,
  "is_default" boolean NOT NULL DEFAULT false,
  "protected" boolean NOT NULL DEFAULT false,
  "archived" boolean NOT NULL DEFAULT false,
  "expires_at" timestamptz NULL,
  "ttl_seconds" bigint NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  "deleted_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "branches_current_timeline_id_fkey" FOREIGN KEY ("current_timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branches_parent_id_fkey" FOREIGN KEY ("parent_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branches_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "branches_check" CHECK ((expires_at IS NULL) = (ttl_seconds IS NULL)),
  CONSTRAINT "branches_check1" CHECK (NOT ((expires_at IS NOT NULL) AND (is_default OR protected))),
  CONSTRAINT "branches_check2" CHECK ((kind <> 'schema_only'::text) OR (parent_id IS NULL)),
  CONSTRAINT "branches_kind_check" CHECK (kind = ANY (ARRAY['standard'::text, 'schema_only'::text, 'backup'::text])),
  CONSTRAINT "branches_name_check" CHECK ((length(name) >= 1) AND (length(name) <= 256)),
  CONSTRAINT "branches_ttl_seconds_check" CHECK ((ttl_seconds > 0) AND (ttl_seconds <= 2592000))
);
-- Create index "branches_default_idx" to table: "branches"
CREATE UNIQUE INDEX "branches_default_idx" ON "branches" ("project_id") WHERE (is_default AND (deleted_at IS NULL));
-- Create index "branches_expiry_idx" to table: "branches"
CREATE INDEX "branches_expiry_idx" ON "branches" ("expires_at") WHERE ((expires_at IS NOT NULL) AND (deleted_at IS NULL));
-- Create index "branches_name_idx" to table: "branches"
CREATE UNIQUE INDEX "branches_name_idx" ON "branches" ("project_id", "name") WHERE (deleted_at IS NULL);
-- Create index "branches_parent_idx" to table: "branches"
CREATE INDEX "branches_parent_idx" ON "branches" ("parent_id") WHERE (parent_id IS NOT NULL);
-- Create "compute_events" table
CREATE TABLE "compute_events" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "branch_id" uuid NOT NULL,
  "endpoint_id" text NOT NULL,
  "compute_id" text NOT NULL,
  "kind" text NOT NULL,
  "cu" double precision NULL,
  "at" timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "compute_events_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "compute_events_cu_check" CHECK (cu > (0)::double precision),
  CONSTRAINT "compute_events_kind_check" CHECK (kind = ANY (ARRAY['start'::text, 'suspend'::text, 'cu_change'::text]))
);
-- Create index "compute_events_project_idx" to table: "compute_events"
CREATE INDEX "compute_events_project_idx" ON "compute_events" ("project_id", "at");
-- Create "roles" table
CREATE TABLE "roles" (
  "branch_id" uuid NOT NULL,
  "name" text NOT NULL,
  "scram_verifier" text NOT NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("branch_id", "name"),
  CONSTRAINT "roles_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "roles_name_check" CHECK ((length(name) >= 1) AND (length(name) <= 63)),
  CONSTRAINT "roles_scram_verifier_check" CHECK (scram_verifier ~~ 'SCRAM-SHA-256$%'::text)
);
-- Create "databases" table
CREATE TABLE "databases" (
  "branch_id" uuid NOT NULL,
  "name" text NOT NULL,
  "owner_name" text NOT NULL,
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("branch_id", "name"),
  CONSTRAINT "databases_branch_id_owner_name_fkey" FOREIGN KEY ("branch_id", "owner_name") REFERENCES "roles" ("branch_id", "name") ON UPDATE NO ACTION ON DELETE RESTRICT,
  CONSTRAINT "databases_name_check" CHECK ((length(name) >= 1) AND (length(name) <= 63))
);
-- Create "endpoints" table
CREATE TABLE "endpoints" (
  "id" text NOT NULL,
  "project_id" uuid NOT NULL,
  "branch_id" uuid NOT NULL,
  "type" text NOT NULL,
  "min_cu" double precision NOT NULL,
  "max_cu" double precision NOT NULL,
  "suspend_timeout_seconds" bigint NOT NULL,
  "pg_settings" jsonb NOT NULL DEFAULT '{}',
  "state" text NOT NULL,
  "generation" bigint NOT NULL DEFAULT 0,
  "compute_id" text NULL,
  "image_version" text NULL,
  "last_started_at" timestamptz NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  "deleted_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "endpoints_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "endpoints_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "endpoints_check" CHECK (max_cu >= min_cu),
  CONSTRAINT "endpoints_id_check" CHECK ((id ~ '^ep-[a-z0-9-]+$'::text) AND (length(id) <= 56)),
  CONSTRAINT "endpoints_min_cu_check" CHECK (min_cu > (0)::double precision),
  CONSTRAINT "endpoints_state_check" CHECK (state = ANY (ARRAY['init'::text, 'starting'::text, 'active'::text, 'suspending'::text, 'idle'::text, 'restarting'::text, 'failed'::text])),
  CONSTRAINT "endpoints_suspend_timeout_seconds_check" CHECK (suspend_timeout_seconds >= '-1'::integer),
  CONSTRAINT "endpoints_type_check" CHECK (type = ANY (ARRAY['read_write'::text, 'read_only'::text]))
);
-- Create index "endpoints_compute_idx" to table: "endpoints"
CREATE UNIQUE INDEX "endpoints_compute_idx" ON "endpoints" ("compute_id") WHERE (compute_id IS NOT NULL);
-- Create index "endpoints_primary_idx" to table: "endpoints"
CREATE UNIQUE INDEX "endpoints_primary_idx" ON "endpoints" ("branch_id") WHERE ((type = 'read_write'::text) AND (deleted_at IS NULL));
-- Create index "endpoints_project_idx" to table: "endpoints"
CREATE INDEX "endpoints_project_idx" ON "endpoints" ("project_id") WHERE (deleted_at IS NULL);
-- Create index "endpoints_running_idx" to table: "endpoints"
CREATE INDEX "endpoints_running_idx" ON "endpoints" ("state") WHERE (state = ANY (ARRAY['starting'::text, 'active'::text, 'restarting'::text, 'suspending'::text]));
-- Create "ip_allow_rules" table
CREATE TABLE "ip_allow_rules" (
  "project_id" uuid NOT NULL,
  "cidr" cidr NOT NULL,
  "protected_branches_only" boolean NOT NULL DEFAULT false,
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("project_id", "cidr"),
  CONSTRAINT "ip_allow_rules_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
-- Create "operations" table
CREATE TABLE "operations" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "branch_id" uuid NULL,
  "endpoint_id" text NULL,
  "action" text NOT NULL,
  "status" text NOT NULL,
  "error" text NOT NULL DEFAULT '',
  "attempt" integer NOT NULL DEFAULT 0,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "operations_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "operations_status_check" CHECK (status = ANY (ARRAY['scheduling'::text, 'running'::text, 'finished'::text, 'skipped'::text, 'failed'::text, 'error'::text, 'cancelling'::text, 'cancelled'::text]))
);
-- Create index "operations_project_idx" to table: "operations"
CREATE INDEX "operations_project_idx" ON "operations" ("project_id", "id" DESC);
-- Create index "operations_unfinished_idx" to table: "operations"
CREATE INDEX "operations_unfinished_idx" ON "operations" ("project_id", "branch_id") WHERE (status = ANY (ARRAY['scheduling'::text, 'running'::text, 'error'::text, 'cancelling'::text]));
