---
title: "Projects, Multitenancy, Branches, Computes, Roles, Databases & Tools"
category: "Projects & Resources"
lang: en
canonical: "./projects-and-resources.md"
fetched_at: "2026-12-06"
sources:
  - title: "Manage projects"
    url: "https://neon.com/docs/manage/projects"
    last_updated: "2026-12-01"
  - title: "Multitenancy with Neon"
    url: "https://neon.com/docs/guides/multitenancy"
    last_updated: "2026-10-09"
  - title: "Manage branches"
    url: "https://neon.com/docs/manage/branches"
    last_updated: "2026-12-01"
  - title: "Manage computes"
    url: "https://neon.com/docs/manage/computes"
    last_updated: "2026-11-21"
  - title: "Manage roles"
    url: "https://neon.com/docs/manage/roles"
    last_updated: "2026-12-01"
  - title: "Manage databases"
    url: "https://neon.com/docs/manage/databases"
    last_updated: "2026-11-29"
  - title: "Managing your data and schemas in the Neon Console"
    url: "https://neon.com/docs/guides/tables"
    last_updated: "2026-12-04"
  - title: "Manage integrations"
    url: "https://neon.com/docs/manage/integrations"
    last_updated: "2026-06-05"
---

# Projects, Multitenancy, Branches, Computes, Roles, Databases & Tools

> Languages: **English** | [简体中文](./projects-and-resources.zh-CN.md)

---

## 1. Projects Lifecycle & 7-Day Deletion Recovery

