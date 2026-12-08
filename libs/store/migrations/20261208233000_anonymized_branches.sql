-- Modify "branches" table
ALTER TABLE "branches" DROP CONSTRAINT "branches_kind_check", ADD CONSTRAINT "branches_kind_check" CHECK (kind = ANY (ARRAY['standard'::text, 'schema_only'::text, 'backup'::text, 'anonymized'::text]));
-- Create "branch_anonymizations" table
CREATE TABLE "branch_anonymizations" (
  "branch_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "source_branch_id" uuid NOT NULL,
  "state" text NOT NULL,
  "status_message" text NOT NULL DEFAULT '',
  "failed_at" timestamptz NULL,
  "rules" jsonb NOT NULL DEFAULT '[]',
  "rules_pending" boolean NOT NULL DEFAULT false,
  "init_operation_id" uuid NOT NULL,
  "operation_id" uuid NULL,
  "compute_id" text NULL,
  "role_verifier" text NULL,
  "started_at" timestamptz NULL,
  "anonymized_at" timestamptz NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("branch_id"),
  CONSTRAINT "branch_anonymizations_compute_id_key" UNIQUE ("compute_id"),
  CONSTRAINT "branch_anonymizations_init_operation_id_key" UNIQUE ("init_operation_id"),
  CONSTRAINT "branch_anonymizations_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "branch_anonymizations_init_operation_id_fkey" FOREIGN KEY ("init_operation_id") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "branch_anonymizations_operation_id_fkey" FOREIGN KEY ("operation_id") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE SET NULL,
  CONSTRAINT "branch_anonymizations_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "branch_anonymizations_source_branch_id_fkey" FOREIGN KEY ("source_branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "branch_anonymizations_check" CHECK ((failed_at IS NOT NULL) = (state = ANY (ARRAY['initialization_error'::text, 'error'::text]))),
  CONSTRAINT "branch_anonymizations_rules_check" CHECK (jsonb_typeof(rules) = 'array'::text),
  CONSTRAINT "branch_anonymizations_state_check" CHECK (state = ANY (ARRAY['created'::text, 'initialized'::text, 'initialization_error'::text, 'anonymizing'::text, 'anonymized'::text, 'error'::text]))
);
-- Create index "branch_anonymizations_source_idx" to table: "branch_anonymizations"
CREATE INDEX "branch_anonymizations_source_idx" ON "branch_anonymizations" ("source_branch_id");
