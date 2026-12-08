-- Create "schema_branch_copies" table
CREATE TABLE "schema_branch_copies" (
  "branch_id" uuid NOT NULL,
  "operation_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "source_branch_id" uuid NOT NULL,
  "source_timeline_id" text NULL,
  "source_lsn" bigint NULL,
  "source_compute_id" text NULL,
  "target_compute_id" text NULL,
  "role_verifier" text NULL,
  "load_started_at" timestamptz NULL,
  "loaded_at" timestamptz NULL,
  "finished_at" timestamptz NULL,
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("branch_id"),
  CONSTRAINT "schema_branch_copies_operation_id_key" UNIQUE ("operation_id"),
  CONSTRAINT "schema_branch_copies_source_compute_id_key" UNIQUE ("source_compute_id"),
  CONSTRAINT "schema_branch_copies_target_compute_id_key" UNIQUE ("target_compute_id"),
  CONSTRAINT "schema_branch_copies_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "schema_branch_copies_operation_id_fkey" FOREIGN KEY ("operation_id") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "schema_branch_copies_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "schema_branch_copies_source_branch_id_fkey" FOREIGN KEY ("source_branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "schema_branch_copies_source_timeline_id_fkey" FOREIGN KEY ("source_timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "schema_branch_copies_check" CHECK ((source_timeline_id IS NULL) = (source_lsn IS NULL)),
  CONSTRAINT "schema_branch_copies_source_lsn_check" CHECK (source_lsn > 0)
);
-- Create index "schema_branch_copies_source_idx" to table: "schema_branch_copies"
CREATE INDEX "schema_branch_copies_source_idx" ON "schema_branch_copies" ("source_branch_id");
