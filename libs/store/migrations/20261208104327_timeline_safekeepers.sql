-- Create "timeline_safekeepers" table
CREATE TABLE "timeline_safekeepers" (
  "timeline_id" text NOT NULL,
  "node_id" bigint NOT NULL,
  "tenant_id" text NOT NULL,
  "generation" bigint NOT NULL,
  "addr" text NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("timeline_id", "node_id"),
  CONSTRAINT "timeline_safekeepers_addr_check" CHECK (addr <> ''::text),
  CONSTRAINT "timeline_safekeepers_generation_check" CHECK ((generation > 0) AND (generation < '4294967296'::bigint)),
  CONSTRAINT "timeline_safekeepers_node_id_check" CHECK (node_id > 0),
  CONSTRAINT "timeline_safekeepers_tenant_id_check" CHECK (tenant_id ~ '^[0-9a-f]{32}$'::text),
  CONSTRAINT "timeline_safekeepers_timeline_id_check" CHECK (timeline_id ~ '^[0-9a-f]{32}$'::text)
);
-- Create index "timeline_safekeepers_tenant_idx" to table: "timeline_safekeepers"
CREATE INDEX "timeline_safekeepers_tenant_idx" ON "timeline_safekeepers" ("tenant_id");
