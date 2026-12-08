-- Modify "operations" table
ALTER TABLE "operations" ADD CONSTRAINT "operations_check" CHECK (depends_on < id), ADD COLUMN "depends_on" uuid NULL, ADD CONSTRAINT "operations_depends_on_fkey" FOREIGN KEY ("depends_on") REFERENCES "operations" ("id") ON UPDATE NO ACTION ON DELETE CASCADE;
