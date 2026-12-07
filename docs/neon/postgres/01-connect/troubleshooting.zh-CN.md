---
title: "连接错误、延迟与超时故障排查"
category: "Connect to Postgres"
lang: zh-CN
canonical: "./troubleshooting.md"
fetched_at: "2026-12-06"
sources:
  - title: "Connection errors"
    url: "https://neon.com/docs/connect/connection-errors"
    last_updated: "2026-12-04"
  - title: "Connection latency and timeouts"
    url: "https://neon.com/docs/connect/connection-latency"
    last_updated: "2026-11-20"
---

# 连接错误、延迟与超时故障排查

> 语言：[English](./troubleshooting.md) | **简体中文**

排查具体错误前，请先查看 [neonstatus.com](https://neonstatus.com/) 或运行 `neon incidents` 以排除平台级故障。

---

## SNI 与端点路由错误

> 来源：[Connection errors](https://neon.com/docs/connect/connection-errors)（更新于 2026-12-04）

### `ERROR: Endpoint ID is not specified`

Neon 依赖 TLS 的 **服务器名称指示（SNI）** 从主机名首段提取计算端点 ID（如 `ep-cool-darkness-123456`）来路由连接，因为 Postgres 线协议本身不传输域名。

- **首选方案：** 将 Postgres 客户端库升级至 `libpq` >= **14**（2021 年 9 月发布；Linux/macOS 可运行 `pg_config --version`，Windows 可查看 `libpq.dll` 属性）。
- **无法升级时的变通方案：**

| 方案 | 语法 / 配置 | 说明 |
| --- | --- | --- |
| **A. URL `options` 参数** | `...?options=endpoint%3D<endpoint_id>` | `%3D` 为 `=` 的 URL 编码。旧参数名 `project` 已弃用但仍向后兼容。 |
| **B. 数据库字段使用 `libpq` 键值语法** | `dbname=neondb options=endpoint=<endpoint_id>` | 适用于内置旧版 `libpq` 且无法升级的 GUI 客户端。 |
| **C. Go 客户端（`pgx`、`lib/pq`、`go-pg`）** | `sslmode=verify-full` | 触发 Go TLS 库发送 SNI 信息。 |
| **D. 密码字段编码** | `endpoint=<endpoint_id>;<password>` 或 `endpoint=<endpoint_id>$<password>` | 当密码字段不允许 `;` 时（如 AWS DMS）使用 `$`。该方案会将认证从 `scram-sha-256` 降级为 TLS 内的 `password` 明文传输，务必配合 `sslmode=verify-full` 或 channel binding 使用；未来计划弃用。 |

### 已测试驱动的 SNI 支持情况

| 驱动 | 语言 | SNI 支持 | 说明 |
| --- | --- | --- | --- |
| `npgsql` | C# | 是 | — |
| `Postgrex` | Elixir | 是 | 需在 `ssl_opts` 中配置 `server_name_indication` |
| `github.com/lib/pq` | Go | 是 | 已弃用，建议改用 `pgx` |
| `pgx` | Go | 是 | 推荐；`v5.0.0-beta.3+` 支持 SNI |
| `go-pg` | Go | 是 | 需使用 `sslmode=verify-full` |
| `JDBC` | Java | 是 | — |
| `node-postgres` (`pg`) | JS/TS | 是 | 需设置 `ssl: { sslmode: 'require' }` |
| `postgres.js` | JS/TS | 是 | 需设置 `ssl: 'require'` |
| `asyncpg` | Python | 是 | — |
| `pg8000` | Python | 是 | 需 `scramp >= 1.4.3`（已随 `pg8000 >= 1.29.3` 附带） |
| `PostgresClientKit` | Swift | 否 | 需使用 SNI 变通方案 |
| `PostgresNIO` | Swift | 是 | — |
| `postgresql-client` | TypeScript | 是 | — |

---

## 常见连接错误速查

> 来源：[Connection errors](https://neon.com/docs/connect/connection-errors)（更新于 2026-12-04）

| 错误信息 | 根本原因 | 解决方案 |
| --- | --- | --- |
| `password authentication failed for user` / `connection is insecure` | 凭据错误、未启用 SSL（`sslmode=require`）或驱动不支持 SNI。 | 核对 Console 中的用户、密码、主机名、端口 `5432` 与数据库名；启用 SSL；必要时应用 SNI 方案。 |
| `Couldn't connect to compute node` | Neon 代理无法连接计算节点，常见于 scale-to-zero 唤醒期间的高频重试。 | 检查状态页，稍等数百毫秒待计算节点重启，用 `psql` 验证并增加退避重试。 |
| `P1001: Can't reach database server`（Prisma） | 空闲计算节点冷启动唤醒期间，Prisma 查询引擎等待超时。 | 调高 `PrismaNeon` 的 `connectionTimeoutMillis`（或 Prisma 连接池超时）并增加重试。 |
| `Error undefined: Database error` / `prepared statement "s0" already exists` | 通过 `-pooler`（PgBouncer）连接执行了 Prisma Migrate（如 `prisma migrate dev`）。 | 为迁移任务配置**直连**（非池化）连接字符串。 |
| `Terminating connection due to administrator command` | 连接空闲时间达到自动挂起阈值（默认 **5 分钟**），计算节点缩容至零导致断连。 | 重新建连或使用带健康检查的连接池；付费套餐可调整或关闭 scale-to-zero（Free 套餐无法关闭）。 |
| `unsupported startup parameter` / `...in options` | 池化连接携带了 PgBouncer 不跟踪的启动参数（仅允许 `client_encoding`、`datestyle`、`timezone`、`standard_conforming_strings`、`application_name`）。 | 移除不支持的启动参数，或改用直连连接字符串。 |
| `You have exceeded the limit of concurrently active endpoints`（`active endpoints limit exceeded`） | 达到套餐允许的最大并发活跃计算节点上限。 | 挂起其他活跃计算节点，或在 Scale 套餐的 Console 中申请提升配额。 |
| `Remaining connection slots are reserved for roles with the SUPERUSER attribute` | Postgres `max_connections` 已耗尽。 | 清理空闲或长连接、切换至 `-pooler`、扩容计算规格，或联系 Neon 支持提高 `default_pool_size`。 |
| `Relation not found` | 在事务模式池化连接上执行 `SET search_path`，后续事务落到了其他后端连接。 | 使用 `SET LOCAL search_path`、显式 `schema.table`、`ALTER ROLE ... SET search_path` 或直连。 |
| `cannot execute ... in a read-only transaction (SQLSTATE 25006)` | (1) 连接到**只读副本**（`SELECT pg_is_in_recovery();` 返回 `t`）；(2) 会话/事务被设为只读（`SHOW default_transaction_read_only;`）；(3) 池化后端连接继承了前序客户端遗留的 `default_transaction_read_only = on`。 | 将写请求路由至主读写计算节点；用事务级 `BEGIN TRANSACTION READ ONLY` 替代会话级设置，或执行 `RESET default_transaction_read_only` / `DISCARD ALL`；管理任务使用直连。 |
| `Postgrex: DBConnection ConnectionError ssl send: closed` | Elixir Postgrex 的 `:idle_interval` 默认为 `1000ms`，频繁心跳阻止 scale-to-zero 并触发断连错误。 | 在 Repo 配置中调高 `:idle_interval`（如 `idle_interval: :timer.hours(24)`）。 |
| `query_wait_timeout SSL connection has been closed unexpectedly` | 查询在 PgBouncer 队列中等待超过 **120 秒**（`query_wait_timeout`）。 | 优化慢查询或批量 `INSERT`/`UPDATE`，并提高最小计算规格以增大 `default_pool_size`。 |
| `The request could not be authorized due to an internal error` | 同一浏览器在不同窗口登录了其他 Neon 账号，导致当前 Console 会话无权访问该项目。 | 切换回拥有该项目访问权限的 Neon 账号。 |
| `Terminating connection due to idle-in-transaction timeout` | 事务开启后空闲时间超过 `idle_in_transaction_session_timeout`（默认 **`5min` / 300,000 ms**）。 | 缩短事务时长；必要时可临时通过 `SET` / `ALTER DATABASE` / `ALTER ROLE ... SET idle_in_transaction_session_timeout = <值或 0>` 调整（注意：长空闲事务会阻碍 vacuum 并导致表膨胀）。 |

### Console Tables 页面无法访问与 DNS 解析失败

**`The browser couldn't reach the database`（Console Tables 页面）** —— 按优先级排查：
1. **计算节点冷启动：** 等待 1–2 秒后点击 **Retry**（可在 **Branches** 页面确认状态为 `Idle` 或 `Active`）。
2. **浏览器扩展拦截：** 广告拦截/隐私插件（uBlock Origin、Privacy Badger）或企业代理拦截了 `*.neon.tech`（使用无痕模式测试或在 DevTools Network 中查看）。
3. **IP Allow 拦截（Scale 套餐）：** Tables 页面直接从浏览器所在 IP 发起连接，需在 **Settings > Networking** 中放行当前 IP，或启用 **Restrict IP access to protected branches only**。
4. **DNS 解析失败：** 使用 `nslookup` 诊断：

```bash
# Test default resolver (failure often returns REFUSED)
nslookup ep-cool-darkness-a1b2c3d4.ap-southeast-1.aws.neon.tech

# Compare against public DNS
nslookup ep-cool-darkness-a1b2c3d4.ap-southeast-1.aws.neon.tech 8.8.8.8
```

若公共 DNS 可正常解析，请在系统/路由器/移动设备切换至 Google DNS（`8.8.8.8`、`8.8.4.4`）或 Cloudflare DNS（`1.1.1.1`、`1.0.0.1`），关闭干扰 DNS 的系统级 HTTP/HTTPS 代理（`http_proxy`/`https_proxy`），或通过 VPN 连接。

---

## 连接延迟与超时优化

> 来源：[Connection latency and timeouts](https://neon.com/docs/connect/connection-latency)（更新于 2026-11-20）

Neon 计算节点默认在空闲 **300 秒（5 分钟）** 后自动缩容至零（scale to zero）。将 **Idle** 计算节点唤醒至 **Active**（冷启动）通常耗时**数百毫秒**（不含网络 RTT 与其他集成服务的启动时间）。也可通过 Neon 的 Start/Suspend Endpoint API 编程控制启停。

### 1. 调整或关闭 Scale to Zero

- **付费套餐：** 可完全关闭 scale to zero 以消除冷启动，或通过 API 将 `suspend_timeout_seconds` 调整至最长 **7 天**（Scale 套餐最低可设为 **1 分钟**），并结合 Autoscaling 降低闲时成本：

```bash
curl --request PATCH \
  --url https://console.neon.tech/api/v2/projects/{project_id}/endpoints/{endpoint_id} \
  --header "authorization: Bearer $NEON_API_KEY" \
  --header 'content-type: application/json' \
  --data '{"endpoint": {"suspend_timeout_seconds": 300}}'
```

- **重要提示：** 长期不挂起的计算节点无法自动应用 Neon 每周发布的计算镜像更新，建议每周手动重启一次计算节点。

### 2. 区域就近部署与缓存

- 将应用与 Neon 项目部署在**同一云区域**以最小化网络往返延迟。
- 对高频读取数据引入应用层缓存（如 Redis）以减少数据库访问次数。

### 3. 调高客户端连接超时

为冷启动预留充足的连接超时时间：

```javascript
// Node.js (pg)
const pool = new Pool({
  connectionString: process.env.DATABASE_URL,
  connectionTimeoutMillis: 10000,
  idleTimeoutMillis: 10000,
});
```

```python
# Python (psycopg2)
conn = psycopg2.connect(os.environ['DATABASE_URL'], connect_timeout=10)
```

```java
// Java (JDBC)
Properties props = new Properties();
props.setProperty("connectTimeout", "10");
Connection conn = DriverManager.getConnection(System.getenv("DATABASE_URL"), props);
```

```typescript
// Prisma 7 with @prisma/adapter-neon
// Note: URL connect_timeout / pool_timeout params do not apply to the adapter
const adapter = new PrismaNeon({
  connectionString: process.env.DATABASE_URL!,
  connectionTimeoutMillis: 15000,
});
```

### 4. 指数退避重试与随机抖动

对建连逻辑封装带随机抖动（jitter）的指数退避重试（例如 `node-retry` 配置 `retries: 5, minTimeout: 4000, randomize: true`），避免冷启动或瞬时断连期间的重试风暴。

### 5. 使用 `sslnegotiation=direct` 降低 TLS 握手延迟

PostgreSQL 17+ 客户端支持 `sslnegotiation=direct`，可跳过额外的 SSL 协商往返。Neon 代理层已支持该特性，**无论底层 Postgres 数据库版本如何**，只要客户端为 PostgreSQL 17+ 即可生效：

```text
postgresql://[user]:[password]@[neon_hostname]/[dbname]?sslmode=verify-full&sslnegotiation=direct
```
