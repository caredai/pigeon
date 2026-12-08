-- Modify "projects" table
ALTER TABLE "projects" ADD COLUMN "logical_replication" boolean NOT NULL DEFAULT false;
