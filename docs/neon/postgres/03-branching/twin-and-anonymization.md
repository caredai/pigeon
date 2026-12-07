---
title: "Neon Twin and Data Anonymization"
category: "Branching"
lang: en
canonical: "./twin-and-anonymization.md"
fetched_at: "2026-12-06"
sources:
  - title: "Create a Neon Twin"
    url: "https://neon.com/docs/guides/neon-twin-intro"
    last_updated: "2026-11-13"
  - title: "Full Twin with pg_dump and pg_restore"
    url: "https://neon.com/docs/guides/neon-twin-full-pg-dump-restore"
    last_updated: "2026-11-13"
  - title: "Partial Twin with pg_dump, pg_restore, and psql"
    url: "https://neon.com/docs/guides/neon-twin-partial-pg-dump-restore"
    last_updated: "2026-11-13"
  - title: "Data anonymization"
    url: "https://neon.com/docs/workflows/data-anonymization"
    last_updated: "2026-11-20"
  - title: "Data anonymization API reference"
    url: "https://neon.com/docs/workflows/data-anonymization-api"
    last_updated: "2026-11-10"
  - title: "Data anonymization with GitHub Actions"
    url: "https://neon.com/docs/workflows/data-anonymization-github-actions"
    last_updated: "2026-11-20"
---

# Neon Twin and Data Anonymization

> Languages: **English** | [简体中文](./twin-and-anonymization.zh-CN.md)

## Neon Twin Overview

