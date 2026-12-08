-- Modify "projects" table
ALTER TABLE "projects" ADD COLUMN "protected_child_passwords" boolean NOT NULL DEFAULT false;
