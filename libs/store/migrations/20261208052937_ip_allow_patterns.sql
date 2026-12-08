-- Modify "ip_allow_rules" table
ALTER TABLE "ip_allow_rules" DROP CONSTRAINT "ip_allow_rules_pkey", ADD CONSTRAINT "ip_allow_rules_pattern_check" CHECK ((length(pattern) >= 1) AND (length(pattern) <= 100)), DROP COLUMN "cidr", ADD COLUMN "pattern" text NOT NULL, ADD PRIMARY KEY ("project_id", "pattern");
