---
title: "连接池、安全与延迟"
category: "Connect to Postgres"
lang: zh-CN
canonical: "./pooling-and-security.md"
fetched_at: "2026-12-06"
sources:
  - title: "Passwordless auth"
    url: "https://neon.com/docs/connect/passwordless-connect"
    last_updated: "2026-07-24"
  - title: "Connect to Neon securely"
    url: "https://neon.com/docs/connect/connect-securely"
    last_updated: "2026-12-01"
  - title: "Connection pooling"
    url: "https://neon.com/docs/connect/connection-pooling"
    last_updated: "2026-11-26"
  - title: "Using Neon from highly elastic serverless platforms"
    url: "https://neon.com/docs/guides/serverless-connection-pooling"
    last_updated: "2026-10-29"
  - title: "Benchmarking latency in Neon's serverless Postgres"
    url: "https://neon.com/docs/guides/benchmarking-latency"
    last_updated: "2026-11-10"
---

# 连接池、安全与延迟

> 语言：[English](./pooling-and-security.md) | **简体中文**

本文涵盖 Neon 托管 PgBouncer 连接池机制、高弹性 Serverless 环境的池容量规划与容器挂起防泄漏策略、强制 SSL/TLS 与通道绑定（Channel Binding）、无密码认证以及延迟基准测试方法。

---

## 连接池（PgBouncer）

