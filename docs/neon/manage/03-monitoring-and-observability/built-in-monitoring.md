---
title: "Built-in Monitoring, Metrics & Logs Reference, and System Operations"
category: "Monitoring & Observability"
lang: en
canonical: "./built-in-monitoring.md"
fetched_at: "2026-12-06"
sources:
  - title: "Monitoring in Neon"
    url: "https://neon.com/docs/introduction/monitoring"
    last_updated: "2026-11-28"
  - title: "Metrics and logs reference"
    url: "https://neon.com/docs/reference/metrics-logs"
    last_updated: "2026-11-29"
  - title: "Monitoring dashboard"
    url: "https://neon.com/docs/introduction/monitoring-page"
    last_updated: "2026-11-28"
  - title: "System operations"
    url: "https://neon.com/docs/manage/operations"
    last_updated: "2026-11-29"
  - title: "Monitor active queries"
    url: "https://neon.com/docs/introduction/monitor-active-queries"
    last_updated: "2026-11-13"
  - title: "Monitor query performance"
    url: "https://neon.com/docs/introduction/monitor-query-performance"
    last_updated: "2026-11-13"
  - title: "Monitor logs"
    url: "https://neon.com/docs/introduction/monitor-logs"
    last_updated: "2026-11-27"
---

# Built-in Monitoring, Metrics & Logs Reference, and System Operations

> Languages: **English** | [简体中文](./built-in-monitoring.zh-CN.md)

---

## 1. Console Monitoring Dashboard & Query Views

