---
title: "内置监控、指标与日志参考及系统操作"
category: "Monitoring & Observability"
lang: zh-CN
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

# 内置监控、指标与日志参考及系统操作

> 语言：[English](./built-in-monitoring.md) | **简体中文**

---

## 1. Console 监控面板与查询分析视图

> 来源：[Monitoring in Neon](https://neon.com/docs/introduction/monitoring)（更新于 2026-11-28） · [Monitoring dashboard](https://neon.com/docs/introduction/monitoring-page)（更新于 2026-11-28） · [Monitor active queries](https://neon.com/docs/introduction/monitor-active-queries)（更新于 2026-11-13） · [Monitor query performance](https://neon.com/docs/introduction/monitor-query-performance)（更新于 2026-11-13）

Console **Monitoring** 页面按 **Postgres**、**Storage**、**Functions**、**Realtime**、**Auth** 分标签组织，所有时间均为 **UTC**。

- **历史指标保留周期（按套餐）**：**Free** = `1 天` · **Launch** = `3 天` · **Scale** = `14 天`。
- **闲置计算节点表现**：计算节点仅在活跃期间上报指标；Scale-to-Zero 挂起期间曲线归零并以斜线阴影标示。
- **Postgres 核心图表**：RAM（已分配 vs 已使用）、CPU、Postgres 连接数、PgBouncer 客户端/服务端连接数、数据库大小、死锁数、行变更（增/改/删）、复制延迟（字节与秒）、计算缓存命中率、Working Set 大小。
- **Active Queries（活跃查询）**：基于 `pg_stat_activity` 展示最多 **100** 条当前执行中的查询（已完成查询不保留，缩容至零时为空）。
- **Query Performance（查询性能）**：基于系统托管的 `pg_stat_statements`（无需手动装扩展）按归一化 SQL 展示高频/慢查询。**注意**：计算节点每次挂起或重启时历史统计都会重置。

---

## 2. 平台服务日志查看器与 CLI

> 来源：[Monitor logs](https://neon.com/docs/introduction/monitor-logs)（更新于 2026-11-27）

**Functions**、**Storage**、**Realtime**（仅已启用分支显示）与 **Auth**（Managed Better Auth；存量分支需在 Better Auth 设置中手动开启 **Enable logs**）各自独立分页查看（无跨服务合并视图）。

- **日志字段**：`timestamp`、`severity`、`entity_type`（`function`、`storage`）、`scope_name`（如 `neon.auth.sign_in`）、`service_name`（`neon-function/<slug>`、`neon-storage/<bucket>`、`neon-auth`）。
- **过滤与限制**：统一日志级别（`DEBUG`、`INFO`、`NOTICE`、`WARN`、`ERROR`、`FATAL`）；支持服务名子串/精确（`~`/`=`）匹配与不区分大小写的正文检索；时间窗口 `5m`–`7d`；单次查询上限 **1,000 行**；**Go live** 每 **5 秒**轮询一次（非推送）；**Download** 直接导出当前界面已加载的 `.log` 快照。
- **CLI 与 Loki 读接口**：
  ```bash
  neon logs query --since 30m [--source ...] [--service-name ...] [--severity-text ...] [--logql '...']
  neon logs loki ... # 调用分支的 Loki 兼容读 API
  ```

---

## 3. 导出指标与 Postgres 日志参考

> 来源：[Metrics and logs reference](https://neon.com/docs/reference/metrics-logs)（更新于 2026-11-29）

适用于 Datadog、Grafana Cloud 与 OpenTelemetry 集成。计算节点挂起期间及临时端点（如 Time Travel）**不上报**指标与日志。日志导出通过节点内 `rsyslogd` 处理，计入**公网出站流量**；若目标端不可达导致缓冲区满，将优先丢弃日志而不阻塞 Postgres。

### 通用指标标签（Labels / Tags）

所有导出指标均携带：`project_id`、`endpoint_id`、`branch_id`、`compute_binding_id`、`compute_role`（`read_write`/`read_only`）、`endpoint_type`（`read_write`/`read_only`）、`job`。

### 导出指标分组

| Job | 核心指标 |
| --- | --- |
| `sql-metrics` | `neon_connection_counts`（`state`）、`neon_db_total_size`、`neon_lfc_approximate_working_set_size_windows`（`5m`/`15m`/`1h`，单位 8 KiB 页）、`neon_lfc_cache_size_limit`、`neon_lfc_hits`、`neon_lfc_misses`、`neon_lfc_used`（1 MB 块）、`neon_lfc_writes`、`neon_max_cluster_size`、`neon_pg_stats_userdb`（`db_size`/`deadlocks`/`inserted`/`updated`/`deleted`）、`neon_replication_delay_bytes`、`neon_replication_delay_seconds` |
| `compute-pgbouncer-metrics` | `neon_pgbouncer_config_max_client_connections`、`neon_pgbouncer_pools_client_{active,waiting,active_cancel,waiting_cancel}_connections`、`neon_pgbouncer_pools_client_maxwait_seconds`、`neon_pgbouncer_pools_server_{active,idle}_connections` |
| `compute-host-metrics` | `host_cpu_seconds_total`、`host_load1`/`5`/`15`、`host_memory_{total,used,active,available,free,buffers,cached,shared}_bytes`、`host_memory_swap_{total,used,free}_bytes`、`host_memory_swapped_{in,out}_bytes_total` |

### 导出的 Postgres 日志

- **默认日志参数**：`log_min_messages=warning`、`log_connections=on`、`log_disconnections=on`、`log_checkpoints=on`、`log_autovacuum_min_duration=1000`、`log_temp_files=1048576`（1 GB）、`log_error_verbosity=terse`、`log_min_error_statement=panic`、`log_statement=none`、`log_min_duration_statement=-1`、`log_lock_waits=off`。
- **开启慢查询日志**（无需重启；**最小值 `500` ms**；会记录含字面量在内的完整 SQL 文本，注意敏感数据风险）：
  ```bash
  PATCH /api/v2/projects/<project_id>/endpoints/<endpoint_id>
  {"endpoint": {"settings": {"pg_settings": {"log_min_duration_statement": "1000"}}}}
  ```
  其余语句级日志参数（`log_statement`、`log_lock_waits`）不可修改。
- **Syslog 级别偏移**：Postgres `WARNING` 导出为 `notice`、`ERROR` 为 `warning`、`FATAL` 为 `err`、`PANIC` 为 `crit`——检索错误时应过滤消息正文（如 `ERROR:`）或 `sqlstate`，而非导出级别字段。
- **内部噪声过滤**：Neon 健康检查约每分钟连接一次（`user=[cloud_admin]`、`connection received: host=127.0.0.1`）；`[WP]`/`[NEON_SMGR]` 已预过滤，保留 `[COMMUNICATOR]`；内部备用实例使用 `-internal` 结尾的 `compute_binding_id` 与 `compute_role=read_only`。

---

## 4. 控制面系统操作（System Operations）

> 来源：[System operations](https://neon.com/docs/manage/operations)（更新于 2026-11-29）

控制面执行的每项用户或系统操作（如 `Apply config`、`Apply storage config`、`Check availability`、`Create branch`、`Create timeline`、`Delete tenant`、`Start compute`、`Suspend compute`、`Tenant attach/detach/reattach`、`Timeline archive/unarchive`）均记录为可追踪的 **Operation**。

- **查看方式**：Console（**Monitoring → System operations**）、CLI（`neon operations list --project-id <id>`、`neon operations get <op_id> --project-id <id>`）、API（`GET /projects/{project_id}/operations[/{operation_id}]`）。
- **终态枚举**：
  - 成功：`finished`、`skipped`
  - 失败：`failed`、`error`、`cancelled`
- **并发控制与 `423 Locked`**：对同一项目/分支发起连续 API 变更前，应轮询前序 Operation 至终态；遇 `423 Locked` 使用**指数退避（exponential backoff）**重试。