> 来源：[Connection pooling](https://neon.com/docs/connect/connection-pooling)（更新于 2026-11-26）

Neon 通过**事务模式下的托管 PgBouncer（`pool_mode=transaction`）**提供连接池，将最多 **10,000 个并发客户端连接**复用至更少的 Postgres 后端会话。

- **启用池化：** 在连接字符串主机名的计算端点 ID 后添加 `-pooler`。池化端点始终处于启用状态，Console 中的 **Connection pooling** 开关仅用于切换显示的连接字符串。
- **按用户与数据库划分连接池：** PgBouncer 为每个 `(role, database)` 组合创建独立连接池，单池上限为 `default_pool_size`（`max_connections` 的 90%），所有池共享计算节点总的 `max_connections` 额度。

```text
# Pooled (default for application traffic)
postgresql://user1:AbC123dEf@ep-cool-darkness-123456-pooler.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require

# Direct (session-dependent / admin workloads)
postgresql://user1:AbC123dEf@ep-cool-darkness-123456.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require
```

### 池化 vs. 直连适用场景

- **适用池化连接：** Web 与 Serverless 应用、按请求建连负载、大量短生命周期连接。
- **适用直连：** Schema 迁移、`pg_dump` / `pg_restore`、逻辑复制、`LISTEN` / `NOTIFY`、会话级咨询锁（advisory locks）、`SET` / 临时表 / 持久预处理语句、`CREATE INDEX CONCURRENTLY`、长耗时分析查询。

### 事务模式限制与 `SET` 状态泄漏

在 `pool_mode=transaction` 下，每次事务结束后后端连接即归还池中，不会重置会话状态。

**池化连接不支持的特性：**
- `SET` / `RESET`（会话变量）
- `LISTEN` / `NOTIFY`
- `WITH HOLD CURSOR`
- SQL 级 `PREPARE` / `DEALLOCATE`
- 带 `PRESERVE` / `DELETE ROWS` 的临时表
- `LOAD` 语句
- 会话级咨询锁

**`SET` / `search_path` 风险：** PgBouncer 仅跟踪并恢复 7 个客户端参数（`client_encoding`、`DateStyle`、`TimeZone`、`standard_conforming_strings`、`application_name`、`IntervalStyle`、`default_transaction_read_only`）。包括 `search_path`、`statement_timeout`、`synchronous_commit` 在内的其余设置会残留在后端连接上并影响同一 `(role, database)` 池中的其他客户端。解决方案：
1. 在事务内使用 `SET LOCAL`（`BEGIN; SET LOCAL search_path TO myschema, public; ... COMMIT;`）
2. 在 SQL 中显式指定 Schema（`SELECT * FROM myschema.mytable`）
3. 在角色级别设置默认值（`ALTER ROLE user1 SET search_path TO myschema, public;`，对新建后端连接生效）
4. 使用直连（如依赖 `SET` 的 `pg_dump` 必须直连）

**协议级预处理语句（Protocol-level prepared statements）：** 自 PgBouncer 1.22.0 起支持（每连接上限 `max_prepared_statements=1000`）。请使用驱动暴露的协议级预处理（如 `pg` 的命名查询或 `psycopg 3` 的 `prepare=True`），而非 SQL 级 `PREPARE`。

### 计算节点连接上限与 PgBouncer 参数

Neon 为超级用户保留 7 个连接槽位（例如 0.25 CU 上共 112 个连接，应用可用直连数为 105）。9 CU 及以上规格的 `max_connections` 封顶为 **4,000**。

| 计算规格 (CU) | 内存 (RAM) | `max_connections` | `default_pool_size` (90%) |
| --- | --- | --- | --- |
| 0.25 | 1 GB | 112 | 100 |
| 0.50 | 2 GB | 225 | 202 |
| 1 | 4 GB | 450 | 405 |
| 2 | 8 GB | 901 | 810 |
| 3 | 12 GB | 1351 | 1215 |
| 4 | 16 GB | 1802 | 1621 |
| 5 | 20 GB | 2253 | 2027 |
| 6 | 24 GB | 2703 | 2432 |
| 7 | 28 GB | 3154 | 2838 |
| 8 | 32 GB | 3604 | 3243 |
| 9 – 56 | 36 – 224 GB | 4000（上限） | 3600 |

**托管 PgBouncer 配置**（用户不可直接修改，如需调整 `default_pool_size` 请联系 Neon 支持）：

```ini
[pgbouncer]
pool_mode=transaction
max_client_conn=10000
default_pool_size=0.9 * max_connections
max_prepared_statements=1000
query_wait_timeout=120
```

| 限制项 | 数值 | 超限表现 |
| --- | --- | --- |
| `max_client_conn` | 10,000 | 立即报错：`no more connections allowed (max_client_conn)` |
| `default_pool_size` | `max_connections` 的 90% | 查询在 PgBouncer 中排队，等待 120 秒后报 `query_wait_timeout` |
| `max_connections` | 112 – 4,000（按 CU） | 直连报错：`FATAL: remaining connection slots are reserved` |

### 状态检查、容错与监控

```sql
SHOW max_connections;

SELECT usename, count(*)
FROM pg_stat_activity
WHERE datname = '<database_name>'
GROUP BY usename;
```

- **应对计算节点重启：** 配置连接池健康检查（如 SQLAlchemy `pool_pre_ping`、HikariCP 校验查询）、连接生命周期参数（`maxLifetime`、`idleTimeoutMillis`）以及指数退避重试。
- **监控：** 在 Neon Console 的 Monitoring 页面查看 **Pooler client connections**（活跃/空闲/等待）与 **Pooler server connections**（活跃/空闲及与 `default_pool_size` 的对比），或通过 OpenTelemetry / Datadog 导出 PgBouncer 指标。

---

## Serverless 连接池实践

> 来源：[Using Neon from highly elastic serverless platforms](https://neon.com/docs/guides/serverless-connection-pooling)（更新于 2026-10-29）

高弹性平台（AWS Fargate、Google Cloud Run、Modal、Vercel、AWS Lambda）可在数秒内从零扩容至数百个实例。建立原始 Postgres TCP 连接（TCP 握手 + TLS + 认证 + 后端进程创建）耗时约 **50–100 ms**，若不加控制极易引发连接风暴。

### 并发模型与驱动策略

- **单请求隔离（如 AWS Lambda）：** 每个并发请求启动独立实例，默认本地连接池（每实例 5–10 连接）会瞬间打满连接并在实例冻结时留下“僵尸”连接。优先使用 HTTP Serverless 驱动（`@neondatabase/serverless`，约 3 次往返，TCP 约 8 次）。
- **多请求并发（Cloud Run、Fargate、Vercel Fluid Compute、Modal）：** 单容器在共享内存内并发处理多请求。应在容器启动时全局初始化客户端 TCP 连接池，将单容器最大连接数限制在 **`1–2`**，并指向 Neon `-pooler` 端点。

### 容器挂起导致的连接泄漏与容量计算

当 Serverless 平台将空闲容器挂起时，容器 CPU 被暂停，客户端的空闲清理定时器（如 `idleTimeoutMillis`、Python 池清理线程）**停止运行**，物理 TCP 套接字仍停留在 Neon/PgBouncer 侧形成“幽灵”连接。

峰值连接需求遵循 $\text{Total Connections} = C \times P$（$C$ 为并发容器数，$P$ 为单容器本地池大小）：

| 计算模型 | 并发容器数 ($C$) | 本地池大小 ($P$) | 总客户端连接数 | 风险评估 |
| --- | --- | --- | --- | --- |
| 传统单体服务器 | 5 | 20 | 100 | 静态、可预测 |
| 未优化 Serverless | 300 | 10 | **3,000** | 瞬间打满 `max_connections` 或 PgBouncer |
| 优化后 Serverless | 300 | 1 | **300** | 贴合真实并发，稳定可控 |

### 生产最佳实践

1. **应用流量始终使用 `-pooler`（`DATABASE_URL`）**，仅将直连（`DIRECT_URL`）留给迁移或 `pg_dump`。
2. **全局初始化连接池**（置于请求处理函数之外），并将单容器上限设为 **`max: 1` 或 `max: 2`**。
3. **在容器挂起/终止前清理连接：**
   - **Vercel Fluid Compute：** 使用 `@vercel/functions` 的 `attachDatabasePool(pool)` 并设置 `idleTimeoutMillis: 5000`。
   - **Modal：** 在 `@modal.enter()` 中打开 `ConnectionPool`，将 `max_size` 对齐 `@modal.concurrent(max_inputs=...)`，并在 `@modal.exit()` 中关闭（拥有 30 秒宽限期）。
   - **Google Cloud Run / 通用容器：** 捕获 `SIGTERM` / `SIGINT` 关闭连接池，并设置 **5–10 秒**短空闲超时。
4. **与 Neon 自动扩缩容协同：** 突发扩容可能快于自动扩容速度，导致 PgBouncer 排队超过 120 秒触发 `query_wait_timeout`。建议将**最小计算规格设为 1 或 2 CU** 以预留突发余量。
5. **隔舱模式（Bulkhead Pattern，软隔离）：** 为 Web API 与后台任务创建不同 Postgres 角色（如 `web_api_user` 与 `worker_user`），利用 PgBouncer 按角色分池的特性防止后台任务饿死 API。*（注意：两者仍共享底层 `max_connections`，如需硬配额隔离需自建 PgBouncer。）*

---

## 安全连接（SSL/TLS 与通道绑定）

> 来源：[Connect to Neon securely](https://neon.com/docs/connect/connect-securely)（更新于 2026-12-01）

Neon 强制所有连接使用 SSL/TLS 加密（等效于仅配置 `hostssl` 的 `pg_hba.conf`），未加密连接会被直接拒绝：`ERROR: connection is insecure (try using 'sslmode=require')`。

### `sslmode` 安全级别

| `sslmode` | 保护范围 |
| --- | --- |
| `require` | 强制加密；不校验证书链与主机名 |
| `verify-ca` | 强制加密，并校验服务端证书由受信 CA 签发 |
| `verify-full` *（推荐）* | 强制加密、CA 签名校验、主机名匹配、过期与吊销检查（完整防中间人攻击） |

### 通道绑定（`channel_binding=require`）

`channel_binding=require` 启用 **SCRAM-SHA-256-PLUS** 双向认证，将密码认证绑定到当前 TLS 会话，即使仅配合 `sslmode=require` 也能抵御中间人中继攻击。Neon 生成的连接字符串默认同时包含 `sslmode=require&channel_binding=require`。

- **兼容性要求：** 需要 **`libpq` 13+**（可通过 `psql --version` 检查）。部分工具（如 `pgloader`）不支持该参数，另有部分驱动使用不同参数名（JDBC 为 `channelBinding`，Npgsql 为 `Channel Binding=Require`）。
- **降级方案：** 若客户端报未知参数错误，移除 `&channel_binding=require` 并改用 `sslmode=verify-full`（仍保持加密与 SCRAM-SHA-256 认证）。

### 验证连接加密状态

Neon 代理层同时终止直连与池化连接的 SSL/TLS。由于计算节点上的 Postgres 只看到代理到计算节点的内部连接，服务端查询（`SELECT ssl, version FROM pg_stat_ssl WHERE pid = pg_backend_pid();` 与 `SHOW ssl;`）会返回 `f` / `off`。应始终在**客户端侧**验证（例如在 `psql` 中运行 `\conninfo`）：

```text
SSL connection (protocol: TLSv1.3, cipher: TLS_AES_256_GCM_SHA384, compression: off, ALPN: postgresql)
```

### 根证书（CA）与系统证书路径

Neon 使用 Let's Encrypt 签发的 **ISRG Root X1**（`https://letsencrypt.org/certs/isrgrootx1.pem`）。使用 `sslmode=verify-full` 时可通过 `PGSSLROOTCERT`（`psql`/`libpq`）或 `sslrootcert`（如 `psycopg2`）指定系统根证书路径：

```bash
export PGSSLROOTCERT="/etc/ssl/certs/ca-certificates.crt"
```

| 操作系统 | 默认系统根证书路径 |
| --- | --- |
| Debian / Ubuntu / Gentoo | `/etc/ssl/certs/ca-certificates.crt` |
| CentOS / Fedora / RedHat | `/etc/pki/tls/certs/ca-bundle.crt` |
| OpenSUSE | `/etc/ssl/ca-bundle.pem` |
| Alpine Linux | `/etc/ssl/cert.pem` |
| macOS | `/etc/ssl/cert.pem` |
| Android | `/system/etc/security/cacerts` |
| Windows | C#、Java、Go 默认使用 Windows 内置根证书存储；C/PHP 等需指定路径的语言可从 `https://curl.se/docs/caextract.html` 下载 Mozilla CA 证书包 |

---

## 无密码认证

> 来源：[Passwordless auth](https://neon.com/docs/connect/passwordless-connect)（更新于 2026-07-24）

- **推荐方式（`neon psql`）：** Neon CLI 可直接打开指向任意分支、角色与数据库的 `psql` 会话，无需连接字符串也无需本地安装 `psql`，并支持池化连接与 Time Travel：
  ```bash
  neon psql
  ```
- **旧版方式（`psql -h pg.neon.tech`，计划弃用）：** 生成有效期 **2 分钟**的浏览器认证链接以实现本地 `psql` 免密登录。仅连接分支上的首个数据库，使用 `\c <database_name>` 切换数据库会重新触发浏览器认证流程。

---

## 延迟基准测试

> 来源：[Benchmarking latency in Neon's serverless Postgres](https://neon.com/docs/guides/benchmarking-latency)（更新于 2026-11-10）

### 冷查询 vs. 热查询

基准测试时必须将冷查询与热查询分开统计：
- **冷查询（Cold queries）：** 唤醒已挂起的计算节点，会引入**数百毫秒**的启动延迟。Free 套餐在空闲 **5 分钟**后自动挂起；付费套餐可配置或关闭自动挂起以消除冷启动。
- **热查询（Hot queries）：** 在已活跃的计算节点上执行，反映生产环境的常态延迟。

### 测试环境与协议方法论

- **区域就近原则：** 在与 Neon 数据库**相同的云区域**（如 `us-east-1`）内运行测试，避免在 `localhost` 测试；明确区分服务端到数据库与客户端到数据库的延迟。
- **HTTP vs. WebSocket 延迟特征：**
  - **HTTP（`neon()`）：** 单次查询开销极低，擅长无状态查询与并行查询；不支持会话、交互式事务、`NOTIFY` 与 `COPY`。测试时统计包含单次连接开销在内的完整查询耗时。
  - **WebSocket（`Pool`/`Client`）：** 初始握手需要多次往返，建连后同区域单次查询耗时与 HTTP 相近；支持完整 Postgres 特性。测试时应将建连耗时与后续查询耗时分开度量。
- **贴合真实模式：** 长生命周期服务应使用持久连接或连接池进行测试，避免“建连-查询-断开”的失真循环。
- **参考工具：** Neon 开源的 [Latency Benchmarks Dashboard](https://neon.com/demos/regional-latency)（`github.com/neondatabase/latency-benchmarks`）可用于对比各区域 HTTP/WebSocket 与冷/热查询延迟。
