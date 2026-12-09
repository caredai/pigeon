-- Modify "snapshots" table
ALTER TABLE "snapshots" ADD CONSTRAINT "snapshots_logical_size_check" CHECK (logical_size >= 0), ADD COLUMN "logical_size" bigint NULL;
