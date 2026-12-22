-- Modify "data_apis" table
ALTER TABLE "data_apis" ADD COLUMN "jwt_audiences" text[] NOT NULL DEFAULT '{}';
-- Modify "project_telemetry_exports" table
ALTER TABLE "project_telemetry_exports" ADD CONSTRAINT "project_telemetry_exports_protocol_check" CHECK (protocol = ANY (ARRAY['otlp_http'::text, 'otlp_grpc'::text, 'datadog'::text])), ADD COLUMN "protocol" text NOT NULL DEFAULT 'otlp_http';
-- Modify "projects" table
ALTER TABLE "projects" ADD COLUMN "preload_libraries" text[] NULL, ADD COLUMN "cron_database_name" text NOT NULL DEFAULT '';
-- Modify "snapshots" table
ALTER TABLE "snapshots" ADD CONSTRAINT "snapshots_incremental_size_check" CHECK (incremental_size >= 0), ADD COLUMN "incremental_size" bigint NULL;
-- Modify "timelines" table
ALTER TABLE "timelines" ADD COLUMN "drop_slots_pending" boolean NOT NULL DEFAULT false;
