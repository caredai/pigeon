---
title: "逻辑复制 (Logical Replication)"
category: "Compute & Scaling"
lang: zh-CN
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

# 逻辑复制 (Logical Replication)

> 语言：[English](./logical-replication.md) | **简体中文**

Neon 在所有套餐上均支持原生 Postgres 逻辑复制，既可作为**发布端（publisher）**向外流式输出数据变更，也可作为**订阅端（subscriber）**接收外部数据写入。

## 概述与架构

> 来源：[Get started with logical replication](https://neon.com/docs/guides/logical-replication-guide)（更新于 2026-11-14） · [Postgres logical replication concepts](https://neon.com/docs/guides/logical-replication-concepts)（更新于 2026-11-10）

与按字节复制整个库的物理复制不同，逻辑复制从预写日志（WAL）中解析事务级行变更 DML（`INSERT`、`UPDATE`、`DELETE`、`TRUNCATE`），支持按表选择性复制，并可跨 Postgres 版本、跨地域或向异构数据平台同步。复制建立时先执行一次全量快照拷贝，随后实时流式传输增量变更。

### 核心应用场景

- **从 Neon 向外复制（CDC 与实时分析）**：同步至 Airbyte、ClickHouse（ClickPipes）、Confluent（Kafka）、Databricks、Estuary、Fivetran、Materialize、Snowflake（经由 Airbyte）、Inngest、Databricks 上的 Lakebase Postgres、外部 Postgres 或另一个 Neon 项目。
- **向 Neon 复制（在线迁移）**：从 AWS RDS PostgreSQL、Google Cloud SQL、AlloyDB、Azure PostgreSQL、Supabase、Databricks 上的 Lakebase Postgres、自建 Postgres 或另一个 Neon 项目（跨项目、跨账号、跨 Postgres 版本或跨地域迁移）平滑迁移至 Neon。

### 底层核心组件

- **发布（Publication，发布端）**：定义需复制的表集合（可跨 schema，如 `FOR TABLE users, other.orders`）及操作类型（默认包含 `INSERT`、`UPDATE`、`DELETE`、`TRUNCATE`）。
- **订阅（Subscription，订阅端）**：建立到发布端的连接并指定目标发布；单个订阅端可维护多个订阅（包括指向同一发布端的多个订阅）。
- **WAL 与复制槽（Replication Slots）**：发布端上的复制槽跟踪 `flush_lsn` 进度，确保在订阅端确认接收前不会清理对应的 WAL。
- **解码插件（Decoder Plugins）**：将 WAL 解码为逻辑复制流。Neon 支持 `pgoutput`（Postgres 内置默认）和 `wal2json`（输出 JSON 格式）。
- **WAL Sender 与 WAL Receiver**：发布端的 `walsender` 进程读取并发送 WAL，订阅端的 WAL Receiver 接收并应用变更。

## 启用逻辑复制

> 来源：[Logical replication in Neon](https://neon.com/docs/guides/logical-replication-neon)（更新于 2026-11-09） · [Postgres logical replication concepts](https://neon.com/docs/guides/logical-replication-concepts)（更新于 2026-11-10）

逻辑复制需在**发布端（源库）**启用：从 Neon 向外复制时在 Neon 项目启用；向 Neon 复制时在外部源库启用。

> **重要提示**：在 Neon 启用逻辑复制会将项目内所有数据库的 `wal_level` 永久从 `replica` 改为 `logical`。**该操作不可逆**，且会**重启所有计算节点**（导致当前活跃连接断开重连）。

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

通过 SQL 验证是否生效：

```sql
SHOW wal_level; -- 返回: logical
```

## Neon 专属行为、限制与网络配置

> 来源：[Logical replication in Neon](https://neon.com/docs/guides/logical-replication-neon)（更新于 2026-11-09） · [Postgres logical replication concepts](https://neon.com/docs/guides/logical-replication-concepts)（更新于 2026-11-10）

### 默认参数与限额

| 参数 / 能力 | Neon 默认值 / 支持情况 | 说明 |
| --- | --- | --- |
| `max_wal_senders` | `10` | 如需调整请联系 Neon Support。 |
| `max_replication_slots` | `10` | 如需调整请联系 Neon Support。 |
| `wal_sender_timeout` | `10s` | 如需调大（如 5 分钟）请联系 Neon Support。 |
| `wal_receiver_timeout` | `1m` | 用户无法自行修改，需联系 Neon Support 调整。 |
| 解码插件 | `pgoutput`、`wal2json` | 使用 `wal2json` 需通过 `pg_create_logical_replication_slot` 手动创建专用复制槽。 |
| 非活跃复制槽保留时长 | 约 40 小时 | 超过约 40 小时无 `flush_lsn` 推进的复制槽将被自动删除。 |

### Neon 作为发布端的重要说明

- **阻止缩容至零（Scale to Zero）**：只要有订阅端保持连接，Neon 通过 `SELECT * FROM pg_stat_replication WHERE application_name != 'walproposer';` 检测到活跃 `walsender`（数量 > 0），计算节点将持续活跃且不会挂起，从而产生持续的计算用量。该行为**不适用于** Neon 作为订阅端的场景。
- **自动清理非活跃复制槽（约 40 小时）**：为防止存储膨胀，Neon 会自动删除超过约 40 小时未确认 `flush_lsn` 进度的非活跃复制槽。
  - 确保订阅端同步频率**小于 40 小时**（例如在 Fivetran 或 Airbyte 中配置）。
  - 使用 **Debezium** 时，将 `lsn.flush.mode` 设为 `connector`（替代已弃用的 `flush.lsn.source=true`）以确保上报 `flush_lsn` 进度。
- **分支恢复（Branch Restore）**：恢复分支会删除该分支上的所有复制槽，且不会在恢复过程中自动重建。

### Neon 作为订阅端的重要说明

- **`DROP DATABASE`**：执行 `DROP DATABASE` 删除数据库前，Neon 会自动先删除该库中定义的所有逻辑复制订阅。
- **分支隔离**：父分支上的订阅**不会**被复制到子分支——在子分支计算节点启动前会被自动移除（涵盖创建子分支、重置子分支与恢复子分支）。

### 同分支（同集群）数据库间复制

在同一 Neon 分支（同一个 Postgres 实例）的两个数据库之间配置逻辑复制时，若让 `CREATE SUBSCRIPTION` 自动建槽会导致命令挂起。必须先在发布库手动创建复制槽，再在订阅库指定 `create_slot = false`：

```sql
-- 在发布库执行
CREATE PUBLICATION my_publication FOR TABLE table1, table2;
SELECT pg_create_logical_replication_slot('my_replication_slot', 'pgoutput');

-- 在订阅库执行
CREATE SUBSCRIPTION my_subscription
  CONNECTION '<direct_connection_string>'
  PUBLICATION my_publication
  WITH (create_slot = false, slot_name = 'my_replication_slot');
```

### 角色权限、直连要求与 IP 白名单

- **复制角色**：建议创建拥有 `REPLICATION` 权限的专用角色。通过 Neon Console、CLI 或 API 创建的角色默认属于 `neon_superuser`（已含 `REPLICATION` 权限）；通过 SQL 创建的角色需手动授权 `ALTER ROLE <role_name> REPLICATION;`。查询验证：
  ```sql
  SELECT rolname, rolreplication FROM pg_roles WHERE rolname = '<role_name>';
  ```
- **必须使用直连地址**：务必使用**直连（direct）**连接字符串，切勿使用带 `-pooler` 后缀的连接池主机名。逻辑复制依赖持久会话，与 PgBouncer 连接池不兼容。
- **网络放行**：
  - *Neon 作为发布端*：若项目开启了 **IP Allow**，需将订阅端 IP 加入白名单。
  - *Neon 作为订阅端*：需在外部发布端防火墙放行 Neon 项目所在地域的全部 **3 到 6 个 NAT Gateway IP 地址**（对应各可用区）。

## SQL 与 CLI 命令参考

> 来源：[Logical replication commands](https://neon.com/docs/guides/logical-replication-manage)（更新于 2026-11-29）

### 发布管理（Publications）

```sql
-- 创建指定表或指定操作类型的发布
CREATE PUBLICATION my_publication FOR TABLE users, departments;
CREATE PUBLICATION my_publication FOR TABLE users WITH (publish = 'insert,update');

-- 增删表或删除发布
ALTER PUBLICATION my_publication ADD TABLE sales;
ALTER PUBLICATION my_publication DROP TABLE sales;
DROP PUBLICATION IF EXISTS my_publication;

-- 在单个事务中原子重建发布（必须重新列出表名）
BEGIN;
  DROP PUBLICATION IF EXISTS my_publication;
  CREATE PUBLICATION my_publication FOR TABLE users;
COMMIT;
```

### 订阅管理（Subscriptions）

```sql
-- 创建订阅（支持单个或多个发布）
CREATE SUBSCRIPTION my_subscription
  CONNECTION 'postgresql://[user]:[password]@[neon_hostname]/[dbname]?sslmode=require&channel_binding=require'
  PUBLICATION my_publication, sales_publication;

-- 创建暂不启用的订阅（注意：发布端复制槽会立即创建，若禁用约 40 小时会被自动清理）
CREATE SUBSCRIPTION my_subscription
  CONNECTION 'postgresql://[user]:[password]@[neon_hostname]/[dbname]?sslmode=require&channel_binding=require'
  PUBLICATION my_publication
  WITH (enabled = false);

-- 生命周期管理
ALTER SUBSCRIPTION my_subscription ENABLE;
ALTER SUBSCRIPTION my_subscription DISABLE;
ALTER SUBSCRIPTION my_subscription SET PUBLICATION new_publication;
ALTER SUBSCRIPTION my_subscription CONNECTION 'new_connection_string';
DROP SUBSCRIPTION my_subscription;
```

### 复制槽管理（Replication Slots）

```sql
-- 创建专用复制槽（pgoutput 或 wal2json）
SELECT pg_create_logical_replication_slot('my_replication_slot', 'pgoutput');
SELECT pg_create_logical_replication_slot('my_replication_slot', 'wal2json');

-- 删除未使用的复制槽（不可逆；若仍有活跃订阅占用会报错）
SELECT pg_drop_replication_slot('my_replication_slot');
```

### 监控查询与 CLI

```sql
-- 发布端：查看活跃复制连接与 WAL 位置/延迟
SELECT * FROM pg_stat_replication;

-- 发布端：查看复制槽（注意：wal_proposer_slot 与 wal_retention_slot 为 Neon 内部物理槽，非逻辑复制槽）
SELECT * FROM pg_replication_slots;

-- 订阅端：查看接收进度
SELECT subname, received_lsn, latest_end_lsn, last_msg_receipt_time
FROM pg_catalog.pg_stat_subscription;

-- 订阅端（Postgres 15+）：查看应用与同步错误计数
SELECT subname, apply_error_count, sync_error_count
FROM pg_stat_subscription_stats;
```

```bash
# Neon CLI 检查命令
neon inspect db replication-slots
neon inspect db subscriptions
```

## Schema 变更（DDL）管理

> 来源：[Managing schema changes in a logical replication setup](https://neon.com/docs/guides/logical-replication-schema-changes)（更新于 2026-11-12）

Postgres 逻辑复制**不会**自动复制 DDL（`CREATE TABLE`、`ALTER TABLE`、`DROP TABLE`）。初始表结构需手动导出导入（如 `pg_dump --schema-only`），后续变更须严格按顺序执行：

1. **增量变更（如 `ADD COLUMN`、`CREATE INDEX`）-> 先订阅端，后发布端**：
   - 先更新订阅端可确保发布端的新数据到来时表结构已就绪。
   - *误操作恢复*：若先在发布端加列，复制会因 apply 错误暂停；随后在订阅端补加该列即可自动恢复并应用积压变更，无需重建订阅。
2. **非增量变更（如 `DROP COLUMN`、修改列类型）-> 先发布端，后订阅端**：
   - 务必先测试兼容性；对于高风险或复杂变更，建议按以下流程：**暂停发布端写入 -> 发布端执行 DDL -> 订阅端执行 DDL -> 恢复写入**。
   - *误操作恢复*：若先在订阅端删列，发布端仍会发送该列数据导致复制报错中止，且之后再在发布端删列**无法**恢复复制——必须先在订阅端把该列加回以消费积压变更。
3. **验证与工具协作**：变更后通过 `pg_stat_subscription` 检查 `last_msg_receipt_time`、通过 `pg_stat_subscription_stats`（PG 15+）确认零错误，并抽查两端行数。可使用 **Flyway**、**Liquibase** 或多 `.env` 配置的 **Prisma** 统一编排多库迁移。

## 生产与迁移最佳实践

> 来源：[Logical replication tips](https://neon.com/docs/guides/logical-replication-tips)（更新于 2026-11-29）

- **初始拷贝阶段调高计算规格**：全量快照拷贝会显著推高 CPU/RAM 负载（尤其是发布端）。建议在迁移期间开启 **Autoscaling** 并调高最大 CU 上限。
- **延后创建二级索引**：向订阅端导入初始表结构时暂不创建非必要索引，待全量数据加载完成后再统一重建索引，以大幅缩短初始加载耗时。
- **调大复制超时参数**：若高负载下出现复制超时，可联系 Neon Support 将 `wal_sender_timeout`（默认 `10s`）与 `wal_receiver_timeout`（默认 `1m`）调高（例如 5 分钟）。
- **初始导入期间缩短历史窗口（History Window）**：向 Neon 复制大量初始数据时，可临时将 **history window** 调低（如 `1 hour` 或 `0`）以控制存储膨胀，迁移完成后再恢复原值。
- **提前核对 Postgres 扩展兼容性**：迁移前确认依赖的扩展及版本均在 Neon 支持列表中。
- **慎用 `FOR ALL TABLES`**：Postgres 不允许对 `FOR ALL TABLES` 定义的发布执行 `ALTER PUBLICATION ... ADD TABLE` 或 `DROP TABLE`。若未来可能需要增删同步表，应显式列出表名（`CREATE PUBLICATION my_pub FOR TABLE t1, t2;`）。
