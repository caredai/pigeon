-- Create "time_travel_computes" table
CREATE TABLE "time_travel_computes" (
  "compute_id" text NOT NULL,
  "endpoint_id" text NOT NULL,
  "project_id" uuid NOT NULL,
  "branch_id" uuid NOT NULL,
  "timeline_id" text NOT NULL,
  "lsn" bigint NOT NULL,
  "runtime_key" text NOT NULL,
  "created_at" timestamptz NOT NULL,
  PRIMARY KEY ("compute_id"),
  CONSTRAINT "time_travel_computes_endpoint_id_timeline_id_lsn_key" UNIQUE ("endpoint_id", "timeline_id", "lsn"),
  CONSTRAINT "time_travel_computes_runtime_key_key" UNIQUE ("runtime_key"),
  CONSTRAINT "time_travel_computes_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "time_travel_computes_endpoint_id_fkey" FOREIGN KEY ("endpoint_id") REFERENCES "endpoints" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "time_travel_computes_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "time_travel_computes_timeline_id_fkey" FOREIGN KEY ("timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "time_travel_computes_lsn_check" CHECK (lsn > 0)
);
-- Create index "time_travel_computes_created_idx" to table: "time_travel_computes"
CREATE INDEX "time_travel_computes_created_idx" ON "time_travel_computes" ("created_at");
