---
title: "Logical Replication"
category: "Compute & Scaling"
lang: en
canonical: "./logical-replication.md"
fetched_at: "2026-12-06"
sources:
  - title: "Get started with logical replication"
    url: "https://neon.com/docs/guides/logical-replication-guide"
    last_updated: "2026-11-14"
  - title: "Postgres logical replication concepts"
    url: "https://neon.com/docs/guides/logical-replication-concepts"
    last_updated: "2026-11-10"
  - title: "Logical replication in Neon"
    url: "https://neon.com/docs/guides/logical-replication-neon"
    last_updated: "2026-11-09"
  - title: "Logical replication commands"
    url: "https://neon.com/docs/guides/logical-replication-manage"
    last_updated: "2026-11-29"
  - title: "Managing schema changes in a logical replication setup"
    url: "https://neon.com/docs/guides/logical-replication-schema-changes"
    last_updated: "2026-11-12"
  - title: "Logical replication tips"
    url: "https://neon.com/docs/guides/logical-replication-tips"
    last_updated: "2026-11-29"
---

# Logical Replication

> Languages: **English** | [简体中文](./logical-replication.zh-CN.md)

Neon supports native Postgres logical replication on all plans, allowing Neon to act as either a **publisher** (streaming changes out) or a **subscriber** (ingesting changes in).

## Overview & Architecture

