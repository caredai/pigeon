-- Create "branch_restores" table
CREATE TABLE "branch_restores" (
  "operation_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "branch_id" uuid NOT NULL,
  "source_branch_id" uuid NOT NULL,
  "old_timeline_id" text NOT NULL,
  "new_timeline_id" text NOT NULL,
  "backup_branch_id" uuid NULL,
  "backup_branch_name" text NULL,
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("operation_id"),
  CONSTRAINT "branch_restores_new_timeline_id_key" UNIQUE ("new_timeline_id"),
  CONSTRAINT "branch_restores_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branch_restores_new_timeline_id_fkey" FOREIGN KEY ("new_timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branch_restores_old_timeline_id_fkey" FOREIGN KEY ("old_timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branch_restores_operation_id_fkey" FOREIGN KEY ("operation_id") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "branch_restores_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "branch_restores_source_branch_id_fkey" FOREIGN KEY ("source_branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branch_restores_backup_branch_name_check" CHECK ((length(backup_branch_name) >= 1) AND (length(backup_branch_name) <= 256)),
  CONSTRAINT "branch_restores_check" CHECK ((backup_branch_id IS NULL) = (backup_branch_name IS NULL))
);
-- Create index "branch_restores_branch_idx" to table: "branch_restores"
CREATE INDEX "branch_restores_branch_idx" ON "branch_restores" ("branch_id");
