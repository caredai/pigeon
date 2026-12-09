-- Modify "branch_anonymizations" table
ALTER TABLE "branch_anonymizations" ADD CONSTRAINT "branch_anonymizations_masked_lsn_check" CHECK (masked_lsn > 0), ADD COLUMN "masked_lsn" bigint NULL;
