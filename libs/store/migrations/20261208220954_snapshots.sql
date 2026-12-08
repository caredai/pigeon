-- Modify "branch_restores" table
ALTER TABLE "branch_restores" ADD CONSTRAINT "branch_restores_check1" CHECK ((source_branch_id IS NULL) <> (source_snapshot_id IS NULL)), ALTER COLUMN "source_branch_id" DROP NOT NULL, ADD COLUMN "source_snapshot_id" uuid NULL;
-- Modify "timelines" table
ALTER TABLE "timelines" ADD COLUMN "source_snapshot_id" uuid NULL;
-- Create "backup_schedules" table
CREATE TABLE "backup_schedules" (
  "branch_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "frequency" text NOT NULL,
  "hour" smallint NOT NULL,
  "weekday" smallint NOT NULL DEFAULT 0,
  "day_of_month" smallint NOT NULL DEFAULT 0,
  "retention_seconds" bigint NOT NULL,
  "next_at" timestamptz NOT NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("branch_id", "frequency"),
  CONSTRAINT "backup_schedules_check" CHECK ((frequency = 'weekly'::text) = (weekday > 0)),
  CONSTRAINT "backup_schedules_check1" CHECK ((frequency = 'monthly'::text) = (day_of_month > 0)),
  CONSTRAINT "backup_schedules_day_of_month_check" CHECK ((day_of_month >= 0) AND (day_of_month <= 28)),
  CONSTRAINT "backup_schedules_frequency_check" CHECK (frequency = ANY (ARRAY['daily'::text, 'weekly'::text, 'monthly'::text])),
  CONSTRAINT "backup_schedules_hour_check" CHECK ((hour >= 0) AND (hour <= 23)),
  CONSTRAINT "backup_schedules_retention_seconds_check" CHECK ((retention_seconds >= 3600) AND (retention_seconds <= 31622400)),
  CONSTRAINT "backup_schedules_weekday_check" CHECK ((weekday >= 0) AND (weekday <= 7))
);
-- Create index "backup_schedules_next_idx" to table: "backup_schedules"
CREATE INDEX "backup_schedules_next_idx" ON "backup_schedules" ("next_at");
-- Create "snapshots" table
CREATE TABLE "snapshots" (
  "id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "name" text NOT NULL,
  "source_branch_id" uuid NOT NULL,
  "timeline_id" text NOT NULL,
  "source_timestamp" timestamptz NULL,
  "frequency" text NULL,
  "expires_at" timestamptz NULL,
  "operation_id" uuid NOT NULL,
  "delete_operation_id" uuid NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  "deleted_at" timestamptz NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "snapshots_delete_operation_id_key" UNIQUE ("delete_operation_id"),
  CONSTRAINT "snapshots_operation_id_key" UNIQUE ("operation_id"),
  CONSTRAINT "snapshots_timeline_id_key" UNIQUE ("timeline_id"),
  CONSTRAINT "snapshots_frequency_check" CHECK (frequency = ANY (ARRAY['daily'::text, 'weekly'::text, 'monthly'::text])),
  CONSTRAINT "snapshots_name_check" CHECK ((length(name) >= 1) AND (length(name) <= 256))
);
-- Create index "snapshots_deleted_timeline_idx" to table: "snapshots"
CREATE INDEX "snapshots_deleted_timeline_idx" ON "snapshots" ("timeline_id") WHERE (deleted_at IS NOT NULL);
-- Create index "snapshots_expiry_idx" to table: "snapshots"
CREATE INDEX "snapshots_expiry_idx" ON "snapshots" ("expires_at") WHERE ((expires_at IS NOT NULL) AND (deleted_at IS NULL));
-- Create index "snapshots_project_idx" to table: "snapshots"
CREATE INDEX "snapshots_project_idx" ON "snapshots" ("project_id") WHERE (deleted_at IS NULL);
-- Modify "branch_restores" table
ALTER TABLE "branch_restores" ADD CONSTRAINT "branch_restores_source_snapshot_fk" FOREIGN KEY ("source_snapshot_id") REFERENCES "snapshots" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- Modify "timelines" table
ALTER TABLE "timelines" ADD CONSTRAINT "timelines_source_snapshot_fk" FOREIGN KEY ("source_snapshot_id") REFERENCES "snapshots" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION;
-- Modify "backup_schedules" table
ALTER TABLE "backup_schedules" ADD CONSTRAINT "backup_schedules_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE CASCADE, ADD CONSTRAINT "backup_schedules_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
-- Modify "snapshots" table
ALTER TABLE "snapshots" ADD CONSTRAINT "snapshots_delete_operation_id_fkey" FOREIGN KEY ("delete_operation_id") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE, ADD CONSTRAINT "snapshots_operation_id_fkey" FOREIGN KEY ("operation_id") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE, ADD CONSTRAINT "snapshots_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE, ADD CONSTRAINT "snapshots_source_branch_id_fkey" FOREIGN KEY ("source_branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION, ADD CONSTRAINT "snapshots_timeline_id_fkey" FOREIGN KEY ("timeline_id") REFERENCES "timelines" ("timeline_id") ON UPDATE NO ACTION ON DELETE NO ACTION;
