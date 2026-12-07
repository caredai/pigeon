---
title: "Postgres 运维、兼容性与性能优化"
category: "Postgres Guides"
lang: zh-CN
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

# Postgres 运维、兼容性与性能优化

> 语言：[English](./operations-and-compatibility.md) | **简体中文**

**Neon 即 Postgres。** Neon 在存算分离的 Serverless 架构上运行标准 PostgreSQL，因此绝大多数官方 PostgreSQL 语法、索引与查询优化实践均可直接适用；同时作为托管服务，Neon 在版本管理、大版本升级、角色权限、参数配置与本地存储方面存在若干特定行为与限制。

> 来源：[Postgres guides](https://neon.com/docs/postgresql/introduction)（更新于 2026-09-16）

---

## 1. PostgreSQL 版本支持与生命周期

> 来源：[Version support](https://neon.com/docs/postgresql/postgres-version-support)（更新于 2026-11-20）

### 官方 PostgreSQL 版本策略

- **大版本（Major versions）**（版本号第一段，例如 `18.7` 中的 `18`）：约每年发布一个大版本，自首次发布起提供 **5 年** 支持，到期后发布最后一个小版本并进入生命周期终止（EOL）。
- **小版本（Minor releases）**（版本号第二段，例如 `18.7` 中的 `7`）：仅包含缺陷修复与安全补丁（不引入新特性），至少每三个月向所有受支持的大版本同步发布一次；遇到严重漏洞或 CVE 时可能发布计划外小版本。

### Neon 当前支持的版本

Neon 与 PostgreSQL 官方 5 年支持周期保持一致，当前支持 **Postgres 14、15、16、17、18 与 19**。

- **新建项目默认版本**：**Postgres 18**（可在创建项目时手动选择 Postgres 19）。
- **截至 2026 年 11 月 Neon 上的最新小版本**：`19.0`、`18.7`、`17.12`、`16.16`、`15.20`、`14.25`。

**Postgres 19 在 Neon 上的当前限制：**
- 暂不支持 **Data API**、**Realtime** 与 **data anonymization**（数据匿名化）。
- 部分扩展尚未在 Postgres 19 上提供（包括 `anon`），创建 Postgres 19 项目前请先查阅受支持扩展列表。
- 通过 `pg_stash_advice` 创建的计划建议缓存（advice stashes）在 Postgres 19 上暂无法跨计算节点重启持久化。

### 查看当前 Postgres 版本

```sql
SELECT version();
```

也可以在 Neon Console（项目 **Overview → Postgres** 面板）或通过 Neon CLI 查看：

```bash
neon projects get <project_id> --output json  # 查看 pg_version 字段
```

### 小版本自动升级机制

- **重启时自动生效**：当 Neon 上线新小版本（会在 Neon Changelog 公告）后，计算节点（compute）将在**下一次重启时**自动升级（例如因 Scale to Zero 休眠后再次唤醒，或手动重启）。
- **常驻计算节点**：如果禁用了 Scale to Zero 或计算节点从未空闲休眠，可手动触发计算节点重启以立即应用最新小版本。
- **仅支持最新小版本**：Neon 对每个大版本仅支持最新的小版本，**不支持跳过小版本**，也**不支持降级**到旧的小版本。
- **小版本升级后的手动操作**：极少数依赖应用层决策的安全修复可能需要人工介入，届时 Neon 会通过官方渠道主动通知。

#### 近期版本在 Neon 上的上线记录

| Postgres 发布日期 | 版本列表 | Neon 首次可用日期 | 上线耗时 |
| --- | --- | --- | --- |
| 2026-11-19 | 19.0 | 2026-11-19 | 当天 |
| 2026-11-12 | 18.7, 17.12, 16.16, 15.20, 14.25 | 2026-11-12 | 30 分钟以内 |
| 2026-08-13 | 18.6, 17.11, 16.15, 15.19, 14.24 | 2026-08-18 | 5 天 |
| 2026-05-14 | 18.4, 17.10, 16.14, 15.18, 14.23 | 2026-05-19 | 5 天 |
| 2026-02-12 | 18.2, 17.8, 16.12, 15.16, 14.21 | 2026-02-13 | 1 天 |
| 2025-11-13 | 18.1, 17.7, 16.11, 15.15, 14.20 | 2025-12-03 | 20 天 |

---

## 2. 大版本升级策略

> 来源：[Upgrade](https://neon.com/docs/postgresql/postgres-upgrade)（更新于 2026-11-20）

每个 Neon 项目在创建时即锁定单一 Postgres 大版本。**Neon 不支持就地（in-place）大版本升级，也不支持 `pg_upgrade`。** 升级大版本必须新建目标版本的 Neon 项目并迁移数据。

### 升级前检查清单

1. 阅读目标版本以及**所有被跨越的中间版本**的 PostgreSQL 官方 Release Notes，排查可能影响应用的破坏性变更。
2. 确认当前数据库已安装的扩展在目标版本中均受支持：
   ```sql
   SELECT extname, extversion FROM pg_extension;
   ```

### 升级步骤

1. **在相同地域创建目标大版本的新项目**：
   ```bash
   neon projects create --name my-app-pg19 --pg-version 19 --region-id aws-us-east-2
   ```
   按需在新项目中重新配置：**Compute size**、**Autoscaling**、**Scale to Zero**、**Protected branches** 与 **IP Allow**。（若使用 Import Data Assistant，可在向导中直接创建目标项目，注意将其默认版本改为新的目标大版本。）

2. **根据数据量与停机窗口选择迁移方式**：

   | 迁移方式 | 适用场景 | 停机时间 | 关键注意事项 |
   | --- | --- | --- | --- |
   | **Import Data Assistant** | 10 GB 以下的数据库 | 导入期间有短暂停机 | 仅需源库连接串，支持跨大版本直接导入。 |
   | **`pg_dump` 与 `pg_restore`** | 任意规模的数据库 | 导出与恢复之间存在停机 | 必须使用**非池化（直连）连接串**，且必须使用**目标新版本**的 `pg_dump`/`pg_restore` 二进制（旧版 `pg_restore` 无法向新版服务端恢复）。 |
   | **管道直传（`pg_dump \| pg_restore`）** | 小型数据库 | 复制期间有短暂停机 | 省去落盘耗时，但长耗时迁移容易中断，不适合大型数据库。 |
   | **逻辑复制（Logical replication）** | 无法承受长时间停机的活跃业务库 | 近零停机 | 适合线上活跃生产环境的平滑切换。 |

3. **验证无误后切换应用连接串**：
   ```bash
   neon connection-string --project-id <new_project_id>          # 直连连接串
   neon connection-string --project-id <new_project_id> --pooled # 池化连接串
   ```

---

## 3. Neon 与原生 PostgreSQL 的兼容性差异

> 来源：[Compatibility](https://neon.com/docs/reference/compatibility)（更新于 2026-11-18）

### 角色与权限模型（`neon_superuser`）

- **无操作系统与 `superuser` 权限**：无法访问宿主机 OS，也无法使用原生 Postgres `superuser` 账号连接。
- **`neon_superuser` 角色**：通过 Neon Console、API 或 `neon roles create` 创建的角色（除非显式指定 `--access read_only` 或 `--access read_write`）——包括项目默认角色——均自动成为 `neon_superuser` 成员。
- **SQL 创建的角色**：通过 `psql` 或 Neon SQL Editor 使用 `CREATE ROLE` 创建的角色与独立部署 Postgres 中的普通新角色一致，**不属于** `neon_superuser`，需手动 `GRANT` 所需权限。
- **扩展限制**：仅可安装 Neon 官方支持的扩展；需要宿主机文件系统访问、真正 `superuser` 权限或与 Autoscaling / Scale to Zero 冲突的扩展不受支持。

### 实例级 Postgres 参数

除 `log_min_duration_statement` 可通过 Neon API 按计算节点配置（用于记录慢查询）外，实例级参数**不支持**用户自行修改。**Scale 套餐**用户如有特殊实例级参数需求，可联系 Neon Support 评估是否在平台约束内予以支持。

#### Neon 显式配置的默认参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `client_connection_check_interval` | `60000` | 毫秒 |
| `dynamic_shared_memory_type` | `mmap` | |
| `effective_io_concurrency` | `20` | |
| `effective_cache_size` | *随计算规格变化* | 按最大计算规格（`max_compute_size`）的 compute cache 大小设定 |
| `fsync` | `off` | 数据持久化由 Neon 独立存储引擎保障 |
| `hot_standby` | `off` | |
| `idle_in_transaction_session_timeout` | `300000` | 5 分钟（毫秒） |
| `listen_addresses` | `'*'` | |
| `log_connections` / `log_disconnections` | `on` | |
| `log_min_error_statement` | `panic` | |
| `log_temp_files` | `1048576` | |
| `maintenance_work_mem` | `65536`（下限） | 随 `min_compute_size` 内存变化（见下文公式） |
| `max_connections` | `112`（基准） | 随计算规格变化（见下文公式） |
| `max_parallel_workers` | `8` | |
| `max_replication_flush_lag` | `10240` | |
| `max_replication_slots` | `10` | |
| `max_replication_write_lag` | `500` | |
| `max_wal_senders` | `10` | |
| `max_wal_size` | `1024` | |
| `max_worker_processes` | `13`（基准） | 随 `max_compute_size` 变化（见下文公式） |
| `password_encryption` | `scram-sha-256` | |
| `restart_after_crash` | `off` | |
| `shared_buffers` | `128MB`（下限） | 随计算规格变化；≥18 CU 固定规格为内存的 75%（见下文） |
| `superuser_reserved_connections` | `7` | |
| `synchronous_standby_names` | `'walproposer'` | 对接 Neon Safekeepers WAL 持久化 |
| `wal_level` | `replica` | 开启逻辑复制后由 Neon 自动切换为 `logical` |
| `wal_log_hints` | `off` | |
| `wal_sender_timeout` | `10000` | |

#### 随计算规格（CU）动态计算的参数公式

设 `min_compute_size` 与 `max_compute_size` 以 **Compute Units (CU)** 计量（1 CU = 4 GB RAM）：

1. **`max_connections`**（直连上限，范围限制在 100 至 4,000 之间）：
   ```go
   compute_size = min(max_compute_size, 8 * min_compute_size)
   max_connections = max(100, min(4000, floor(compute_size * 450.61)))
   ```
   - 示例：固定 `4 CU` → `1,802`；自动扩缩容 `0.25–2 CU` → `901`；`0.25–4 CU` → `901`（受 `8 × 0.25 = 2` 封顶）；`2–8 CU` → `3,604`。
   - 大多数应用建议使用**连接池**（主机名加 `-pooler`），无论计算规格大小均可支持最多 **10,000 个并发连接**。

2. **`maintenance_work_mem`**（按 `min_compute_size` 对应 RAM 计算）：
   ```go
   maintenance_work_mem = max(min_compute_size_RAM_bytes * 1024 / 63_963_136, 65_536)
   ```
   - 示例：`0.25–0.5 CU`（1–2 GB RAM）→ `64 MB`；`1 CU`（4 GB）→ `67 MB`；`4 CU`（16 GB）→ `268 MB`；`8 CU`（32 GB）→ `537 MB`；`16 CU`（64 GB）→ `1,074 MB`；`32 CU`（128 GB）→ `2,146 MB`；`56 CU`（224 GB）→ `3,754 MB`。
   - 可在会话中临时调大（如 `SET maintenance_work_mem = '10 GB';`），但**切勿超过计算节点可用 RAM 的 60%**。

3. **`max_worker_processes`**：
   ```go
   max_worker_processes = 13 + 2 * floor(max_compute_size)
   ```
   - 示例：`max_compute_size = 4 CU` → `21`。

4. **`shared_buffers`**：
   ```go
   backends = 1 + max_connections + max_worker_processes
   shared_buffers_mb = max(128, (1023 + backends * 256) / 1024)
   ```
   - **大规格固定计算节点（≥18 CU）**：不适用上述公式，`shared_buffers` 直接设为**计算节点 RAM 的 75%**（启用 huge pages），并禁用二级本地文件缓存。

5. **`effective_cache_size`**：依据最大计算规格对应的 compute cache 大小自动设定。

#### 会话、数据库与角色级参数（`user` 上下文）

在 `pg_settings` 中 `context = 'user'` 的参数均可由用户自行设置：

```sql
-- 查询所有支持用户配置的参数
SELECT name FROM pg_settings WHERE context = 'user';

-- 在会话、数据库或角色级别生效
SET maintenance_work_mem = '1 GB';
ALTER DATABASE neondb SET maintenance_work_mem = '1 GB';
ALTER USER neondb_owner SET maintenance_work_mem = '1 GB';
```

### 存储、运行时与特性限制

| 特性 / 领域 | Neon 中的行为与限制 |
| --- | --- |
| **Tablespaces（表空间）** | **不支持。** 执行 `CREATE TABLESPACE` 会直接报错（云托管架构不开放自定义文件系统路径）。迁移至 Neon 时需移除相关表空间语句。 |
| **Unlogged tables（非日志表）** | 存储在**计算节点本地磁盘**上，**计算节点重启或 Scale to Zero 休眠后数据会丢失**（不同于原生 Postgres 仅在异常崩溃后清空）。受限于本地磁盘容量：`max(20 GiB, 15 GiB × max_compute_size)`。 |
| **Temporary tables（临时表）** | 生命周期绑定会话或事务，同样存于计算节点本地磁盘并受相同容量上限约束。 |
| **Session context（会话上下文）** | 计算节点空闲休眠并关闭连接后，所有会话级状态均会被清空：会话级 `SET` 参数、临时表、prepared statements、advisory locks、`LISTEN`/`NOTIFY` 监听器及内存统计信息。付费套餐可关闭 **Scale to Zero** 让计算节点 24/7 运行（Free 套餐在空闲 5 分钟后强制休眠）。 |
| **Cumulative statistics（累计统计）** | Postgres 累计统计视图（`pg_stat_*`）在计算节点休眠或重启后**不会保留**。 |
| **Postgres 日志** | **Scale 套餐**可通过 **Datadog** 或 **OpenTelemetry** 集成转发日志；其他套餐如需排查日志需联系 Neon Support。 |
| **编码与排序规则（Collation）** | 仅支持 **UTF8** 编码，默认排序规则为 `C.UTF-8`。系统 `libc` locale 较精简，Neon 提供完整的预定义 **`icu` locales**（可通过 `SELECT * FROM pg_collation;` 或 `\dOS+` 查看）。数据库创建后无法修改编码或排序规则。 |
| **`track_commit_timestamp`** | 因平台架构限制**暂不支持**。 |

#### 使用 ICU 排序规则创建数据库或列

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

## 4. 行级安全（RLS）与 Drizzle ORM 实践

> 来源：[Postgres RLS](https://neon.com/docs/guides/row-level-security)（更新于 2026-11-09）、[Simplify RLS with Drizzle](https://neon.com/docs/guides/rls-drizzle)（更新于 2026-11-10）、[Run RLS queries with Drizzle ORM](https://neon.com/docs/guides/rls-query-execution)（更新于 2026-11-13）

### Neon Data API 中的核心 RLS 机制

通过 **Neon Data API** 向客户端暴露表时，**必须为每张暴露的表开启 RLS**——否则任何已认证用户都能读取整张表的所有行。

- 在分支上启用 Data API 后，Postgres 会自动提供 `auth.user_id()` 函数，用于从当前请求的 JWT claims 中提取用户 ID。
- **RLS 仅负责行级过滤，不授予表级权限。** 仍需显式向 `authenticated`（以及按需向 `anonymous`）角色授予表权限（`GRANT`）。

```sql
CREATE TABLE notes (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  user_id text DEFAULT (auth.user_id()) NOT NULL,
  body text
);

GRANT SELECT, INSERT, UPDATE, DELETE ON notes TO authenticated;

ALTER TABLE notes ENABLE ROW LEVEL SECURITY;

-- 省略 WITH CHECK 时，Postgres 会自动将 USING 条件同时应用于 INSERT 和 UPDATE
CREATE POLICY "users_can_only_access_own_notes" ON notes
  FOR ALL
  TO authenticated
  USING ((SELECT auth.user_id()) = user_id);
```

### 使用 Drizzle ORM 声明式管理 RLS

`drizzle-orm/neon` 提供的辅助函数可在 TypeScript Schema 中直接声明并迁移 RLS 策略：

- **`crudPolicy({ role, read, modify })`**：按角色或角色数组（`authenticatedRole`、`anonymousRole` 或自定义 `pgRole`）自动生成 `SELECT`/`INSERT`/`UPDATE`/`DELETE` 策略。`read` 与 `modify` 支持 `true`、`false`、SQL 表达式（如 `authUid(table.userId)`）或 `null`（跳过生成）。
- **`authUid(column)`**：生成 `(select auth.user_id() = column)` 条件。
- **`pgPolicy(name, { for, to, using, withCheck })`**：用于需要区分命令或区分 `USING` 与 `WITH CHECK` 的细粒度规则（如“仅允许在创建后 24 小时内修改”），也支持跨表关联共享策略以及对 Postgres 视图启用 RLS。

#### 常见 Drizzle RLS 模式

1. **用户私有数据（`crudPolicy`）**：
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

2. **基于角色的访问控制（`anonymousRole` + `authenticatedRole`）**：
   - `anonymousRole` 设为 `read: true, modify: false`（公开只读），`authenticatedRole` 设为 `read: true, modify: authUid(table.userId)`（仅可修改自己的记录）。
   - 注意：使用 `anonymous` 角色的请求仍须携带匿名 JWT，Data API 会拒绝不带 JWT 的请求。

3. **限时修改（`pgPolicy` 区分 `using` 与 `withCheck`）**：
   - 在 `for: 'update'` 策略中设置 `using: userOwnsTodo` 与 `withCheck: sql\`(${userOwnsTodo} and ${table.createdAt} > now() - interval '24 hours')\``。

4. **关联表与共享数据策略**：
   - 结合 `crudPolicy`（通过子查询校验父表归属，如 `(select notes.owner_id = auth.user_id() from notes where notes.id = ${table.noteId})`）与额外的 `pgPolicy`（`for: 'select'`，校验 `notes.shared`）。

### 运行时安全执行 RLS 查询

| 角色 / 连接串 | 角色属性 | RLS 生效情况 | 适用场景 |
| --- | --- | --- | --- |
| `neondb_owner`（`DATABASE_URL`） | `BYPASSRLS`, `LOGIN` | **绕过 RLS** | Schema 迁移、管理脚本、后台任务（若用于用户请求，必须在 `WHERE` 中手动校验权限）。 |
| `authenticated` / `anonymous` | `NOLOGIN` | 强制生效 | **前端**通过 Neon Data API 发起查询（由平台自动校验 JWT）。 |
| 自定义角色如 `authenticated_backend`（`DATABASE_AUTHENTICATED_URL`） | `LOGIN`，**无** `BYPASSRLS` | **强制生效** | **后端**通过 `@neondatabase/serverless` + Drizzle 执行受 RLS 保护的查询。 |

#### 后端执行 RLS 的完整步骤

1. **在 Postgres 中创建自定义登录角色**（Drizzle 迁移不支持管理角色和授权，需直接执行 SQL 或写入自定义迁移）：
   ```sql
   CREATE ROLE authenticated_backend WITH LOGIN PASSWORD 'your_secure_password';
   GRANT USAGE ON SCHEMA public TO authenticated_backend;
   ```
2. **在 Drizzle 中映射角色**：使用 `pgRole('authenticated_backend').existing()`，并同时为 `backendRole` 和（若使用 Data API）`authenticatedRole` 配置 `crudPolicy`。
3. **通过直连（非池化）连接串生成并执行迁移**：
   ```bash
   npx drizzle-kit generate --dialect postgresql --schema ./src/schema.ts --out ./drizzle
   npx drizzle-kit migrate
   ```
   > **重要提示：** 请务必使用 `drizzle-kit generate` + `migrate`，不要使用 `drizzle-kit push`。在 `drizzle-kit` 0.31.11 的测试中，`push` 创建的策略缺少 `USING` 与 `WITH CHECK` 表达式，导致行过滤失效。
4. **建表完成后授予表级权限**：
   ```sql
   GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE todos TO authenticated_backend;
   GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE todos TO authenticated; -- 若同时使用 Data API
   ```
5. **在事务内通过 `set_config` 注入已验证的 JWT claims**（使用 `@neondatabase/serverless` `Pool` + `jose`，不使用 `neon-http` 的 `$withAuth`）：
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

## 5. 索引类型与查询性能优化

> 来源：[Indexes](https://neon.com/docs/postgresql/index-types)（更新于 2026-07-31）、[Optimize queries](https://neon.com/docs/postgresql/query-performance)（更新于 2026-09-16）

### Postgres 索引类型对比

索引能显著加速查询，但会增加存储占用和写入同步开销。应按查询谓词选择合适的索引类型：

| 索引类型 | 默认类型 | 最佳适用场景 | 支持的操作 | 权衡与注意事项 |
| --- | --- | --- | --- | --- |
| **B-tree** | 是 | 通用等值查询、范围查询、排序、前缀匹配 `LIKE 'foo%'` | `=`, `<`, `<=`, `>`, `>=`, `BETWEEN`, `IN`, `ORDER BY` | 小表或低基数列上优化器可能选择顺序扫描。 |
| **Hash** | 否 | 高基数列的精确等值查找（如 email、token） | 仅支持 `=` | 不支持范围查询与排序。 |
| **GiST** | 否 | 空间地理数据 / PostGIS（`ST_DWithin`）、几何类型、全文邻近搜索 | 广义子树布尔谓词、距离与包含查询 | 构建与更新开销高于 B-tree。 |
| **GIN** | 否 | 数组（`TEXT[]`）、`JSONB`、全文检索（`tsvector`） | `@>`（包含）、`&&`（重叠）、`@@`（全文匹配） | 存储占用更大，构建与写入更新较慢。 |
| **BRIN** | 否 | 物理存储自然有序的超大型表（如时序 `timestamp`） | 基于数据块范围摘要的范围扫描（`BETWEEN`） | 极其紧凑且构建极快，但精度较低，查询时可能多读块。 |

#### 高级索引策略

- **多列联合索引（Multicolumn）**：`CREATE INDEX idx_sensor_ts ON temperature_readings (sensor_id, timestamp);` —— 可加速 `(sensor_id)` 单独过滤或 `(sensor_id, timestamp)` 联合过滤，但**无法**加速仅按 `(timestamp)` 过滤的查询。
- **部分索引（Partial）**：`CREATE INDEX idx_high_temp ON temperature_readings (temperature) WHERE temperature > 30;` —— 仅索引热点子集，体积更小。
- **表达式 / 函数索引（Expression）**：`CREATE INDEX idx_lower_username ON users (LOWER(username));` —— 避免查询时逐行计算，适用于大小写不敏感匹配。
- **在线建索引**：使用 `CREATE INDEX CONCURRENTLY ...` 避免在生产表上阻塞写入。

### 系统化查询优化流程

#### 1. 收集查询统计（`pg_stat_statements`）

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;

-- 平均执行耗时最长的 Top 100 查询
SELECT userid, query, calls, mean_exec_time
FROM pg_stat_statements
ORDER BY mean_exec_time DESC
LIMIT 100;

-- 调用频率最高的 Top 100 查询
SELECT userid, query, calls, total_exec_time / 1000 AS total_seconds, mean_exec_time AS avg_ms
FROM pg_stat_statements
ORDER BY calls DESC
LIMIT 100;
```

CLI 快捷命令：`neon inspect db outliers` 与 `neon inspect db calls`。

#### 2. 分析执行计划（`EXPLAIN`）

- 使用 `EXPLAIN (ANALYZE, BUFFERS) SELECT ...;` 查看实际耗时、返回行数以及顺序扫描与索引扫描情况。
- 对 `INSERT`/`UPDATE`/`DELETE` 语句，务必包裹在 `BEGIN; EXPLAIN ANALYZE ...; ROLLBACK;` 中以免改动数据。
- **Postgres 19 `PLAN_ADVICE`**：Neon 的 Postgres 19 计算节点已预加载 `pg_plan_advice`，无需手动 `LOAD` 即可直接使用 `EXPLAIN (PLAN_ADVICE)` 或设置 `pg_plan_advice.advice` 稳定执行计划。
- **Neon SQL Editor** 内置可视化 `EXPLAIN`/`ANALYZE` 视图；若大表数据变化剧烈导致 `autovacuum` 统计滞后，可手动执行 `ANALYZE`。

#### 3. Schema 与查询设计

- **排查缺失或未使用的索引**：对比 `pg_stat_user_tables` 中的 `seq_scan` 与 `idx_scan`，或运行 `neon inspect db unused-indexes` 与 `neon inspect db seq-scans`。
- **选用紧凑的数据类型**：范围允许时优先使用 `SMALLINT` 而非 `INTEGER`/`BIGINT`，降低内存与缓存占用。
- **使用 Prepared Statements**：通过 `PREPARE` / `EXECUTE` 复用执行计划。注意在 Neon **池化连接（PgBouncer）**下仅支持**协议级（protocol-level）** prepared statements。
- **限制结果集**：大表查询始终使用分页或 `LIMIT`。

#### 4. Neon 资源、缓存命中率与膨胀治理

- **计算节点缓存命中率（自动扩缩容及 <18 CU 固定计算节点）**：Neon 将最多 75% 的计算节点 RAM 用作本地文件缓存（LFC）。安装 `neon` 扩展后查询 `neon_stat_file_cache`（目标 **≥99%**；低于 99% 说明工作集可能超出内存）：
  ```sql
  CREATE EXTENSION IF NOT EXISTS neon;
  SELECT * FROM neon_stat_file_cache;
  -- file_cache_hit_ratio = (file_cache_hits / (file_cache_hits + file_cache_misses)) * 100
  ```
  - CLI 快捷命令：`neon inspect db lfc-hit-rate` 与 `neon inspect db working-set`。
  - **注意（≥18 CU 固定规格计算节点）**：此时数据缓存在 Postgres `shared_buffers` 而非 LFC 中，`neon_stat_file_cache` 不再反映工作集缓存；请查看控制台的 **Compute cache hit rate** 图表或 `SHOW shared_buffers`。
  - 缓存统计在计算节点重启或休眠时会清零，请在运行代表性负载后再评估命中率。
- **连接池**：在主机名后追加 `-pooler` 启用 PgBouncer 连接池（最高支持 10,000 并发连接）。
- **表与索引膨胀（Bloat）**：由 MVCC 死元组堆积引起。可通过 `neon inspect db bloat` 快速估算；日常使用 `VACUUM table_name;` 在线回收可复用空间，或用 `REINDEX TABLE table_name;` 重建膨胀索引（注意：`VACUUM FULL` 与 `REINDEX` 会持有重锁，建议安排在维护窗口执行）。

---

## 6. 常用 SQL 与运维诊断查询参考

> 来源：[Query reference](https://neon.com/docs/postgresql/query-reference)（更新于 2026-07-22）

### 核心 SQL 语法速览

- **DDL 与 DML**：`CREATE TABLE`、`ALTER TABLE ... ADD/RENAME/DROP COLUMN`、`INSERT`、`UPDATE`、`DELETE`、`SELECT ... WHERE ... ORDER BY ... NULLS LAST LIMIT n`。
- **连接（Joins）**：`INNER JOIN`、`LEFT/RIGHT/FULL OUTER JOIN`、`CROSS JOIN`、自连接（Self Join）与 `JOIN ... USING(col)`。
- **事务控制**：`BEGIN; ... SAVEPOINT sp; ... ROLLBACK TO SAVEPOINT sp; ... COMMIT;`（或 `ROLLBACK;`）。
- **视图与物化视图**：普通 `CREATE OR REPLACE VIEW`（虚拟视图）与 `CREATE MATERIALIZED VIEW` + `REFRESH MATERIALIZED VIEW`（物理持久化快照）。
- **存储过程与函数**：`CREATE OR REPLACE PROCEDURE ... LANGUAGE plpgsql`（支持内部 `COMMIT`/`ROLLBACK`，用 `CALL` 调用）与 `CREATE OR REPLACE FUNCTION ... RETURNS ...`（用 `SELECT` 调用）。

### 运维与性能诊断查询

```sql
-- 1. 查看分支逻辑数据大小（不包含 Neon 即时恢复所需的历史数据）
SELECT pg_size_pretty(sum(pg_database_size(datname))) FROM pg_database;

-- 2. 查看当前 Postgres 实例的全部参数配置
SHOW ALL;

-- 3. 按执行时长降序查看当前活跃查询
SELECT pid, usename, state, now() - query_start AS duration, query
FROM pg_stat_activity
WHERE state <> 'idle'
ORDER BY duration DESC;

-- 4. 查看直连连接数占 max_connections 的比例（不含连接池）
SELECT (SELECT SUM(numbackends) FROM pg_stat_database)
     / (SELECT setting::float FROM pg_settings WHERE name = 'max_connections') AS conn_ratio;

-- 5. 取消正在运行的查询 vs. 终止整个会话
SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE datname = 'neondb' AND pid <> pg_backend_pid();
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'neondb' AND pid <> pg_backend_pid() AND state = 'idle';

-- 6. 查看等待授予的锁以及各数据库的死锁次数
SELECT l.pid, l.relation::regclass, l.mode, a.query
FROM pg_locks l JOIN pg_stat_activity a ON l.pid = a.pid
WHERE NOT l.granted;

SELECT datname, deadlocks FROM pg_stat_database;

-- 7. 检查表的顺序扫描 vs. 索引扫描、VACUUM/ANALYZE 时间与死行占比
SELECT relname, seq_scan, idx_scan, last_autovacuum, last_autoanalyze,
       n_dead_tup,
       CASE WHEN (n_live_tup + n_dead_tup) > 0
            THEN ROUND((n_dead_tup::float / (n_live_tup + n_dead_tup))::numeric, 2)
            ELSE 0 END AS dead_rows_ratio
FROM pg_stat_user_tables
ORDER BY seq_scan DESC;
```
