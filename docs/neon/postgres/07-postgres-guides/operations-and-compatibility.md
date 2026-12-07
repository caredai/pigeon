---
title: "Postgres Operations, Compatibility & Performance"
category: "Postgres Guides"
lang: en
canonical: "./operations-and-compatibility.md"
fetched_at: "2026-12-06"
sources:
  - title: "Postgres guides"
    url: "https://neon.com/docs/postgresql/introduction"
    last_updated: "2026-09-16"
  - title: "Version support"
    url: "https://neon.com/docs/postgresql/postgres-version-support"
    last_updated: "2026-11-20"
  - title: "Upgrade"
    url: "https://neon.com/docs/postgresql/postgres-upgrade"
    last_updated: "2026-11-20"
  - title: "Compatibility"
    url: "https://neon.com/docs/reference/compatibility"
    last_updated: "2026-11-18"
  - title: "Postgres RLS"
    url: "https://neon.com/docs/guides/row-level-security"
    last_updated: "2026-11-09"
  - title: "Simplify RLS with Drizzle"
    url: "https://neon.com/docs/guides/rls-drizzle"
    last_updated: "2026-11-10"
  - title: "Run RLS queries with Drizzle ORM"
    url: "https://neon.com/docs/guides/rls-query-execution"
    last_updated: "2026-11-13"
  - title: "Indexes"
    url: "https://neon.com/docs/postgresql/index-types"
    last_updated: "2026-07-31"
  - title: "Optimize queries"
    url: "https://neon.com/docs/postgresql/query-performance"
    last_updated: "2026-09-16"
  - title: "Query reference"
    url: "https://neon.com/docs/postgresql/query-reference"
    last_updated: "2026-07-22"
---

# Postgres Operations, Compatibility & Performance

> Languages: **English** | [简体中文](./operations-and-compatibility.zh-CN.md)

**Neon is Postgres.** Because Neon runs standard PostgreSQL on a serverless, storage-decoupled architecture, almost all official PostgreSQL syntax, indexing, and optimization practices apply directly—alongside a specific set of managed-service behaviors around versioning, upgrades, roles, parameters, and local storage.

