-- Modify "projects" table
ALTER TABLE "projects" ADD CONSTRAINT "projects_storage_used_bytes_check" CHECK (storage_used_bytes >= 0), ADD COLUMN "owner_principal" text NOT NULL DEFAULT '', ADD COLUMN "storage_used_bytes" bigint NOT NULL DEFAULT 0;
-- Create index "projects_owner_idx" to table: "projects"
CREATE INDEX "projects_owner_idx" ON "projects" ("owner_principal", "id") WHERE (owner_principal <> ''::text);
