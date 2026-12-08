-- Create index "branch_restores_old_timeline_idx" to table: "branch_restores"
CREATE INDEX "branch_restores_old_timeline_idx" ON "branch_restores" ("old_timeline_id");
-- Create index "branches_timeline_idx" to table: "branches"
CREATE INDEX "branches_timeline_idx" ON "branches" ("current_timeline_id");
-- Create index "timelines_live_idx" to table: "timelines"
CREATE INDEX "timelines_live_idx" ON "timelines" ("created_at") WHERE (deleted_at IS NULL);