> Source: [Get started with logical replication](https://neon.com/docs/guides/logical-replication-guide) (updated 2026-11-14) · [Postgres logical replication concepts](https://neon.com/docs/guides/logical-replication-concepts) (updated 2026-11-10)

Unlike physical byte-for-byte replication, logical replication captures transactional row-level DML changes (`INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`) from the Write-Ahead Log (WAL), enabling selective table-level replication across different Postgres versions, regions, or heterogeneous data platforms. Replication begins with an initial data snapshot copy from publisher to subscriber, followed by continuous real-time change streaming.

### Core Use Cases

- **Replicate from Neon (CDC & analytics)**: Stream changes to Airbyte, ClickHouse (ClickPipes), Confluent (Kafka), Databricks, Estuary, Fivetran, Materialize, Snowflake (via Airbyte), Inngest, Lakebase Postgres on Databricks, external Postgres, or another Neon project.
- **Replicate to Neon (live migrations)**: Migrate with minimal downtime from AWS RDS PostgreSQL, Google Cloud SQL, AlloyDB, Azure PostgreSQL, Supabase, Lakebase Postgres on Databricks, self-managed Postgres, or another Neon project (for project, account, Postgres version, or cross-region migration).

### Under-the-Hood Components

- **Publications** (publisher): Named sets of tables (can span schemas, e.g., `FOR TABLE users, other.orders`) and operation types (`INSERT`, `UPDATE`, `DELETE`, `TRUNCATE` by default).
- **Subscriptions** (subscriber): Downstream connections to a publisher's publication(s); a subscriber can hold multiple subscriptions, including to the same publisher.
- **WAL & Replication slots**: Slots on the publisher track `flush_lsn` progress so WAL is retained until confirmed by the subscriber.
- **Decoder plugins**: Decode WAL into a logical stream. Neon supports `pgoutput` (Postgres built-in default) and `wal2json` (outputs JSON).
- **WAL senders & receivers**: `walsender` processes on the publisher read and stream WAL; WAL receivers on the subscriber apply changes.

## Enabling Logical Replication

> Source: [Logical replication in Neon](https://neon.com/docs/guides/logical-replication-neon) (updated 2026-11-09) · [Postgres logical replication concepts](https://neon.com/docs/guides/logical-replication-concepts) (updated 2026-11-10)

Enable logical replication on the **publisher**: enable it on your Neon project when replicating *from* Neon, or on the external source database when replicating *to* Neon.

> **Important**: Enabling logical replication in Neon permanently changes `wal_level` from `replica` to `logical` for all databases in the project. **It cannot be reverted**, and it **restarts all computes** (dropping active connections).

```bash
# Neon CLI
neon projects update $PROJECT_ID --enable-logical-replication --yes
```

```bash
# Neon API
curl -X PATCH "https://console.neon.tech/api/v2/projects/$PROJECT_ID" \
  -H 'Accept: application/json' \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{
  "project": {
    "settings": {
      "enable_logical_replication": true
    }
  }
}'
```

Verify in SQL:

```sql
SHOW wal_level; -- returns: logical
```

## Neon-Specific Behavior, Limits & Networking

> Source: [Logical replication in Neon](https://neon.com/docs/guides/logical-replication-neon) (updated 2026-11-09) · [Postgres logical replication concepts](https://neon.com/docs/guides/logical-replication-concepts) (updated 2026-11-10)

### Default Parameters & Limits

| Parameter / Capability | Neon Default / Support | Notes |
| --- | --- | --- |
| `max_wal_senders` | `10` | Contact Neon Support to request a higher value. |
| `max_replication_slots` | `10` | Contact Neon Support to request a higher value. |
| `wal_sender_timeout` | `10s` | Contact Neon Support to increase (e.g., to 5 minutes). |
| `wal_receiver_timeout` | `1m` | Cannot be changed by users; contact Neon Support to adjust. |
| Decoder plugins | `pgoutput`, `wal2json` | Create a dedicated slot for `wal2json` via `pg_create_logical_replication_slot`. |
| Inactive slot retention | ~40 hours | Slots without `flush_lsn` progress for ~40 hours are automatically dropped. |

### Neon as Publisher: Critical Notices

- **Prevents Scale to Zero**: While a subscriber is connected, Neon detects active `walsender` connections via `SELECT * FROM pg_stat_replication WHERE application_name != 'walproposer';`. If count > 0, the compute stays active continuously and does not scale to zero (incurring ongoing compute usage). This does **not** apply when Neon is the subscriber.
- **Automatic removal of inactive slots (~40 hours)**: To prevent storage bloat, Neon drops any slot that fails to acknowledge `flush_lsn` progress for ~40 hours.
  - Keep subscriber sync frequencies **under 40 hours** (e.g., in Fivetran or Airbyte).
  - For **Debezium**, set `lsn.flush.mode=connector` (replaces deprecated `flush.lsn.source=true`) so `flush_lsn` progress is reported.
- **Branch restore**: Restoring a branch deletes all replication slots on that branch and does not automatically recreate them.

### Neon as Subscriber: Critical Notices

- **`DROP DATABASE`**: Neon automatically drops any subscriptions defined in a database before executing `DROP DATABASE`.
- **Branching isolation**: Subscriptions on a parent branch are **never duplicated** on child branches—they are dropped before the child compute starts (applies to branch creation, branch reset, and branch restore).

### Same-Branch (Same-Cluster) Replication

Replicating between two databases on the **same Neon branch** (same Postgres cluster) hangs if `CREATE SUBSCRIPTION` tries to create the slot inline. Create the slot manually on the publisher first, then pass `create_slot = false`:

```sql
-- On publisher database
CREATE PUBLICATION my_publication FOR TABLE table1, table2;
SELECT pg_create_logical_replication_slot('my_replication_slot', 'pgoutput');

-- On subscriber database
CREATE SUBSCRIPTION my_subscription
  CONNECTION '<direct_connection_string>'
  PUBLICATION my_publication
  WITH (create_slot = false, slot_name = 'my_replication_slot');
```

### Roles, Direct Connections & IP Allowlisting

- **Replication role**: Use a dedicated role with the `REPLICATION` privilege. Roles created via Neon Console, CLI, or API inherit `neon_superuser` (which includes `REPLICATION`). Roles created via SQL require `ALTER ROLE <role_name> REPLICATION;`. Verify with:
  ```sql
  SELECT rolname, rolreplication FROM pg_roles WHERE rolname = '<role_name>';
  ```
- **Direct connection required**: Always use a **direct** connection string—never the pooled hostname (`-pooler`). Logical replication requires a persistent session incompatible with PgBouncer pooling.
- **Network access**:
  - *Neon as publisher*: If **IP Allow** is enabled on your Neon project, add the subscriber's IP addresses.
  - *Neon as subscriber*: Allow all **3 to 6 NAT Gateway IP addresses** for your Neon project's region (one per AZ) on the external publisher firewall.

## SQL & CLI Command Reference

> Source: [Logical replication commands](https://neon.com/docs/guides/logical-replication-manage) (updated 2026-11-29)

### Publications

```sql
-- Create publication for specific tables or operations
CREATE PUBLICATION my_publication FOR TABLE users, departments;
CREATE PUBLICATION my_publication FOR TABLE users WITH (publish = 'insert,update');

-- Modify or drop
ALTER PUBLICATION my_publication ADD TABLE sales;
ALTER PUBLICATION my_publication DROP TABLE sales;
DROP PUBLICATION IF EXISTS my_publication;

-- Recreate atomically in one transaction (must re-list tables)
BEGIN;
  DROP PUBLICATION IF EXISTS my_publication;
  CREATE PUBLICATION my_publication FOR TABLE users;
COMMIT;
```

### Subscriptions

```sql
-- Create subscription (single or multiple publications)
CREATE SUBSCRIPTION my_subscription
  CONNECTION 'postgresql://[user]:[password]@[neon_hostname]/[dbname]?sslmode=require&channel_binding=require'
  PUBLICATION my_publication, sales_publication;

-- Create disabled (Note: slot is created immediately; staying disabled ~40h triggers slot removal)
CREATE SUBSCRIPTION my_subscription
  CONNECTION 'postgresql://[user]:[password]@[neon_hostname]/[dbname]?sslmode=require&channel_binding=require'
  PUBLICATION my_publication
  WITH (enabled = false);

-- Manage lifecycle
ALTER SUBSCRIPTION my_subscription ENABLE;
ALTER SUBSCRIPTION my_subscription DISABLE;
ALTER SUBSCRIPTION my_subscription SET PUBLICATION new_publication;
ALTER SUBSCRIPTION my_subscription CONNECTION 'new_connection_string';
DROP SUBSCRIPTION my_subscription;
```

### Replication Slots

```sql
-- Create dedicated slot (pgoutput or wal2json)
SELECT pg_create_logical_replication_slot('my_replication_slot', 'pgoutput');
SELECT pg_create_logical_replication_slot('my_replication_slot', 'wal2json');

-- Drop unused slot (irreversible; fails if in use by an active subscription)
SELECT pg_drop_replication_slot('my_replication_slot');
```

### Monitoring Queries & CLI

```sql
-- Publisher: active replication connections and WAL positions/lag
SELECT * FROM pg_stat_replication;

-- Publisher: slots (note: internal physical slots wal_proposer_slot and wal_retention_slot are managed by Neon)
SELECT * FROM pg_replication_slots;

-- Subscriber: replication progress
SELECT subname, received_lsn, latest_end_lsn, last_msg_receipt_time
FROM pg_catalog.pg_stat_subscription;

-- Subscriber (Postgres 15+): apply and sync error counts
SELECT subname, apply_error_count, sync_error_count
FROM pg_stat_subscription_stats;
```

```bash
# Neon CLI inspection
neon inspect db replication-slots
neon inspect db subscriptions
```

## Managing Schema Changes (DDL)

> Source: [Managing schema changes in a logical replication setup](https://neon.com/docs/guides/logical-replication-schema-changes) (updated 2026-11-12)

Postgres logical replication does **not** replicate DDL (`CREATE TABLE`, `ALTER TABLE`, `DROP TABLE`). Copy the initial schema manually (e.g., `pg_dump --schema-only`) and coordinate ongoing schema changes in strict order:

1. **Additive changes (e.g., `ADD COLUMN`, `CREATE INDEX`) -> Subscriber first, then Publisher**:
   - Applying on the subscriber first ensures incoming WAL records fit the target schema.
   - *Recovery if reversed*: Adding a column on the publisher first causes apply errors that pause replication; adding the column to the subscriber resumes replication and applies held-up changes without recreating the subscription.
2. **Non-additive changes (e.g., `DROP COLUMN`, changing column types) -> Publisher first, then Subscriber**:
   - Test compatibility first, or for complex changes: **pause writes on publisher -> apply DDL on publisher -> apply DDL on subscriber -> resume writes**.
   - *Recovery if reversed*: Dropping a column on the subscriber first halts replication with apply errors; dropping it on the publisher afterward **will not** resume replication—you must re-add the column on the subscriber so held-up changes can apply.
3. **Verify & automate**: Confirm `last_msg_receipt_time` in `pg_stat_subscription`, check `pg_stat_subscription_stats` (PG 15+) for zero errors, and compare row counts. Tools such as **Flyway**, **Liquibase**, or multi-`.env` **Prisma** setups help sequence multi-database migrations.

## Production & Migration Best Practices

> Source: [Logical replication tips](https://neon.com/docs/guides/logical-replication-tips) (updated 2026-11-29)

- **Scale up compute for initial copy**: Initial snapshot copying significantly raises CPU/RAM load (especially on the publisher). Enable **Autoscaling** with a higher max CU during migration.
- **Defer secondary indexes**: Omit non-essential indexes on the subscriber during initial schema setup and create them after the initial data load finishes.
- **Tune replication timeouts**: If timeouts occur during heavy loads, ask Neon Support to raise `wal_sender_timeout` (default `10s`) and `wal_receiver_timeout` (default `1m`)—for example, to 5 minutes.
- **Lower the history window during initial load**: Temporarily reduce Neon's **history window** (e.g., to `1 hour` or `0`) during initial ingestion to minimize storage growth, then restore it afterward.
- **Pre-check Postgres extensions**: Verify that all required extensions and versions are supported on Neon before starting migration.
- **Avoid `FOR ALL TABLES` if table membership may change**: Postgres forbids `ALTER PUBLICATION ... ADD TABLE` and `DROP TABLE` on publications defined with `FOR ALL TABLES`. List tables explicitly (`CREATE PUBLICATION my_pub FOR TABLE t1, t2;`) when you need future flexibility.
