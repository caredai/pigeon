-- Modify "project_telemetry_exports" table
ALTER TABLE "project_telemetry_exports" ADD COLUMN "resource_attributes" jsonb NOT NULL DEFAULT '{}';