> Source: [Monitoring in Neon](https://neon.com/docs/introduction/monitoring) (updated 2026-11-28) · [Monitoring dashboard](https://neon.com/docs/introduction/monitoring-page) (updated 2026-11-28) · [Monitor active queries](https://neon.com/docs/introduction/monitor-active-queries) (updated 2026-11-13) · [Monitor query performance](https://neon.com/docs/introduction/monitor-query-performance) (updated 2026-11-13)

The Console **Monitoring** page is organized into **Postgres**, **Storage**, **Functions**, **Realtime**, and **Auth** tabs. All timestamps are in **UTC**.

- **Historical data retention by plan**: **Free** = `1 day` · **Launch** = `3 days` · **Scale** = `14 days`.
- **Inactive compute behavior**: Computes only report metrics while active; suspended (Scale-to-Zero) periods appear as `0` with diagonal shading.
- **Postgres dashboard graphs**: RAM (allocated vs. used), CPU, Postgres connections count, Pooler client & server connections, Database size, Deadlocks, Rows (inserted/updated/deleted), Replication delay (bytes & seconds), Compute cache hit rate, and Working set size.
- **Active Queries**: Displays up to **100** currently running queries backed by `pg_stat_activity` (completed queries do not persist; empty when scaled to zero).
- **Query Performance**: Displays top normalized historical queries sortable by frequency or average execution time, backed by system-managed `pg_stat_statements` (no manual extension install needed). **Caveat**: History resets whenever the compute suspends or restarts.

---

## 2. Platform Service Logs Viewer & CLI

> Source: [Monitor logs](https://neon.com/docs/introduction/monitor-logs) (updated 2026-11-27)

Service logs for **Functions**, **Storage**, **Realtime** (shown only where enabled), and **Auth** (Managed Better Auth; requires **Enable logs** in branch Better Auth settings if created before log export existed) are displayed in separate per-service tabs (no combined all-services view).

- **Metadata fields**: `timestamp`, `severity`, `entity_type` (`function`, `storage`), `scope_name` (e.g., `neon.auth.sign_in`), `service_name` (`neon-function/<slug>`, `neon-storage/<bucket>`, `neon-auth`).
- **Filtering & limits**: Shared level set (`DEBUG`, `INFO`, `NOTICE`, `WARN`, `ERROR`, `FATAL`), substring/exact (`~`/`=`) service filter, case-insensitive body search, time chips (`5m`–`7d`), max **1,000 lines** per query, **Go live** polls every **5 seconds** (not push-based), and **Download** exports the currently loaded view as `.log`.
- **CLI & Loki HTTP API**:
  ```bash
  neon logs query --since 30m [--source ...] [--service-name ...] [--severity-text ...] [--logql '...']
  neon logs loki ... # Queries the branch's Loki-compatible read API
  ```

---

## 3. Exported Metrics & Postgres Logs Reference

> Source: [Metrics and logs reference](https://neon.com/docs/reference/metrics-logs) (updated 2026-11-29)

Used by Neon's Datadog, Grafana Cloud, and OpenTelemetry integrations. Metrics/logs are **not** sent while a compute is suspended or from ephemeral endpoints (e.g., Time Travel). Log export runs via `rsyslogd` on each compute, counts toward **public network transfer**, and drops buffered lines rather than stalling Postgres if the destination is unreachable.

### Common Metric Labels / Tags

Every exported metric carries: `project_id`, `endpoint_id`, `branch_id`, `compute_binding_id`, `compute_role` (`read_write`/`read_only`), `endpoint_type` (`read_write`/`read_only`), and `job`.

### Exported Metric Groups

| Job | Key Metrics |
| --- | --- |
| `sql-metrics` | `neon_connection_counts` (`state`), `neon_db_total_size`, `neon_lfc_approximate_working_set_size_windows` (`5m`/`15m`/`1h`, 8 KiB pages), `neon_lfc_cache_size_limit`, `neon_lfc_hits`, `neon_lfc_misses`, `neon_lfc_used` (1 MB chunks), `neon_lfc_writes`, `neon_max_cluster_size`, `neon_pg_stats_userdb` (`db_size`, `deadlocks`, `inserted`, `updated`, `deleted`), `neon_replication_delay_bytes`, `neon_replication_delay_seconds` |
| `compute-pgbouncer-metrics` | `neon_pgbouncer_config_max_client_connections`, `neon_pgbouncer_pools_client_{active,waiting,active_cancel,waiting_cancel}_connections`, `neon_pgbouncer_pools_client_maxwait_seconds`, `neon_pgbouncer_pools_server_{active,idle}_connections` |
| `compute-host-metrics` | `host_cpu_seconds_total`, `host_load1`/`5`/`15`, `host_memory_{total,used,active,available,free,buffers,cached,shared}_bytes`, `host_memory_swap_{total,used,free}_bytes`, `host_memory_swapped_{in,out}_bytes_total` |

### Exported Postgres Logs

- **Default logging parameters**: `log_min_messages=warning`, `log_connections=on`, `log_disconnections=on`, `log_checkpoints=on`, `log_autovacuum_min_duration=1000`, `log_temp_files=1048576` (1 GB), `log_error_verbosity=terse`, `log_min_error_statement=panic`, `log_statement=none`, `log_min_duration_statement=-1`, `log_lock_waits=off`.
- **Enabling slow-query logging** (no restart needed; **minimum `500` ms**; logs full SQL text including literals):
  ```bash
  PATCH /api/v2/projects/<project_id>/endpoints/<endpoint_id>
  {"endpoint": {"settings": {"pg_settings": {"log_min_duration_statement": "1000"}}}}
  ```
  Other statement logging parameters (`log_statement`, `log_lock_waits`) cannot be modified.
- **Syslog severity shift**: Postgres `WARNING` exports as `notice`, `ERROR` as `warning`, `FATAL` as `err`, `PANIC` as `crit` — filter on message text (`ERROR:`) or `sqlstate` rather than exported severity.
- **Internal noise filtering**: Neon health checks connect ~1/min (`user=[cloud_admin]`, `connection received: host=127.0.0.1`); `[WP]`/`[NEON_SMGR]` are pre-filtered while `[COMMUNICATOR]` passes through; internal standbys use `compute_binding_id` ending in `-internal` with `compute_role=read_only`.

---

## 4. Control Plane System Operations

> Source: [System operations](https://neon.com/docs/manage/operations) (updated 2026-11-29)

Every user- or system-initiated control plane action (e.g., `Apply config`, `Apply storage config`, `Check availability`, `Create branch`, `Create timeline`, `Delete tenant`, `Start compute`, `Suspend compute`, `Tenant attach/detach/reattach`, `Timeline archive/unarchive`) is tracked as an **Operation**.

- **Inspection**: Console (**Monitoring → System operations**), CLI (`neon operations list --project-id <id>`, `neon operations get <op_id> --project-id <id>`), or API (`GET /projects/{project_id}/operations[/{operation_id}]`).
- **Terminal statuses**:
  - Success: `finished`, `skipped`
  - Failure: `failed`, `error`, `cancelled`
- **API concurrency & `423 Locked`**: Poll operation status until terminal before issuing dependent mutations on the same project/branch, and retry `423 Locked` responses with **exponential backoff**.
