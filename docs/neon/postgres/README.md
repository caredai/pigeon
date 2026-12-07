---
title: "Neon Lakebase Postgres Documentation"
category: "Overview"
lang: en
canonical: "./README.md"
fetched_at: "2026-12-06"
sources:
  - title: "Lakebase Postgres"
    url: "https://neon.com/docs/postgres/overview"
    last_updated: "2026-11-24"
---

# Neon Lakebase Postgres Documentation

> Languages: **English** | [简体中文](./README.zh-CN.md)

> Source: [Lakebase Postgres](https://neon.com/docs/postgres/overview) (updated 2026-11-24)

This directory contains a structured, provenance-tracked engineering summary of the **Neon Lakebase Postgres** product documentation (all **200** unique pages under `Products → Postgres` starting from [`https://neon.com/docs/postgres/overview`](https://neon.com/docs/postgres/overview)).

- **Canonical version**: English (`*.md`)
- **Chinese companion**: Simplified Chinese (`*.zh-CN.md`)
- **Full provenance ledger**: [SOURCES.md](./SOURCES.md) (tracks all 200 official pages, their URLs, upstream `last_updated` dates, and local document mappings)

---

## Product Overview

**Lakebase Postgres** is the serverless PostgreSQL database at the core of the Neon backend platform. By separating storage and compute, it provides standard PostgreSQL compatibility (any Postgres driver, ORM, or framework) alongside cloud-native elasticity and branching workflows.

Key capabilities highlighted in the overview:

| Capability | Summary | Deep-Dive Doc |
| --- | --- | --- |
| **Autoscaling** | Automatically scales compute up and down with workload demand. | [Autoscaling](./02-compute-and-scaling/autoscaling.md) |
| **Scale to zero** | Suspends idle compute automatically so you only pay for active usage. | [Scale to Zero](./02-compute-and-scaling/scale-to-zero.md) |
| **Branching** | Instant, isolated copy-on-write database copies for agents, dev, testing, preview, and CI. | [Branching Concepts & Management](./03-branching/concepts-and-management.md) |
| **Read replicas** | Offload and independently scale read traffic without duplicating storage. | [Read Replicas](./02-compute-and-scaling/read-replicas.md) |
| **Instant restore** | Point-in-time restore (PITR) to any timestamp or LSN within the history window. | [PITR & Time Travel](./04-backup-and-restore/pitr-and-time-travel.md) |
| **Connection pooling** | Handle thousands of concurrent connections via PgBouncer without exhausting Postgres. | [Pooling & Security](./01-connect/pooling-and-security.md) |
| **Serverless driver** | HTTP and WebSocket driver optimized for serverless and edge runtimes. | [Connection Methods](./01-connect/connection-methods.md) |
| **Data API & Realtime** | PostgREST-based HTTP REST API with RLS and Live SQL reactive queries. | [Data API](./05-data-api-and-realtime/data-api.md) · [Realtime](./05-data-api-and-realtime/realtime.md) |
| **Extensions & AI** | Managed Postgres extensions (`pgvector`, `PostGIS`, `pg_cron`, `pg_mooncake`, etc.) and AI search tooling. | [Extensions Catalog](./06-extensions-and-ai/extensions-catalog.md) · [AI & Vector Search](./06-extensions-and-ai/ai-and-vector-search.md) |

---

## Documentation Map

| Section | Document (EN) | Companion (ZH-CN) | Source Pages | Scope |
| --- | --- | --- | ---: | --- |
| **00. Overview** | [README.md](./README.md) | [README.zh-CN.md](./README.zh-CN.md) | 1 | Product overview & navigation map |
| **01. Connect** | [connection-methods.md](./01-connect/connection-methods.md) | [connection-methods.zh-CN.md](./01-connect/connection-methods.zh-CN.md) | 11 | Connection strings, drivers, Serverless Driver, MCP Server, SQL Editor, `psql`/`pgcli`, GUI tools, Looker Studio |
| | [pooling-and-security.md](./01-connect/pooling-and-security.md) | [pooling-and-security.zh-CN.md](./01-connect/pooling-and-security.zh-CN.md) | 5 | Connection pooling, serverless pooling, TLS, passwordless auth, latency benchmarks |
| | [troubleshooting.md](./01-connect/troubleshooting.md) | [troubleshooting.zh-CN.md](./01-connect/troubleshooting.zh-CN.md) | 2 | Connection errors, cold-start latency, and timeouts |
| **02. Compute & Scaling** | [autoscaling.md](./02-compute-and-scaling/autoscaling.md) | [autoscaling.zh-CN.md](./02-compute-and-scaling/autoscaling.zh-CN.md) | 4 | Autoscaling architecture, CU/RAM sizing, algorithm, configuration |
| | [scale-to-zero.md](./02-compute-and-scaling/scale-to-zero.md) | [scale-to-zero.zh-CN.md](./02-compute-and-scaling/scale-to-zero.zh-CN.md) | 2 | Idle suspension behavior, timeout tuning, cold start tradeoffs |
| | [read-replicas.md](./02-compute-and-scaling/read-replicas.md) | [read-replicas.zh-CN.md](./02-compute-and-scaling/read-replicas.zh-CN.md) | 7 | Shared-storage read replicas, management, analytics/app scaling, Prisma |
| | [logical-replication.md](./02-compute-and-scaling/logical-replication.md) | [logical-replication.zh-CN.md](./02-compute-and-scaling/logical-replication.zh-CN.md) | 6 | Publisher/subscriber concepts, Neon setup, management SQL, schema changes, tips |
| **03. Branching** | [concepts-and-management.md](./03-branching/concepts-and-management.md) | [concepts-and-management.zh-CN.md](./03-branching/concepts-and-management.zh-CN.md) | 6 | Copy-on-write branching, workflow primer, archiving, expiration, schema-only, reset from parent |
| | [automation-and-auth.md](./03-branching/automation-and-auth.md) | [automation-and-auth.zh-CN.md](./03-branching/automation-and-auth.zh-CN.md) | 4 | Test workflows, CLI/API automation, Branching Authentication |
| | [twin-and-anonymization.md](./03-branching/twin-and-anonymization.md) | [twin-and-anonymization.zh-CN.md](./03-branching/twin-and-anonymization.zh-CN.md) | 6 | Neon Twin (full & partial), data anonymization API & GitHub Actions |
| **04. Backup & Restore** | [pitr-and-time-travel.md](./04-backup-and-restore/pitr-and-time-travel.md) | [pitr-and-time-travel.zh-CN.md](./04-backup-and-restore/pitr-and-time-travel.zh-CN.md) | 5 | Backup strategies, Instant Restore, Time Travel Assist, History Window |
| | [pg-dump-and-s3.md](./04-backup-and-restore/pg-dump-and-s3.md) | [pg-dump-and-s3.zh-CN.md](./04-backup-and-restore/pg-dump-and-s3.zh-CN.md) | 4 | `pg_dump` backups and automated nightly AWS S3 backup pipelines |
| **05. Data API & Realtime** | [data-api.md](./05-data-api-and-realtime/data-api.md) | [data-api.zh-CN.md](./05-data-api-and-realtime/data-api.zh-CN.md) | 12 | PostgREST Data API, RLS/JWT security, custom auth, Advisors, SDK, SQL-to-REST, TS types, ops |
| | [realtime.md](./05-data-api-and-realtime/realtime.md) | [realtime.zh-CN.md](./05-data-api-and-realtime/realtime.zh-CN.md) | 2 | Live SQL queries and end-to-end type-safe reactivity |
| **06. Extensions & AI** | [extensions-catalog.md](./06-extensions-and-ai/extensions-catalog.md) | [extensions-catalog.zh-CN.md](./06-extensions-and-ai/extensions-catalog.zh-CN.md) | 44 | Extension lifecycle, deep dive on Neon/key extensions, full catalog of all 42 documented extensions |
| | [ai-and-vector-search.md](./06-extensions-and-ai/ai-and-vector-search.md) | [ai-and-vector-search.zh-CN.md](./06-extensions-and-ai/ai-and-vector-search.zh-CN.md) | 9 | AI App Starter Kit, embeddings, `pgvector` optimization, scaling, LangChain/LlamaIndex/Semantic Kernel/Inngest, Colab |
| **07. Postgres Guides** | [operations-and-compatibility.md](./07-postgres-guides/operations-and-compatibility.md) | [operations-and-compatibility.zh-CN.md](./07-postgres-guides/operations-and-compatibility.zh-CN.md) | 10 | PG version support, upgrades, Neon compatibility differences, RLS & Drizzle, indexes, query optimization |
| | [sql-reference.md](./07-postgres-guides/sql-reference.md) | [sql-reference.zh-CN.md](./07-postgres-guides/sql-reference.zh-CN.md) | 60 | Quick-reference index for PostgreSQL Data Types (11 pages) and Functions (49 pages) |
| **Provenance** | [SOURCES.md](./SOURCES.md) | — | 200 / 200 | Complete source inventory and sync tracking ledger |
