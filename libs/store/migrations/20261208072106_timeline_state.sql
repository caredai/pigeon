-- Modify "timelines" table
ALTER TABLE "timelines" ADD CONSTRAINT "timelines_state_check" CHECK (state = ANY (ARRAY['creating'::text, 'ready'::text])), ADD COLUMN "state" text NOT NULL DEFAULT 'creating';
