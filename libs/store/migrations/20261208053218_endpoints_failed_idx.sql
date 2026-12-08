-- Create index "endpoints_failed_idx" to table: "endpoints"
CREATE INDEX "endpoints_failed_idx" ON "endpoints" ("updated_at") WHERE (state = 'failed'::text);
