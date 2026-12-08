-- Modify "databases" table
ALTER TABLE "databases" ADD COLUMN "deleted_at" timestamptz NULL;
-- Modify "roles" table
ALTER TABLE "roles" ADD COLUMN "deleted_at" timestamptz NULL;
