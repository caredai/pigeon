-- Create "project_telemetry_exports" table
CREATE TABLE "project_telemetry_exports" (
  "project_id" uuid NOT NULL,
  "otlp_endpoint" text NOT NULL,
  "header_names" text[] NOT NULL DEFAULT '{}',
  "sealed_headers" bytea NULL,
  "metrics" boolean NOT NULL,
  "logs" boolean NOT NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("project_id"),
  CONSTRAINT "project_telemetry_exports_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "project_telemetry_exports_check" CHECK (metrics OR logs),
  CONSTRAINT "project_telemetry_exports_otlp_endpoint_check" CHECK ((length(otlp_endpoint) >= 1) AND (length(otlp_endpoint) <= 2048))
);