> Source: [Create a Neon Twin](https://neon.com/docs/guides/neon-twin-intro) (updated 2026-11-13)

A **Neon Twin** is a full or partial clone of an external production or staging database hosted on Neon. It keeps development and testing isolated from production, stays synchronized via scheduled or PR-merge CI jobs, and lets developers spin up instant Neon branches from the Twin.

| Mode | Scope | Mechanism | Best For |
| :--- | :--- | :--- | :--- |
| **Full Twin** | Complete schema and all rows | `pg_dump -Fc` + `pg_restore` | Workloads needing full production data fidelity |
| **Partial Twin** | Full schema + row-limited subsets of selected tables | `pg_dump --schema-only` + `psql \copy` + `pg_restore --schema-only` | Large production databases where dev/test only needs a lightweight slice |

---

## Full Twin vs. Partial Twin Workflows

### Full Twin (`pg_dump` and `pg_restore`)

> Source: [Full Twin with pg_dump and pg_restore](https://neon.com/docs/guides/neon-twin-full-pg-dump-restore) (updated 2026-11-13)

- **Connection strings**: Always use **unpooled** connection strings for `PROD_DATABASE_URL` and `DEV_DATABASE_URL` when pointing to Neon; avoid running `pg_dump` over pooled connections.
- **Postgres version**: Set `PG_VERSION` to the same major version as your production database or newer (`pg_dump` refuses to dump a server running a newer major version).
- **Key flags**:
  - `pg_dump`: `-Fc` (custom archive format), `-f` (output file).
  - `pg_restore`: `--clean` (drop objects before recreating), `--if-exists` (avoid drop errors), `--no-owner` (reassign ownership to restore role), `--no-acl` (omit `GRANT`/`REVOKE`), `-d` (target DB).

```yaml
# Core GitHub Actions pattern (.github/workflows/create-neon-twin.yml)
on:
  schedule:
    - cron: '0 0 * * *'
  pull_request:
    types: [closed]
    branches: [main]
  workflow_dispatch:

jobs:
  dump-and-restore:
    runs-on: ubuntu-latest
    concurrency:
      group: 'dump-and-restore'
      cancel-in-progress: true
    if: |
      github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' ||
      (github.event_name == 'pull_request' && github.event.pull_request.merged == true)
    steps:
      # Install postgresql-${PG_VERSION} and set POSTGRES=/usr/lib/postgresql/${PG_VERSION}/bin
      - name: Dump and restore data
        run: |
          $POSTGRES/pg_dump -Fc -f "${{ github.workspace }}/dump-file.bak" "${{ env.PROD_DATABASE_URL }}"
          $POSTGRES/pg_restore --clean --no-owner --no-acl --if-exists \
            -d "${{ env.DEV_DATABASE_URL }}" "${{ github.workspace }}/dump-file.bak"
```

- **Job duration limit**: GitHub-hosted runners enforce a **6-hour** per-job limit; use self-hosted runners for databases whose dump/restore exceeds 6 hours.

### Partial Twin (`pg_dump`, `pg_restore`, and `psql`)

> Source: [Partial Twin with pg_dump, pg_restore, and psql](https://neon.com/docs/guides/neon-twin-partial-pg-dump-restore) (updated 2026-11-13)

A Partial Twin separates schema export from selective CSV row extraction:

1. Dump schema only: `pg_dump -Fc --schema-only -f all-schema.bak "$PROD_DATABASE_URL"`.
2. Export row subsets via `psql -c "\copy (SELECT ...) TO 'subset.csv' WITH CSV HEADER"`.
3. Reset target `public` schema (`DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;`).
4. Restore schema only: `pg_restore --clean --no-owner --no-acl --if-exists --schema-only -d "$DEV_DATABASE_URL" all-schema.bak`.
5. Load CSV subsets via `psql -c "\copy public.<table> FROM 'subset.csv' WITH CSV HEADER"`.

**Multi-table foreign key integrity**: When subsetting tables with foreign keys (e.g., `transactions` referencing `products.product_id` and `users.user_id`), filter parent table exports so all referenced keys exist, and restore parent tables **before** child tables:

```bash
# Export parent and child subsets preserving FK references
psql "$PROD_DATABASE_URL" -c "\copy (SELECT * FROM products ORDER BY product_id DESC LIMIT 50) TO 'products.csv' WITH CSV HEADER"
psql "$PROD_DATABASE_URL" -c "\copy (SELECT * FROM transactions WHERE product_id IN (SELECT product_id FROM products ORDER BY product_id DESC LIMIT 10)) TO 'transactions.csv' WITH CSV HEADER"
psql "$PROD_DATABASE_URL" -c "\copy (SELECT * FROM users WHERE user_id IN (SELECT user_id FROM transactions WHERE product_id IN (SELECT product_id FROM products ORDER BY product_id DESC LIMIT 10))) TO 'users.csv' WITH CSV HEADER"

# Restore parent tables first, then child table
psql "$DEV_DATABASE_URL" -c "\copy public.users FROM 'users.csv' WITH CSV HEADER"
psql "$DEV_DATABASE_URL" -c "\copy public.products FROM 'products.csv' WITH CSV HEADER"
psql "$DEV_DATABASE_URL" -c "\copy public.transactions FROM 'transactions.csv' WITH CSV HEADER"
```

Partial Twin shares the same unpooled connection requirement, `PG_VERSION` rule, PR-merge concurrency setup, and 6-hour GitHub Actions job limit as Full Twin.

---

## Data Anonymization (Static Masking)

> Source: [Data anonymization](https://neon.com/docs/workflows/data-anonymization) (updated 2026-11-20)

> **Beta:** Data anonymization is in beta and supports **Postgres 14 through 18** only (**Postgres 19 is not supported yet** because the `anon` extension does not support PG 19).

Anonymized branches use the **PostgreSQL Anonymizer** (`anon`) extension to perform **static masking**, permanently replacing PII in the branch copy while leaving the parent branch untouched.

- **Static masking semantics**: Data is transformed when anonymization runs. Rerunning anonymization applies rules to the branch's **already-masked** data, not fresh parent data. To refresh from production, create a new anonymized branch.
- **Interchangeable interfaces**: Rules can be defined and read via **Console**, **REST API**, or **SQL** (`SECURITY LABEL`), and all three stay in sync. Console provides a curated dropdown of common functions and displays custom API/SQL expressions as text while preserving them.
- **SQL rule management** (requires the branch to have reached `anonymized` state first, then trigger anonymization via Console or API):
  ```sql
  -- Add or update a masking rule
  SECURITY LABEL FOR anon ON COLUMN users.email
  IS 'MASKED WITH FUNCTION anon.dummy_free_email()';

  -- Remove a masking rule
  SECURITY LABEL FOR anon ON COLUMN users.email IS NULL;

  -- Inspect all active rules (from Console, API, or SQL)
  SELECT relnamespace, relname, attname, masking_function, masking_value
  FROM anon.pg_masking_rules
  ORDER BY relname, attname;
  ```

### Constraints & Limitations

- **Branch unavailability**: The branch cannot accept connections while anonymization is running.
- **Restricted operations**: Anonymized branches **cannot** be reset from parent, restored, or have their `read_write` endpoint deleted.
- **Foreign keys**: Foreign key columns **cannot** be masked directly. Mask the referenced primary key column instead; Neon temporarily modifies foreign key constraints to cascade updates during anonymization and restores them afterward.
- **Unique constraints**: Masking does not fully enforce all database constraints yet. For unique email columns, use **Random Unique Email** (API expression: `pg_catalog.concat(anon.dummy_uuidv4(), '@example.com')`).
- **Console vs. API/SQL expiration default**: Console checks 1-day auto-deletion by default; API-created anonymized branches have no default expiration.

---

## Data Anonymization REST API

> Source: [Data anonymization API reference](https://neon.com/docs/workflows/data-anonymization-api) (updated 2026-11-10)

Base URL: `https://console.neon.tech/api/v2` with `Authorization: Bearer $NEON_API_KEY`.

| Method & Path | Purpose & Key Behavior |
| :--- | :--- |
| `POST /projects/{project_id}/branch_anonymized` | Creates an anonymized branch with optional `masking_rules` and `start_anonymization: true`. Response includes `restricted_actions` (`restore`, `delete-rw-endpoint`) and `enabled_libraries: ["anon"]`. |
| `GET /projects/{project_id}/branches/{branch_id}/anonymized_status` | Polls anonymization state: `created`, `initialized`, `initialization_error`, `anonymizing`, `anonymized`, `error` (plus `status_message` and optional `failed_at`). |
| `POST /projects/{project_id}/branches/{branch_id}/anonymize` | Starts or restarts anonymization for branches in `initialized`, `error`, or `anonymized` state. |
| `GET /projects/{project_id}/branches/{branch_id}/masking_rules` | Returns all masking rules on the branch (regardless of whether created via Console, API, or SQL). |
| `PATCH /projects/{project_id}/branches/{branch_id}/masking_rules` | **Atomically replaces all rules** with the provided array (include all existing rules when adding a new one). Call `POST .../anonymize` afterward to apply. |

Each item in `masking_rules` requires `database_name`, `schema_name`, `table_name`, `column_name`, and **exactly one** of:

- `masking_function`: Dynamic Postgres expression combining `anon.*` and/or `pg_catalog.*` functions (e.g., `anon.random_int_between(25,65)` or `pg_catalog.concat(anon.dummy_uuidv4(), '@example.com')`).
- `masking_value`: Static literal value (e.g., `'REDACTED'`, `0`, `NULL`).

```bash
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branch_anonymized" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "masking_rules": [
      {
        "database_name": "neondb",
        "schema_name": "public",
        "table_name": "users",
        "column_name": "email",
        "masking_function": "pg_catalog.concat(anon.dummy_uuidv4(), '\''@example.com'\'')"
      }
    ],
    "start_anonymization": true
  }'
```

---

## Data Anonymization with GitHub Actions

> Source: [Data anonymization with GitHub Actions](https://neon.com/docs/workflows/data-anonymization-github-actions) (updated 2026-11-20)

Use `neondatabase/create-branch-action@v6` with the `masking_rules` JSON array input to provision an anonymized branch in one step on pull requests (requires a Postgres 14–18 project and `NEON_PROJECT_ID` / `NEON_API_KEY` secrets, which the Neon GitHub integration configures automatically).

> **Note:** `masking_rules` creates a **new** anonymized branch and cannot be applied to an existing branch.

```yaml
# .github/workflows/create-anon-branch.yml
on:
  pull_request:
    types: [opened, reopened]

jobs:
  create-anon-branch:
    runs-on: ubuntu-latest
    steps:
      - uses: neondatabase/create-branch-action@v6
        id: create-branch
        with:
          project_id: ${{ secrets.NEON_PROJECT_ID }}
          branch_name: anon-pr-${{ github.event.number }}
          api_key: ${{ secrets.NEON_API_KEY }}
          masking_rules: |
            [
              {
                "database_name": "neondb",
                "schema_name": "public",
                "table_name": "users",
                "column_name": "email",
                "masking_function": "anon.dummy_free_email()"
              }
            ]
```

Pair this with a cleanup workflow on `pull_request` (`types: closed`) using `neondatabase/delete-branch-action@v3` targeting `branch: anon-pr-${{ github.event.number }}`.