> Source: [Postgres guides](https://neon.com/docs/postgresql/introduction) (updated 2026-09-16)

---

## 1. PostgreSQL Version Support & Lifecycle

> Source: [Version support](https://neon.com/docs/postgresql/postgres-version-support) (updated 2026-11-20)

### Official PostgreSQL Versioning Policy

- **Major versions** (first segment, e.g., `18` in `18.7`): Released roughly once per year and supported for **5 years** from initial release before reaching end-of-life (EOL).
- **Minor releases** (second segment, e.g., `7` in `18.7`): Contain only bug fixes and security patches (no new features), issued at least once every three months simultaneously across all supported major versions, plus unscheduled releases for critical CVEs.

### Supported Versions on Neon

Neon aligns with the official 5-year PostgreSQL support window and currently supports **Postgres 14, 15, 16, 17, 18, and 19**.

- **Default for new projects**: **Postgres 18** (Postgres 19 can be selected explicitly at project creation).
- **Current minor versions on Neon (as of November 2026)**: `19.0`, `18.7`, `17.12`, `16.16`, `15.20`, and `14.25`.

**Postgres 19 current limitations on Neon:**
- Does **not** yet support the **Data API**, **Realtime**, or **data anonymization**.
- Some extensions are not yet available on Postgres 19 (including `anon`). Check the supported extensions table before creating a Postgres 19 project.
- Advice stashes created with `pg_stash_advice` are not yet persisted across compute restarts on Postgres 19.

### Checking Your Postgres Version

```sql
SELECT version();
```

You can also view the major version in the Neon Console (**Overview → Postgres** panel) or via the Neon CLI:

```bash
neon projects get <project_id> --output json  # inspect pg_version
```

### Minor Release Upgrades

- **Automatic on restart**: When Neon makes a new minor release available (announced in the Neon Changelog), each compute picks it up automatically the **next time it restarts** (e.g., waking after scale-to-zero suspension or a manual restart).
- **Always-active computes**: If scale-to-zero is disabled or the compute never idles out, trigger a manual compute restart to apply the latest minor release.
- **Strict latest-only policy**: Neon only supports the latest minor release for each major version. **Skipping minor releases** and **downgrading** to an older minor release are **not supported**.
- **Manual post-upgrade actions**: Rare security fixes that require application-level decisions are communicated directly by Neon.

#### Recent Minor & Major Rollouts on Neon

| Postgres release date | Versions | First available on Neon | Time to availability |
| --- | --- | --- | --- |
| 2026-11-19 | 19.0 | 2026-11-19 | Same day |
| 2026-11-12 | 18.7, 17.12, 16.16, 15.20, 14.25 | 2026-11-12 | Under 30 minutes |
| 2026-08-13 | 18.6, 17.11, 16.15, 15.19, 14.24 | 2026-08-18 | 5 days |
| 2026-05-14 | 18.4, 17.10, 16.14, 15.18, 14.23 | 2026-05-19 | 5 days |
| 2026-02-12 | 18.2, 17.8, 16.12, 15.16, 14.21 | 2026-02-13 | 1 day |
| 2025-11-13 | 18.1, 17.7, 16.11, 15.15, 14.20 | 2025-12-03 | 20 days |

---

## 2. Major Version Upgrades

> Source: [Upgrade](https://neon.com/docs/postgresql/postgres-upgrade) (updated 2026-11-20)

Each Neon project is locked to the major Postgres version chosen at creation. **Neon does not perform in-place major version upgrades and does not support `pg_upgrade`.** Upgrading requires creating a new Neon project on the target major version and migrating your data.

### Pre-Upgrade Checklist

1. Review the official PostgreSQL release notes for the target version—and **every intermediate version you skip**—for breaking changes.
2. Verify that all installed extensions are supported on the target version:
   ```sql
   SELECT extname, extversion FROM pg_extension;
   ```

### Upgrade Workflow

1. **Create the target project** in the same region as your current project:
   ```bash
   neon projects create --name my-app-pg19 --pg-version 19 --region-id aws-us-east-2
   ```
   Re-apply project settings as needed: **Compute size**, **Autoscaling**, **Scale to Zero**, **Protected branches**, and **IP Allow**. (If using the Import Data Assistant, you can create the target project inside the assistant—be sure to change the default version from your source version to the newer target version.)

2. **Migrate data** using the strategy that fits your database size and downtime budget:

   | Method | Best for | Downtime | Key caveats |
   | --- | --- | --- | --- |
   | **Import Data Assistant** | Databases under 10 GB | Some (during import) | Needs only the source connection string; supports cross-major-version import. |
   | **`pg_dump` and `pg_restore`** | Databases of any size | Some (between dump & restore) | Must use an **unpooled (direct)** connection string and binaries from the **newer** Postgres version (older `pg_restore` refuses to restore into a newer server). |
   | **Piping `pg_dump` to `pg_restore`** | Small databases | Some (during copy) | Faster, but fragile on long migrations—avoid for large databases. |
   | **Logical replication** | Active databases with strict uptime needs | Near zero | Recommended for live production workloads that cannot afford dump/restore downtime. |

3. **Cut over applications** after verifying the migrated database:
   ```bash
   neon connection-string --project-id <new_project_id>          # direct
   neon connection-string --project-id <new_project_id> --pooled # pooled
   ```

---

## 3. Neon vs. Vanilla PostgreSQL Compatibility

> Source: [Compatibility](https://neon.com/docs/reference/compatibility) (updated 2026-11-18)

### Roles & Permissions (`neon_superuser`)

- **No OS or `superuser` access**: You cannot access the host OS or connect as the PostgreSQL `superuser`.
- **`neon_superuser` role**: Roles created via the Neon Console, API, or `neon roles create` (unless `--access read_only` or `--access read_write` is passed)—including the default project role—are granted membership in `neon_superuser`.
- **SQL-created roles**: Roles created via `CREATE ROLE` in `psql` or the Neon SQL Editor are standard unprivileged Postgres roles (not members of `neon_superuser`) and must be explicitly granted privileges.
- **Extensions**: Roles can only install extensions supported by Neon; extensions requiring host filesystem access, true superuser privileges, or behavior incompatible with Autoscaling/Scale to Zero cannot be installed.

### Instance-Level Postgres Parameters

Instance-level parameters are **not** user-configurable in Neon (with one exception: `log_min_duration_statement` can be set per compute via the Neon API). **Scale plan** users may contact Neon Support to request specific instance-level overrides where platform constraints permit.

#### Explicitly Configured Neon Defaults

| Parameter | Default Value | Notes |
| --- | --- | --- |
| `client_connection_check_interval` | `60000` | ms |
| `dynamic_shared_memory_type` | `mmap` | |
| `effective_io_concurrency` | `20` | |
| `effective_cache_size` | *Compute-dependent* | Set from compute cache size of `max_compute_size` |
| `fsync` | `off` | Durability is handled by Neon's decoupled storage engine |
| `hot_standby` | `off` | |
| `idle_in_transaction_session_timeout` | `300000` | 5 minutes (ms) |
| `listen_addresses` | `'*'` | |
| `log_connections` / `log_disconnections` | `on` | |
| `log_min_error_statement` | `panic` | |
| `log_temp_files` | `1048576` | |
| `maintenance_work_mem` | `65536` (min) | Scales with `min_compute_size` RAM (see below) |
| `max_connections` | `112` (base) | Scales with compute size (see below) |
| `max_parallel_workers` | `8` | |
| `max_replication_flush_lag` | `10240` | |
| `max_replication_slots` | `10` | |
| `max_replication_write_lag` | `500` | |
| `max_wal_senders` | `10` | |
| `max_wal_size` | `1024` | |
| `max_worker_processes` | `13` (base) | Scales with `max_compute_size` (see below) |
| `password_encryption` | `scram-sha-256` | |
| `restart_after_crash` | `off` | |
| `shared_buffers` | `128MB` (min) | Scales with compute size; 75% RAM on fixed ≥18 CU (see below) |
| `superuser_reserved_connections` | `7` | |
| `synchronous_standby_names` | `'walproposer'` | Neon Safekeepers WAL durability |
| `wal_level` | `replica` | Automatically switched to `logical` when logical replication is enabled |
| `wal_log_hints` | `off` | |
| `wal_sender_timeout` | `10000` | |

#### Compute-Size-Dependent Parameter Formulas

Let `min_compute_size` and `max_compute_size` be measured in **Compute Units (CU)** (1 CU = 4 GB RAM):

1. **`max_connections`** (direct connections, clamped between 100 and 4,000):
   ```go
   compute_size = min(max_compute_size, 8 * min_compute_size)
   max_connections = max(100, min(4000, floor(compute_size * 450.61)))
   ```
   - Fixed `4 CU` → `1,802` connections; Autoscale `0.25–2 CU` → `901`; Autoscale `0.25–4 CU` → `901` (capped by `8 × 0.25 = 2`); Autoscale `2–8 CU` → `3,604`.
   - For most applications, use **connection pooling** (`-pooler` hostname), which supports up to **10,000 concurrent connections** regardless of compute size.

2. **`maintenance_work_mem`** (based on `min_compute_size` RAM):
   ```go
   maintenance_work_mem = max(min_compute_size_RAM_bytes * 1024 / 63_963_136, 65_536)
   ```
   - Examples: `0.25–0.5 CU` (1–2 GB RAM) → `64 MB`; `1 CU` (4 GB) → `67 MB`; `4 CU` (16 GB) → `268 MB`; `8 CU` (32 GB) → `537 MB`; `16 CU` (64 GB) → `1,074 MB`; `32 CU` (128 GB) → `2,146 MB`; `56 CU` (224 GB) → `3,754 MB`.
   - Can be overridden per session (e.g., `SET maintenance_work_mem = '10 GB';`), but **do not exceed 60% of available compute RAM**.

3. **`max_worker_processes`**:
   ```go
   max_worker_processes = 13 + 2 * floor(max_compute_size)
   ```
   - Example: `max_compute_size = 4 CU` → `21`.

4. **`shared_buffers`**:
   ```go
   backends = 1 + max_connections + max_worker_processes
   shared_buffers_mb = max(128, (1023 + backends * 256) / 1024)
   ```
   - **Large fixed-size computes (≥18 CU)**: `shared_buffers` is instead set to **75% of compute RAM** (backed by huge pages) and the secondary local file cache is disabled.

5. **`effective_cache_size`**: Automatically set from the compute cache size of your `max_compute_size`.

#### Session, Database & Role Parameters (`user` context)

Any parameter with `context = 'user'` in `pg_settings` can be configured by users:

```sql
-- Discover user-configurable parameters
SELECT name FROM pg_settings WHERE context = 'user';

-- Apply at session, database, or role scope
SET maintenance_work_mem = '1 GB';
ALTER DATABASE neondb SET maintenance_work_mem = '1 GB';
ALTER USER neondb_owner SET maintenance_work_mem = '1 GB';
```

### Storage, Runtime & Feature Differences

| Feature / Area | Behavior & Limitations in Neon |
| --- | --- |
| **Tablespaces** | **Unsupported.** `CREATE TABLESPACE` returns an error (no direct host filesystem access). Remove tablespace clauses when migrating to Neon. |
| **Unlogged tables** | Stored on **compute local disk** and **lost on compute restart or scale-to-zero** (unlike vanilla Postgres, which only truncates them after a crash). Bounded by local disk space: `max(20 GiB, 15 GiB × max_compute_size)`. |
| **Temporary tables** | Session- or transaction-scoped; stored on compute local disk and subject to the same local disk cap (`max(20 GiB, 15 GiB × max_compute_size)`). |
| **Session context** | When a compute suspends due to inactivity, all session-scoped state is discarded: session `SET` parameters, temporary tables, prepared statements, advisory locks, `LISTEN`/`NOTIFY` listeners, and in-memory stats. Disable **Scale to Zero** on paid plans to keep computes running 24/7 (Free plan always suspends after 5 minutes of inactivity). |
| **Cumulative statistics** | Postgres cumulative statistics (`pg_stat_*`) are **not persisted** across compute suspend/restart. |
| **Postgres logs** | Accessible via **Datadog** or **OpenTelemetry** log forwarding on the **Scale plan**; other plans can request specific logs via Neon Support. |
| **Encoding & collations** | **UTF8** encoding; default collation `C.UTF-8`. Standard `libc` locales are limited, so Neon provides the full set of predefined **`icu` locales** (`SELECT * FROM pg_collation;` or `\dOS+`). Encoding and collation cannot be changed after database creation. |
| **`track_commit_timestamp`** | **Unsupported** due to platform constraints. |

#### Creating an ICU-Collated Database or Column

```sql
CREATE DATABASE my_arabic_db
  LOCALE_PROVIDER icu
  icu_locale 'ar-x-icu'
  TEMPLATE template0;

CREATE TABLE my_ru_table (
  id serial PRIMARY KEY,
  russian_text_column text COLLATE "ru-x-icu",
  description text
);
```

---

## 4. Row-Level Security (RLS) & Drizzle ORM Patterns

> Sources: [Postgres RLS](https://neon.com/docs/guides/row-level-security) (updated 2026-11-09), [Simplify RLS with Drizzle](https://neon.com/docs/guides/rls-drizzle) (updated 2026-11-10), [Run RLS queries with Drizzle ORM](https://neon.com/docs/guides/rls-query-execution) (updated 2026-11-13)

### Core RLS with Neon Data API

When exposing Postgres tables through the **Neon Data API**, **enable RLS on every exposed table**—without RLS, any authenticated user can read every row.

- Enabling the Data API on a branch provides the `auth.user_id()` function, which extracts the user ID from the active JWT claims.
- **RLS filters rows, but does not grant table privileges.** You must also `GRANT` table permissions to the `authenticated` (and, if needed, `anonymous`) role.

```sql
CREATE TABLE notes (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  user_id text DEFAULT (auth.user_id()) NOT NULL,
  body text
);

GRANT SELECT, INSERT, UPDATE, DELETE ON notes TO authenticated;

ALTER TABLE notes ENABLE ROW LEVEL SECURITY;

-- Omitting WITH CHECK causes Postgres to apply USING to INSERT/UPDATE as well
CREATE POLICY "users_can_only_access_own_notes" ON notes
  FOR ALL
  TO authenticated
  USING ((SELECT auth.user_id()) = user_id);
```

### Declarative RLS in Drizzle ORM

Drizzle's `drizzle-orm/neon` helpers let you declare RLS policies directly in TypeScript schemas:

- **`crudPolicy({ role, read, modify })`**: Generates per-command (`SELECT`, `INSERT`, `UPDATE`, `DELETE`) policies for a role or role array (`authenticatedRole`, `anonymousRole`, or custom `pgRole`). `read` and `modify` accept `true`, `false`, a SQL expression (e.g., `authUid(table.userId)`), or `null` (skip).
- **`authUid(column)`**: Expands to `(select auth.user_id() = column)`.
- **`pgPolicy(name, { for, to, using, withCheck })`**: Used for fine-grained, command-specific policies where `USING` and `WITH CHECK` differ (e.g., allowing updates only within 24 hours of creation) or for shared-data joins. RLS can also be applied to Postgres views.

#### Common Drizzle RLS Patterns

1. **User-owned data (`crudPolicy`)**:
   ```typescript
   import { sql } from 'drizzle-orm';
   import { crudPolicy, authenticatedRole, authUid } from 'drizzle-orm/neon';
   import { pgTable, bigint, text, boolean } from 'drizzle-orm/pg-core';

   export const todos = pgTable(
     'todos',
     {
       id: bigint('id', { mode: 'number' }).primaryKey(),
       userId: text('user_id').notNull().default(sql`(auth.user_id())`),
       task: text('task').notNull(),
       isComplete: boolean('is_complete').notNull().default(false),
     },
     (table) => [
       crudPolicy({
         role: authenticatedRole,
         read: authUid(table.userId),
         modify: authUid(table.userId),
       }),
     ]
   );
   ```

2. **Role-based access control (`anonymousRole` + `authenticatedRole`)**:
   - Grant `anonymousRole` `read: true, modify: false` for public read access, and `authenticatedRole` `read: true, modify: authUid(table.userId)`.
   - Note: Requests using `anonymous` still require an anonymous JWT—the Data API rejects requests with no JWT.

3. **Time-limited updates (`pgPolicy` with distinct `using` and `withCheck`)**:
   - Use `using: userOwnsTodo` and `withCheck: sql\`(${userOwnsTodo} and ${table.createdAt} > now() - interval '24 hours')\`` on `for: 'update'`.

4. **Relationship / shared-data policies**:
   - Combine `crudPolicy` (owner access via subquery against parent table, e.g., `(select notes.owner_id = auth.user_id() from notes where notes.id = ${table.noteId})`) with an additional `pgPolicy` (`for: 'select'`) checking `notes.shared`.

### Executing RLS Queries Safely at Runtime

| Role / Connection | Attributes | RLS Enforcement | Intended Use |
| --- | --- | --- | --- |
| `neondb_owner` (`DATABASE_URL`) | `BYPASSRLS`, `LOGIN` | **Bypassed** | Migrations, admin scripts, background jobs (must enforce `WHERE` manually if used for user queries). |
| `authenticated` / `anonymous` | `NOLOGIN` | Enforced | **Frontend** queries via the Neon Data API (JWT verified automatically). |
| Custom role, e.g. `authenticated_backend` (`DATABASE_AUTHENTICATED_URL`) | `LOGIN`, **no** `BYPASSRLS` | **Enforced** | **Backend** APIs using `@neondatabase/serverless` + Drizzle. |

#### Setup Checklist for Backend RLS

1. **Create a custom login role** (Drizzle migrations do not manage roles or grants—run via SQL or custom migration):
   ```sql
   CREATE ROLE authenticated_backend WITH LOGIN PASSWORD 'your_secure_password';
   GRANT USAGE ON SCHEMA public TO authenticated_backend;
   ```
2. **Map the role in Drizzle** with `pgRole('authenticated_backend').existing()` and attach `crudPolicy` for both `backendRole` (backend) and `authenticatedRole` (if also using Data API).
3. **Generate and apply migrations over a direct (unpooled) connection string**:
   ```bash
   npx drizzle-kit generate --dialect postgresql --schema ./src/schema.ts --out ./drizzle
   npx drizzle-kit migrate
   ```
   > **Important:** Use `drizzle-kit generate` + `migrate` instead of `drizzle-kit push`. In testing with `drizzle-kit` 0.31.11, `push` created policies without their `USING`/`WITH CHECK` expressions.
4. **Grant table privileges after tables exist**:
   ```sql
   GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE todos TO authenticated_backend;
   GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE todos TO authenticated; -- if using Data API
   ```
5. **Inject verified JWT claims per transaction** using `set_config` (rather than `$withAuth` on `neon-http`) with `@neondatabase/serverless` `Pool` + `jose`:
   ```typescript
   import { createRemoteJWKSet, jwtVerify } from 'jose';
   import { Pool } from '@neondatabase/serverless';
   import { drizzle } from 'drizzle-orm/neon-serverless';
   import { sql } from 'drizzle-orm';

   const pool = new Pool({ connectionString: process.env.DATABASE_AUTHENTICATED_URL! });
   const db = drizzle(pool);
   const JWKS = createRemoteJWKSet(new URL(process.env.JWKS_URL!));

   export const getAuthenticatedDb = async <T>(token: string, cb: (tx: any) => Promise<T>): Promise<T> => {
     const { payload } = await jwtVerify(token, JWKS, {
       issuer: new URL(process.env.JWKS_URL!).origin,
     });
     if (!payload.sub) throw new Error('JWT missing sub claim');

     return db.transaction(async (tx) => {
       await tx.execute(sql`select set_config('request.jwt.claims', ${payload}, true)`);
       return cb(tx);
     });
   };
   ```

---

## 5. Indexing & Query Performance Optimization

> Sources: [Indexes](https://neon.com/docs/postgresql/index-types) (updated 2026-07-31), [Optimize queries](https://neon.com/docs/postgresql/query-performance) (updated 2026-09-16)

### Postgres Index Types

Every index accelerates reads at the cost of extra storage and write amplification. Choose the index type that matches your predicates:

| Index Type | Default? | Best Use Cases | Supported Operations | Trade-offs |
| --- | --- | --- | --- | --- |
| **B-tree** | Yes | General equality, range, sorting, prefix `LIKE 'foo%'` | `=`, `<`, `<=`, `>`, `>=`, `BETWEEN`, `IN`, `ORDER BY` | Planner may prefer Seq Scan on small or low-cardinality tables. |
| **Hash** | No | Exact-match lookups on high-cardinality columns (e.g., email, token) | `=` only | No range queries or sorting. |
| **GiST** | No | Spatial/PostGIS (`ST_DWithin`), geometric data, full-text proximity | Boolean subtree predicates, distance/containment | Slower to build/update than B-tree. |
| **GIN** | No | Arrays (`TEXT[]`), `JSONB`, full-text search (`tsvector`) | `@>` (contains), `&&` (overlap), `@@` (text match) | Higher storage footprint and slower writes/builds. |
| **BRIN** | No | Very large append-only / naturally ordered tables (e.g., time-series `timestamp`) | Range scans (`BETWEEN`) over block summaries | Extremely compact & fast to build, but less precise (may read extra blocks). |

#### Advanced Indexing Patterns

- **Multicolumn**: `CREATE INDEX idx_sensor_ts ON temperature_readings (sensor_id, timestamp);` — accelerates queries on `(sensor_id)` alone or `(sensor_id, timestamp)`, but **not** `(timestamp)` alone.
- **Partial**: `CREATE INDEX idx_high_temp ON temperature_readings (temperature) WHERE temperature > 30;` — smaller index targeting a hot subset.
- **Expression (functional)**: `CREATE INDEX idx_lower_username ON users (LOWER(username));` — avoids per-row computation for case-insensitive lookups.
- **Online creation**: Use `CREATE INDEX CONCURRENTLY ...` to avoid blocking writes on production tables.

### Systematic Query Optimization Workflow

#### 1. Gather Query Statistics (`pg_stat_statements`)

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

-- Top 100 slowest queries by mean execution time
SELECT userid, query, calls, mean_exec_time
FROM pg_stat_statements
ORDER BY mean_exec_time DESC
LIMIT 100;

-- Top 100 most frequent queries
SELECT userid, query, calls, total_exec_time / 1000 AS total_seconds, mean_exec_time AS avg_ms
FROM pg_stat_statements
ORDER BY calls DESC
LIMIT 100;
```

CLI shortcuts: `neon inspect db outliers` and `neon inspect db calls`.

#### 2. Inspect Execution Plans (`EXPLAIN`)

- Run `EXPLAIN (ANALYZE, BUFFERS) SELECT ...;` to see actual runtimes, row counts, and sequential scans vs. index scans.
- Wrap mutating queries (`INSERT`/`UPDATE`/`DELETE`) in `BEGIN; EXPLAIN ANALYZE ...; ROLLBACK;` so data is not modified.
- **Postgres 19 `PLAN_ADVICE`**: `pg_plan_advice` is preloaded on Neon Postgres 19 computes; use `EXPLAIN (PLAN_ADVICE)` or set `pg_plan_advice.advice` without running `LOAD`.
- The **Neon SQL Editor** also provides a built-in visual `EXPLAIN`/`ANALYZE` viewer. Run `ANALYZE` manually if large tables outpace `autovacuum`.

#### 3. Schema & Query Design

- **Find missing/unused indexes**: Compare `seq_scan` vs. `idx_scan` in `pg_stat_user_tables`, or run `neon inspect db unused-indexes` and `neon inspect db seq-scans`.
- **Use compact data types**: Prefer `SMALLINT` over `INTEGER`/`BIGINT` when ranges permit to reduce memory and cache footprint.
- **Prepared statements**: Reuse query plans (`PREPARE ...; EXECUTE ...;`). With Neon's **pooled connections (PgBouncer)**, only **protocol-level** prepared statements are supported.
- **Bound result sets**: Always paginate or apply `LIMIT` on large tables.

#### 4. Neon Resource, Cache & Bloat Tuning

- **Compute cache hit ratio (autoscaling & fixed computes <18 CU)**: Neon caches up to 75% of compute RAM in the Local File Cache (LFC). Monitor it via the `neon` extension (target **≥99%**; below 99% indicates your working set may exceed compute RAM):
  ```sql
  CREATE EXTENSION IF NOT EXISTS neon;
  SELECT * FROM neon_stat_file_cache;
  -- file_cache_hit_ratio = (file_cache_hits / (file_cache_hits + file_cache_misses)) * 100
  ```
  - CLI shortcuts: `neon inspect db lfc-hit-rate` and `neon inspect db working-set`.
  - **Note (≥18 CU fixed computes)**: Data is cached in Postgres `shared_buffers` instead of LFC; check the Console's **Compute cache hit rate** graph or `SHOW shared_buffers` instead of `neon_stat_file_cache`.
  - Cache stats reset whenever a compute restarts or suspends—evaluate only after a representative workload.
- **Connection pooling**: Append `-pooler` to your Neon hostname to route through PgBouncer (up to 10,000 concurrent connections).
- **Table & index bloat**: Caused by MVCC dead tuples when `autovacuum` lags. Estimate bloat with `neon inspect db bloat`. Reclaim reusable space online with `VACUUM table_name;`, or rebuild bloated indexes with `REINDEX TABLE table_name;` (note: `VACUUM FULL` and `REINDEX` acquire heavy locks—schedule during maintenance windows).

---

## 6. Essential SQL & Operational Query Reference

> Source: [Query reference](https://neon.com/docs/postgresql/query-reference) (updated 2026-07-22)

### Core SQL Patterns

- **DDL & DML**: `CREATE TABLE`, `ALTER TABLE ... ADD/RENAME/DROP COLUMN`, `INSERT`, `UPDATE`, `DELETE`, `SELECT ... WHERE ... ORDER BY ... NULLS LAST LIMIT n`.
- **Joins**: `INNER JOIN`, `LEFT/RIGHT/FULL OUTER JOIN`, `CROSS JOIN`, self-joins, and `JOIN ... USING(col)`.
- **Transactions**: `BEGIN; ... SAVEPOINT sp; ... ROLLBACK TO SAVEPOINT sp; ... COMMIT;` (or `ROLLBACK;`).
- **Views & Materialized Views**: Standard `CREATE OR REPLACE VIEW` (virtual) vs. `CREATE MATERIALIZED VIEW` + `REFRESH MATERIALIZED VIEW` (physically cached snapshot).
- **Procedures & Functions**: `CREATE OR REPLACE PROCEDURE ... LANGUAGE plpgsql` (supports `COMMIT`/`ROLLBACK`, invoked with `CALL`) vs. `CREATE OR REPLACE FUNCTION ... RETURNS ...` (invoked with `SELECT`).

### Operational & Diagnostic Queries

```sql
-- 1. Check logical branch data size (excludes Neon instant-restore history)
SELECT pg_size_pretty(sum(pg_database_size(datname))) FROM pg_database;

-- 2. Inspect all active Postgres settings
SHOW ALL;

-- 3. Active queries sorted by duration
SELECT pid, usename, state, now() - query_start AS duration, query
FROM pg_stat_activity
WHERE state <> 'idle'
ORDER BY duration DESC;

-- 4. Connection usage ratio (direct connections vs. max_connections)
SELECT (SELECT SUM(numbackends) FROM pg_stat_database)
     / (SELECT setting::float FROM pg_settings WHERE name = 'max_connections') AS conn_ratio;

-- 5. Cancel a running query vs. terminate a session
SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE datname = 'neondb' AND pid <> pg_backend_pid();
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'neondb' AND pid <> pg_backend_pid() AND state = 'idle';

-- 6. Locks waiting to be granted & deadlock count by database
SELECT l.pid, l.relation::regclass, l.mode, a.query
FROM pg_locks l JOIN pg_stat_activity a ON l.pid = a.pid
WHERE NOT l.granted;

SELECT datname, deadlocks FROM pg_stat_database;

-- 7. Table sequential vs. index scans, VACUUM/ANALYZE timestamps, and dead-row percentage
SELECT relname, seq_scan, idx_scan, last_autovacuum, last_autoanalyze,
       n_dead_tup,
       CASE WHEN (n_live_tup + n_dead_tup) > 0
            THEN ROUND((n_dead_tup::float / (n_live_tup + n_dead_tup))::numeric, 2)
            ELSE 0 END AS dead_rows_ratio
FROM pg_stat_user_tables
ORDER BY seq_scan DESC;
```
