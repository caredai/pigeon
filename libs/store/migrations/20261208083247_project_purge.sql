-- Create index "operations_stale_idx" to table: "operations"
CREATE INDEX "operations_stale_idx" ON "operations" ("updated_at") WHERE (status = ANY (ARRAY['scheduling'::text, 'running'::text, 'error'::text, 'cancelling'::text]));
-- Drop index "projects_purge_idx" from table: "projects"
DROP INDEX "projects_purge_idx";
-- Modify "projects" table
ALTER TABLE "projects" ADD CONSTRAINT "projects_purged_check" CHECK ((purged_at IS NULL) OR (deleted_at IS NOT NULL)), ADD COLUMN "purged_at" timestamptz NULL;
-- Create index "projects_purge_idx" to table: "projects"
CREATE INDEX "projects_purge_idx" ON "projects" ("deleted_at") WHERE ((deleted_at IS NOT NULL) AND (purged_at IS NULL));
