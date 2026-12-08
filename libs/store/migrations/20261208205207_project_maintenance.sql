-- Modify "projects" table
ALTER TABLE "projects" ADD COLUMN "maintenance_window" jsonb NULL, ADD COLUMN "maintenance_scheduled_for" timestamptz NULL;
