-- Create "tenant_shards" table
CREATE TABLE "tenant_shards" (
  "tenant_id" text NOT NULL,
  "shard_number" smallint NOT NULL,
  "shard_count" smallint NOT NULL,
  "stripe_size" bigint NOT NULL,
  "node_id" bigint NOT NULL,
  "pageserver_url" text NOT NULL,
  "preferred_az" text NOT NULL DEFAULT '',
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("tenant_id", "shard_number"),
  CONSTRAINT "tenant_shards_node_id_check" CHECK (node_id > 0),
  CONSTRAINT "tenant_shards_number_check" CHECK (shard_number < GREATEST((shard_count)::integer, 1)),
  CONSTRAINT "tenant_shards_shard_count_check" CHECK ((shard_count = 0) OR ((shard_count >= 2) AND (shard_count <= 255))),
  CONSTRAINT "tenant_shards_shard_number_check" CHECK ((shard_number >= 0) AND (shard_number < 256)),
  CONSTRAINT "tenant_shards_stripe_size_check" CHECK ((stripe_size >= 0) AND (stripe_size < '4294967296'::bigint)),
  CONSTRAINT "tenant_shards_tenant_id_check" CHECK (tenant_id ~ '^[0-9a-f]{32}$'::text)
);