> Source: [Manage projects](https://neon.com/docs/manage/projects) (updated 2026-12-01)

A **Neon project** is the top-level workspace grouping branches, computes, databases, roles, snapshots, and platform services. Paid plans have **no hard per-branch storage limit** — storage scales automatically with usage.

- **Default resources**: A new project includes a default root branch (`production` in Console; `main` via CLI/API), a default primary read-write compute, a default database (`neondb`), and a default `neon_superuser` role (`neondb_owner`).
- **Project-level settings**: Default compute autoscaling/scale-to-zero, history window for instant restore & Time Travel, scheduled maintenance updates, per-project permissions, IP Allow rules, Data API, and logical replication.
- **7-Day Deletion Recovery** (distinct from branch PITR history window):
  - Accidentally deleted projects can be recovered within **7 days** at **no storage or recovery cost** (requires org Admin or project Admin).
  - **Restored**: All branches, endpoints, snapshots, compute configs, project settings (IP Allow, logical replication, protected branches, scheduled updates), collaborators, connection strings, and Vercel-managed re-import. *(Branches whose expiration timestamp passed while deleted are permanently gone.)*
  - **Requires manual reconfiguration**: Data API (incl. `authenticated`/`anonymous` roles), GitHub integration, Neon-Managed & Vercel-Managed integrations, monitoring integrations (Datadog, OTel), and revoked scoped credentials for Object Storage / AI Gateway *(Neon Functions automatically receive a new credential)*.
  - **Exception**: **HIPAA-enabled projects cannot be recovered** — deletion is immediate and permanent.
  - **CLI / API**: `neon projects list --recoverable-only`, `neon projects recover <project_id>`, `GET /projects?recoverable=true`.

---

## 2. Multitenancy Architecture (`Project-per-User`)

> Source: [Multitenancy with Neon](https://neon.com/docs/guides/multitenancy) (updated 2026-10-09)

Neon recommends a **project-per-tenant** model (Neon's equivalent of database-per-user) when tenants require strict isolation, independent PITR, regional data residency, or per-customer scaling/billing:

| Pattern | Isolation | PITR & Scaling | Operational Tradeoff |
| --- | --- | --- | --- |
| **Shared schema** | Lowest (row-level / `tenant_id`) | Shared across all tenants | Simplest schema migrations; noisy-neighbor & blast-radius risk |
| **Schema-per-user** | Schema-level | Shared compute & PITR | Moderate isolation; catalog/connection bloat at high tenant counts |
| **Project-per-user (Neon)** | Instance-level (dedicated project, compute, storage, region) | Independent compute, PITR, scale-to-zero, and per-project limits (incl. active compute limits) | Requires a **control plane** (catalog DB mapping tenant → `project_id`/connection string) and automated fleet migrations (e.g., Drizzle ORM + GitHub Actions) & scheduled S3 `pg_dump` |

---

## 3. Branches

> Source: [Manage branches](https://neon.com/docs/manage/branches) (updated 2026-12-01)

Branches are copy-on-write clones of a parent branch (inheriting roles and passwords unless branch protection generates new passwords). Unused branches accumulate storage costs once they age past the history window.

- **Naming rules**: Optional (defaults to `br-...` ID); max **256 chars** via API (**128 chars** in Console); unique per project; non-empty; no special character restrictions.
- **Creation data modes**: Current data, Past data (within history window), Schema-only, or Anonymized data.
- **Auto-expiration default**: Console defaults to **1-day expiration** (options: 1h, 1d, 7d, or none); CLI/API branches have **no expiration** by default.
- **Branch types**: Root branch, Default branch, Non-default branch, Protected branch, Schema-only branch, Backup branch (created during restore), and Expiring branch.

---

## 4. Computes & Sizing

> Source: [Manage computes](https://neon.com/docs/manage/computes) (updated 2026-11-21)

Computes are virtualized Postgres instances attached to branches as **primary (read-write)** or **read-replica** endpoints.

- **Caching & sizing**:
  - Up to **75% of compute RAM** is used for data caching (via Local File Cache on ≤16 CU; on **≥18 CU fixed-size computes**, Neon sets Postgres `shared_buffers` directly to 75% of RAM backed by huge pages and disables LFC).
  - **Autoscaling** is supported up to **16 CU**; sizes above 16 CU are **fixed-size** (beta).
  - `max_connections` scales with compute size.
- **Operational issues & limits**:
  - **Concurrently active compute limit**: Counts active/starting computes (including read replicas) across all **non-default branches** (default-branch computes and suspended computes do **not** count and are never blocked). Exceeding it leaves new computes suspended and returns `You have exceeded the limit of concurrently active endpoints` (`active endpoints limit exceeded` in API). Mitigate via scale-to-zero, deleting unused branches, project-per-tenant isolation, or requesting a Scale-plan limit increase.
  - **`No space left on device` (`SQLSTATE 53100`)**: Local disk for Postgres temp files (`pgsql_tmp`) is `max(20 GiB, 15 GiB × max_CU)`. Mitigate by terminating/optimizing temp-heavy queries or tuning external sync/replication pipelines.

---

## 5. Postgres Roles

> Source: [Manage roles](https://neon.com/docs/manage/roles) (updated 2026-12-01)

- **Scope & limit**: Branch-scoped, maximum **500 roles per branch**.
- **`neon_superuser`**: Automatically assigned to roles created via Console, API, or CLI (without `--access`). Grants `CREATEDB`, `CREATEROLE`, `BYPASSRLS`, `REPLICATION`, and event trigger creation/drop (cannot change an event trigger's function, cannot alter `neon_superuser` itself or assign it as DB owner, and cannot `GRANT`/`REVOKE EXECUTE` on `pg_catalog` functions). Internal Neon roles (e.g., `neon_service`) may appear with `neon_superuser` and must not be modified.
- **SQL-created roles**: Do **not** get `neon_superuser`; receive only standard `public` schema privileges. Supports `NOLOGIN` group roles.
- **Reserved role names** (disallowed): `pg_*`, `neon_superuser`, `cloud_admin`, `zenith_admin`, `public`, `none`, `web_access`, `token_roles`.

---

## 6. Databases & Ownership Transfers

> Source: [Manage databases](https://neon.com/docs/manage/databases) (updated 2026-11-29)

- **Constraints**: Branch-scoped; `TABLESPACE` is **not supported**.
- **Reserved database names**: `postgres`, `template0`, `template1`.
- **Ownership transfer workaround**: Because `neon_superuser` is not a full Postgres superuser, direct `ALTER TABLE ... OWNER TO` between two roles fails. Use a shared `NOLOGIN` group role:
  ```sql
  -- As DB owner
  CREATE ROLE table_owners NOLOGIN;
  GRANT USAGE, CREATE ON SCHEMA public TO table_owners;
  GRANT table_owners TO current_owner, new_owner;

  -- As current_owner (single table or all objects via REASSIGN OWNED)
  ALTER TABLE your_table OWNER TO table_owners;
  -- or: REASSIGN OWNED BY current_owner TO table_owners;

  -- As new_owner
  ALTER TABLE your_table OWNER TO new_owner;
  -- or: REASSIGN OWNED BY table_owners TO new_owner;
  ```
  *(Note: `REASSIGN OWNED` affects all object types in the current database plus any databases owned by that role, and preserves existing `GRANT`s.)*

---

## 7. Console Tables UI & Integrations Hub

> Source: [Managing your data and schemas in the Neon Console](https://neon.com/docs/guides/tables) (updated 2026-12-04) · [Manage integrations](https://neon.com/docs/manage/integrations) (updated 2026-06-05)

- **Tables UI**: Point-and-click data & schema browser in Neon Console — browse databases/schemas/tables/views/enums; filter, sort, edit, insert, duplicate, delete rows; export loaded rows as **JSON, CSV, or SQL**; create/alter tables, columns, constraints, indexes, views, enums, and **RLS policies**; compare schemas against the parent branch.
- **Integrations Hub**: Central project page for adding, updating, and removing automated and manual third-party integrations (GitHub, Vercel, Datadog, Grafana Cloud, etc.), plus a **Request** workflow for upcoming integrations.
