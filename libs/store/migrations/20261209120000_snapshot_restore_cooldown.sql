-- Modify "branches" table
ALTER TABLE "branches" ADD COLUMN "snapshot_restored_at" timestamptz NULL;
