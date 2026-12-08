-- Create "data_apis" table
CREATE TABLE "data_apis" (
  "branch_id" uuid NOT NULL,
  "project_id" uuid NOT NULL,
  "database" text NOT NULL,
  "provider_name" text NOT NULL DEFAULT '',
  "jwks_urls" text[] NOT NULL DEFAULT '{}',
  "jwks" bytea NULL,
  "jwt_audience" text NOT NULL DEFAULT '',
  "schemas" text[] NOT NULL,
  "anon_role" text NOT NULL,
  "max_rows" integer NOT NULL DEFAULT 0,
  "schema_auto_reload" boolean NOT NULL DEFAULT false,
  "status" text NOT NULL,
  "error" text NOT NULL DEFAULT '',
  "generation" bigint NOT NULL,
  "authenticator_verifier" text NOT NULL,
  "sealed_authenticator_password" bytea NOT NULL,
  "admin_verifier" text NOT NULL,
  "sealed_admin_password" bytea NOT NULL,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("branch_id"),
  CONSTRAINT "data_apis_branch_id_fkey" FOREIGN KEY ("branch_id") REFERENCES "branches" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "data_apis_project_id_fkey" FOREIGN KEY ("project_id") REFERENCES "projects" ("id") ON UPDATE NO ACTION ON DELETE CASCADE,
  CONSTRAINT "data_apis_check" CHECK ((cardinality(jwks_urls) > 0) OR (jwks IS NOT NULL)),
  CONSTRAINT "data_apis_max_rows_check" CHECK (max_rows >= 0),
  CONSTRAINT "data_apis_schemas_check" CHECK (cardinality(schemas) > 0),
  CONSTRAINT "data_apis_status_check" CHECK (status = ANY (ARRAY['provisioning'::text, 'ready'::text, 'failed'::text, 'disabled'::text]))
);
-- Create index "data_apis_project_idx" to table: "data_apis"
CREATE INDEX "data_apis_project_idx" ON "data_apis" ("project_id");
