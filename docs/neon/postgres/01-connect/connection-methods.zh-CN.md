---
title: "连接方式"
category: "Connect to Postgres"
lang: zh-CN
canonical: "./connection-methods.md"
fetched_at: "2026-12-06"
sources:
  - title: "Connect to Neon"
    url: "https://neon.com/docs/connect/connect-intro"
    last_updated: "2026-11-09"
  - title: "Choosing your connection method"
    url: "https://neon.com/docs/connect/choose-connection"
    last_updated: "2026-11-06"
  - title: "Neon MCP Server overview"
    url: "https://neon.com/docs/ai/neon-mcp-server"
    last_updated: "2026-11-27"
  - title: "Connect from any application"
    url: "https://neon.com/docs/connect/connect-from-any-app"
    last_updated: "2026-09-16"
  - title: "Neon serverless driver"
    url: "https://neon.com/docs/serverless/serverless-driver"
    last_updated: "2026-11-18"
  - title: "Neon serverless driver configuration"
    url: "https://neon.com/docs/serverless/serverless-driver-configuration"
    last_updated: "2026-10-05"
  - title: "Query with Neon's SQL Editor"
    url: "https://neon.com/docs/get-started/query-with-neon-sql-editor"
    last_updated: "2026-11-29"
  - title: "Connect with psql"
    url: "https://neon.com/docs/connect/query-with-psql-editor"
    last_updated: "2026-10-09"
  - title: "Connect with pgcli"
    url: "https://neon.com/docs/connect/connect-pgcli"
    last_updated: "2026-09-16"
  - title: "Connect a GUI application"
    url: "https://neon.com/docs/connect/connect-postgres-gui"
    last_updated: "2026-11-08"
  - title: "Connect Looker Studio to Neon"
    url: "https://neon.com/docs/connect/connect-looker-studio"
    last_updated: "2026-10-27"
---

# 连接方式

> 语言：[English](./connection-methods.md) | **简体中文**

Neon 支持基于 TCP（端口 `5432`）的标准 PostgreSQL 线协议，同时提供专用的 HTTP/WebSocket 传输驱动（`@neondatabase/serverless`）、免驱动 HTTP [Data API](https://neon.com/docs/data-api/overview)、AI 原生 MCP Server，并兼容各类标准 Postgres CLI、GUI 和 BI 客户端。

---

## 选择连接方式

> 来源：[Connect to Neon](https://neon.com/docs/connect/connect-intro)（更新于 2026-11-09） · [Choosing your connection method](https://neon.com/docs/connect/choose-connection)（更新于 2026-11-06）

### 按运行环境选择矩阵

| 运行环境 | 推荐驱动 | 连接池 | 传输协议 |
| --- | --- | --- | --- |
| 非 JS/TS 后端（Python、Go、Rust、Java、Kotlin、Ruby、PHP、Elixir） | 原生 Postgres 驱动 | Neon 池化连接 | TCP |
| 长生命周期 JS/TS 服务器（Railway、Render、VPS、Docker） | `pg`、`postgres.js` 或 `Bun.SQL` | 客户端连接池或 Neon 连接池 | TCP |
| Vercel（Fluid compute） | `pg` (node-postgres) | `@vercel/functions` | TCP |
| Cloudflare Workers + Hyperdrive | `pg` (node-postgres) | Cloudflare Hyperdrive | TCP |
| Cloudflare Workers（无 Hyperdrive）/ Netlify Functions / Edge | `@neondatabase/serverless` | 不适用（Neon 侧） | HTTP / WebSocket |
| 浏览器客户端（无后端） | `@neon/neon-js`（Data API） | 不适用 | HTTP（REST + JWT/RLS） |

### 池化连接 vs. 直连

- **池化连接（默认）：** 通过 PgBouncer 路由，最多支持 **10,000 个并发客户端连接**。主机名中包含 `-pooler` 后缀。
- **直连：** 绕过 PgBouncer 直接连接 Postgres，受限于 `max_connections`（根据计算节点规格约为 100 至 4,000）。以下 PgBouncer 事务级池化不支持的操作需使用直连：
  - Schema 迁移（Prisma Migrate、Drizzle Kit、`django-admin migrate`）
  - `CREATE INDEX CONCURRENTLY`
  - `LISTEN` / `NOTIFY`
  - 跨查询持久化的临时表或预处理语句（prepared statements）

```text
# Pooled
postgresql://user:pass@ep-cool-rain-123456-pooler.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require

# Direct
postgresql://user:pass@ep-cool-rain-123456.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require
```

### 传输协议对比（Serverless 与浏览器）

- **Serverless 驱动 HTTP 模式（`neon()`）：** 基于 `fetch`（约 3 次网络往返，TCP 约需 8 次），适合独立的单次查询和非交互式事务。
- **Serverless 驱动 WebSocket 模式（`Pool` / `Client`）：** 在单次请求内维持持久连接，适用于交互式事务、会话状态或需要兼容 `node-postgres`（`pg`）API 的场景。
- **Data API（`@neon/neon-js`）：** 面向浏览器和边缘运行时的 HTTP REST 接口，验证任意认证提供商的 JWT 并强制执行 PostgreSQL 行级安全（RLS）。

### JS/TS ORM 兼容性

| ORM | 支持的驱动 |
| --- | --- |
| Drizzle | `pg`、`postgres.js`、`@neondatabase/serverless` |
| Kysely | `pg`、`postgres.js`、`@neondatabase/serverless` |
| Prisma | `pg`、`@neondatabase/serverless` |
| TypeORM | `pg` |

### 常见陷阱

- **双重池化（Double pooling）：** 使用 Neon 池化（`-pooler`）连接时，应避免在应用侧叠加客户端连接池；若必须使用，需及时将连接归还池中。
- **`max_connections` 与 `default_pool_size`：** 扩容计算节点可提高 `max_connections`，但 PgBouncer 按用户/数据库对设置的 `default_pool_size` 仍可能成为瓶颈（需联系 Neon 支持调整 `default_pool_size`）。
- **Serverless WebSocket 生命周期：** 在边缘运行时（Cloudflare Workers、Vercel Edge）中，WebSocket 连接不能跨请求存活。务必在同一个请求处理函数内创建、使用并关闭 `Pool`/`Client`。

---

## 连接字符串与应用配置

> 来源：[Connect from any application](https://neon.com/docs/connect/connect-from-any-app)（更新于 2026-09-16）

### 连接字符串结构与端口

Neon 使用默认 PostgreSQL 端口 **`5432`**，且所有连接均强制要求 **SSL/TLS**。主机名包含计算端点 ID（`ep-` 前缀）以及可选的 `-pooler` 标识：

```text
postgresql://alex:AbC123dEf@ep-cool-darkness-a1b2c3d4-pooler.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require
             ^    ^         ^                         ^                              ^
       role -|    |         |- compute endpoint ID    |- pooler option               |- database
                  |- password
```

可通过 Neon Console 的 **Connect** 弹窗获取连接字符串（默认提供池化地址，支持一键保存至 1Password），或通过 Neon CLI 获取：

```bash
neon connection-string [branch-name] --database-name <db> --role-name <role> --pooled
```

**Neon VS Code 扩展**（支持 VS Code、Cursor 等兼容编辑器）还支持自动检测工作区连接字符串、写入 `.env`、浏览 Schema、管理分支及自动配置 Neon MCP Server。

### 环境变量配置与最小示例

应通过环境变量注入凭据，切勿硬编码在源码中：

```bash
# Single variable (standard for most frameworks)
DATABASE_URL="postgresql://alex:AbC123dEf@ep-cool-darkness-a1b2c3d4-pooler.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require"

# Discrete libpq variables
PGHOST=ep-cool-darkness-a1b2c3d4-pooler.us-east-2.aws.neon.tech
PGDATABASE=dbname
PGUSER=alex
PGPASSWORD=AbC123dEf
PGPORT=5432
```

```javascript
// Node.js (pg)
import { Pool } from 'pg';
const pool = new Pool({ connectionString: process.env.DATABASE_URL });
const { rows } = await pool.query('SELECT * FROM users WHERE id = $1', [1]);
```

```python
# Python (psycopg2)
import os, psycopg2
conn = psycopg2.connect(os.environ["DATABASE_URL"])
```

### 网络协议支持与注意事项

- **IP 协议版本：** 部署在 AWS 上的 Neon 项目同时支持 **IPv4 与 IPv6**；部署在 Azure 上的项目支持 **IPv4**。
- **SNI 要求：** Neon 依赖 TLS 服务器名称指示（SNI）路由连接。不支持 SNI 的旧版客户端库（如旧版 `libpq`/`psql`）需采用变通方案（见[故障排查](./troubleshooting.zh-CN.md)）。
- **pgJDBC 工具：** 使用 pgJDBC 驱动的 Java 工具（DBeaver、DataGrip、CLion）通常不支持在 JDBC URL 中嵌入 `user:password`，需在 UI 的独立字段中分别填写角色、密码与数据库名。
- **BI 分析负载：** 建议将 BI 工具（Metabase、Tableau、Power BI）连接至**只读副本（read replica）**，避免长查询影响主分支计算性能。

---

## Neon Serverless 驱动（`@neondatabase/serverless`）

> 来源：[Neon serverless driver](https://neon.com/docs/serverless/serverless-driver)（更新于 2026-11-18） · [Neon serverless driver configuration](https://neon.com/docs/serverless/serverless-driver-configuration)（更新于 2026-10-05）

`@neondatabase/serverless` 是面向 JS/TS 的低延迟 Postgres 驱动，通过 HTTP 或 WebSocket（结合消息流水线优化）替代 TCP。

### 安装与运行要求

```bash
npm install @neondatabase/serverless
```

- 需要 **Node.js 19+**（内置 TypeScript 类型，无需安装 `@types/pg`）。
- **仅从 npm 安装（勿用 JSR）：** JSR 上的 `@neon/serverless` 已停留在 `1.0.1` 不再更新。Deno 用户应使用 `deno add npm:@neondatabase/serverless`。
- 在纯 Node.js 脚本中可通过 `node --env-file=.env index.js` 或 `import 'dotenv/config'` 加载 `.env`。

### HTTP 传输（`neon()`）

适用于单次查询与非交互式事务的默认传输方式。**单次 HTTP 请求与响应的最大体积均为 64 MB。**

```javascript
import { neon } from '@neondatabase/serverless';
const sql = neon(process.env.DATABASE_URL);

// Tagged template (SQL-injection safe, composable)
const whereClause = sql`WHERE id = ${1}`;
const rows = await sql`SELECT * FROM posts ${whereClause}`;

// Conventional parameterized query
const paramRows = await sql.query('SELECT * FROM posts WHERE id = $1', [1]);

// Trusted dynamic identifiers only
const dynamicRows = await sql`SELECT * FROM ${sql.unsafe('posts')} WHERE id = ${1}`;

// Non-interactive transaction (single HTTP fetch; array or sync callback)
const [posts, tags] = await sql.transaction(
  [sql`SELECT * FROM posts LIMIT ${10}`, sql`SELECT * FROM tags`],
  { isolationLevel: 'RepeatableRead', readOnly: true }
);
```

### WebSocket 传输（`Pool` / `Client`）

兼容 `node-postgres`（`pg`）API，用于交互式事务与会话：

```javascript
import { Pool, neonConfig } from '@neondatabase/serverless';
// Required only on Node.js <= 21 (Node.js 22+ has built-in WebSocket)
import ws from 'ws';
neonConfig.webSocketConstructor = ws;

const pool = new Pool({ connectionString: process.env.DATABASE_URL });
const { rows } = await pool.query('SELECT * FROM posts WHERE id = $1', [12]);
await pool.end();
```

在边缘/Serverless 处理函数（Next.js App Router、Vercel Functions、Cloudflare Workers）中，必须在请求处理函数内创建、使用并关闭 `Pool`，可配合 `after(() => pool.end())`（Next.js）或 `waitUntil(pool.end())`（`@vercel/functions`）。

### 配置选项

所有选项均为可选，默认配置即可开箱即用。

| 选项 | 适用范围 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `arrayMode` | `neon()`、`sql.query()`、`transaction()` | `false` | 以值数组而非对象数组形式返回行 |
| `fullResults` | `neon()`、`sql.query()`、`transaction()` | `false` | 返回与 `node-postgres` 一致的完整元数据（`rows`、`fields`、`rowCount`、`rowAsArray`、`command`） |
| `fetchOptions` | `neon()`、`sql.query()`、`transaction()` | `{}` | 合并到底层 `fetch` 选项中（如 `{ priority: 'high' }` 或配合 `AbortController` 实现超时） |
| `isolationLevel` | `transaction()` | Postgres 默认 | 可选 `ReadUncommitted`、`ReadCommitted`、`RepeatableRead`、`Serializable` |
| `readOnly` | `transaction()` | `false` | 以 `READ ONLY` 模式执行事务 |
| `deferrable` | `transaction()` | `false` | 以 `DEFERRABLE` 模式执行（需同时设置 `readOnly: true` 与 `isolationLevel: 'Serializable'`） |
| `disableWarningInBrowsers` | `neon()` / `neonConfig` | `false` | 屏蔽浏览器环境执行 SQL 的安全警告 |

**`transaction()` 选项说明：** 查询、fetch 与事务选项必须作为 `sql.transaction(queries, options)` 的第二个参数传入，不能设置在内部单个查询上（整个事务作为单次 `fetch` 发送）。

#### 独立与动态连接参数（v1.2.0+）

`neon()`、`sql.query()` 和 `transaction()` 支持传入 `user`/`username`、`password`、`host`/`hostname`、`port`、`database` 及 `connectionString`。各参数可以是字符串（`port` 为数字），也可以是**每次查询时动态求值的同步/异步函数**（适合短期 OIDC 令牌）：

```javascript
// HTTP with dynamic token
const sql = neon(DATABASE_URL_WITHOUT_PASSWORD, {
  password: async () => await getAccessToken(),
});

// Pool/Client with parseIntoClientConfig (requires @neondatabase/serverless >= 1.2.0)
import { Pool, parseIntoClientConfig } from '@neondatabase/serverless';
const pool = new Pool({
  ...parseIntoClientConfig(process.env.DATABASE_URL),
  password: async () => await getAccessToken(),
});
```

#### 结合行级安全（RLS）的 JWT 自验证

在 `sql.transaction()` 中通过 `set_config(..., true)` 设置事务级 JWT 声明。**重要提示：** 连接角色不得拥有 `BYPASSRLS` 属性（切勿使用 `neondb_owner`）。

```javascript
const [, rows] = await sql.transaction([
  sql`SELECT set_config('request.jwt.claims', ${JSON.stringify(payload)}, true)`,
  sql`SELECT * FROM my_table`,
]);
```

#### 本地开发与瞬时断连重试

- **本地开发：** 原生 Postgres 不支持 Neon 的 HTTP/WebSocket 协议，需在本地 Postgres 前运行本地 Neon 代理容器（如基于 Docker Compose 的 `local-neon-http-proxy`）。
- **瞬时连接中断：** 建议对 HTTP 查询增加指数退避重试逻辑（例如使用 `async-retry`，配置 `retries: 5, factor: 2, minTimeout: 1000, randomize: true`）。

### 常见 Serverless 驱动错误

| 错误信息 | 原因与解决方法 |
| --- | --- |
| `This function can now be called only as a tagged-template function` | 自 v1.0.0 起，`sql(...)` 仅支持标签模板语法 `` sql`...` `` 或 `sql.query('...', [params])`。 |
| `Wrong URL scheme or missing user, host or database` / `No database host or connection string was set` | `DATABASE_URL` 未定义或格式错误。检查 `.env` 加载状态及 `postgresql://` 前缀。 |
| `All attempts to open a WebSocket to connect to the database failed` | 运行时缺少内置 `WebSocket`（Node.js <= 21）。升级至 Node.js 22+、设置 `neonConfig.webSocketConstructor = ws`，或改用 HTTP `neon()`。 |
| `WARNING: Running SQL directly from the browser...` | 浏览器直连 SQL 的安全警告；仅在确认数据受保护（如已启用 RLS）时通过 `disableWarningInBrowsers: true` 关闭。 |

---

## Neon MCP Server

> 来源：[Neon MCP Server overview](https://neon.com/docs/ai/neon-mcp-server)（更新于 2026-11-27）

托管的 Neon MCP Server（`https://mcp.neon.tech/mcp`）基于 **Streamable HTTP** 实现 Model Context Protocol，允许 AI 助手管理 Neon 项目、分支并执行 SQL。

### 安装与认证

运行交互式安装命令（或无头 CI 模式）：

```bash
npx neon@latest mcp
# Headless / CI:
neon mcp -y --agent <agent> --api-key <key>
```

手动客户端配置（OAuth 与 API Key）：

```json
{
  "mcpServers": {
    "Neon": {
      "type": "http",
      "url": "https://mcp.neon.tech/mcp",
      "headers": {
        "Authorization": "Bearer <NEON_API_KEY>"
      }
    }
  }
}
```
*（使用浏览器 OAuth 认证时省略 `headers`；Neon MCP Server 也是 Claude.ai / Claude Desktop 的官方连接器。）*

### 访问控制 URL 参数

在 `https://mcp.neon.tech/mcp` 后追加查询参数可在服务端强制执行权限限制（即使通过 MCP 网关或代码模式调用工具、绕过客户端审批提示时依然生效）：

| 参数 | 行为说明 |
| --- | --- |
| `?readonly=true` | 限制为只读操作（SQL 在 `READ ONLY` 事务中执行）。禁用写操作、`run_sql_transaction`、`get_connection_string` 和 `call_api`，并隐藏所有密钥。`run_sql` 与 `explain_sql_statement` 仍保留 `destructiveHint: true`。 |
| `?projectId=<id>` | 将所有操作限定在单个项目内；禁用跨项目搜索，隐藏 `list_projects` 与 `create_project`。 |
| `?category=<name>` | 可重复传入，按分类过滤暴露的工具（避免 100+ 工具占用上下文）。可免认证查询生效工具：`curl "https://mcp.neon.tech/api/list-tools?readonly=true&category=querying"`。 |
| `?roleName=<role>` | 强制所有 SQL 工具以指定的登录 Postgres 角色执行（该角色须存在于目标分支，勿使用 `neon_superuser` 成员角色）。拒绝其他 `role_name` 参数，禁用 `get_connection_string`，并隐藏角色工具中的密码。 |
| `?secrets=<mode>` | 控制工具结果中的密钥脱敏（`***redacted***`）：`setup`（默认：显示 Neon 签发的凭据/连接字符串）、`all`（额外显示存储的 Auth OAuth/SMTP 密钥）或 `none`（隐藏所有密钥及纯密钥工具）。使用 API Key 认证时，`X-Neon-Secrets` 请求头只能收紧而不能放宽 URL 模式。 |

### SQL 结果限制与数据库诊断

- **行数限制：** `run_sql` 与 `run_sql_transaction` 默认每条语句最多返回 **100 行**（可通过 `max_rows` 调高至 **10,000**）。查询失败时返回 Postgres `SQLSTATE`、位置、详情与提示。
- **数据库诊断（`inspect_database`）：** 属于 `querying` 分类，提供与 `neon inspect db` 相同的 15 项只读检查（表/索引大小、未使用索引、顺序扫描、锁、缓存命中率、autovacuum/膨胀、复制状态，以及运行超过 30 秒的 `stalled-queries`）。兼容 `?readonly=true`，部分检查需要 `pg_stat_statements` 或 `neon` 扩展。

### 可用工具分类

| 分类 | 功能范围 |
| --- | --- |
| `projects` | 列出、创建、描述、删除、统计项目；用量查询；组织列表 |
| `branches` | 创建、重置、删除分支；管理角色、数据库与分支凭据 |
| `endpoints` | 列出、创建、启动、挂起、重启计算节点 |
| `snapshots` | 创建、恢复、定时快照 |
| `schema` | 检查表与列（支持 `schema.table`，默认按 `search_path`/`public` 解析）；比较 Schema |
| `querying` | 执行 SQL/事务、在临时分支应用迁移、`inspect_database` 诊断 |
| `neon_auth` | Managed Better Auth 配置、OAuth 提供商/客户端、受信域名、用户（工具数量最多） |
| `data_api` | 启用、更新、禁用 Data API |
| `observability` | 查询 Functions 与对象存储日志（结构化过滤/LogQL）、AI Gateway 可用性（当前支持 `aws-us-east-2`、`aws-us-east-1`、`aws-eu-central-1`、`aws-ap-southeast-1`） |
| `docs` | 搜索与阅读 Neon 文档和 API 参考（`search_api`）、`list_incidents`、`send_feedback`（无需 OAuth） |
| `functions` | 管理 Neon Functions 与触发器（cron、storage） |
| `storage` | 管理存储桶、对象与预签名 URL |
| `realtime` | 启用/禁用 Realtime，获取/轮换密钥 |

- **`list_incidents`** 在任意连接上均可用（无需凭据），用于查询 [neonstatus.com](https://neonstatus.com) 服务状态。
- **`call_api`** 可调用任意 Neon API 路由，但仅在无限制写入连接（全部分类、全部项目、未固定角色、`secrets=setup|all`）下可用，且在默认 `secrets=setup` 时拒绝 `/auth/` 路径。
- 对于跨多个项目或分支的批量查询，建议使用 Neon Management SDK 或 `neon api` 编写脚本，避免大量响应塞满代理上下文。

### 安全建议、IP 白名单与旧版传输

- **安全原则：** 仅建议用于**开发和测试环境**，切勿将 MCP 代理连接到生产库或 PII 数据。OAuth 授权时务必核对返回主机与 Client ID Metadata Document。
- **静态 IP 白名单：** 若项目启用了 Neon IP Allow，请放行 `34.192.103.46` 与 `23.22.233.166`。
- **旧版传输与排错：**
  - 本地 stdio 包（`@neondatabase/mcp-server-neon`）已**弃用**。仅支持 stdio 的客户端可通过 `npx -y mcp-remote@latest https://mcp.neon.tech/mcp` 桥接至 Streamable HTTP。
  - 旧版 HTTP+SSE 端点（`/sse`、`/message`）已**退役（返回 `410 Gone`）**。
  - 若 OAuth 报 `invalid redirect uri`，执行 `rm -rf ~/.mcp-auth` 清理缓存，重启客户端并重新登录。

---

## 浏览器与命令行客户端

### Neon SQL Editor

> 来源：[Query with Neon's SQL Editor](https://neon.com/docs/get-started/query-with-neon-sql-editor)（更新于 2026-11-29）

内置于 Neon Console（**Postgres database > SQL Editor**），无需本地客户端即可针对任意分支/数据库执行 SQL：

- **查询执行：** 一次运行多条语句会按执行顺序分标签页展示结果。包含大写字母的标识符必须用双引号括起（如 `"Company"`），未加引号的标识符会被 Postgres 转为小写。
- **保存查询与历史记录：** 支持按项目保存查询。历史记录单条上限为 **9 KB**；更长的查询仍可正常执行，但存入历史时会被截断并添加 `-- QUERY TRUNCATED` 注释。
- **Explain 与 Explain (Analyze)：** 执行 Postgres `EXPLAIN` / `EXPLAIN ANALYZE` 并默认附带 Neon 的 `PREFETCH` 与 `FILECACHE` 选项（展示计算缓存命中/未命中与预取统计）。**警告：** `Explain (Analyze)` 会实际执行 `INSERT`、`UPDATE`、`DELETE`、`MERGE` 并修改数据。
- **Time Travel：** 切换时间点以查询历史窗口（history window）内的历史数据。
- **结果导出：** 支持导出为 `CSV`、`JSON`、`XLSX` 或直接复制 JSON 到剪贴板。
- **元命令（Meta-commands）：** 支持常用 `psql` 信息查询快捷命令（`\dt`、`\d [table]`、`\l`、`\h [CMD]`，使用 `\?` 查看完整支持列表）。
- **AI 功能：** 感知 Schema 的自然语言转 SQL（**Cmd/Ctrl+Shift+M**）、**Fix with AI** 报错修复、历史查询自动命名。仅向 AWS 内的 **Amazon Bedrock** 发送 **Schema 元数据**（不共享实际行数据），速率限制为 **每 60 秒最多 10 次 AI 请求**。

### `psql`

> 来源：[Connect with psql](https://neon.com/docs/connect/query-with-psql-editor)（更新于 2026-10-09）

原生 PostgreSQL 命令行客户端，通过 SSL 连接端口 `5432`：

```bash
# Install
brew install libpq                                  # macOS (add /opt/homebrew/opt/libpq/bin or /usr/local/opt/libpq/bin to PATH)
sudo apt update && sudo apt install postgresql-client  # Debian/Ubuntu

# Connect directly
psql "postgresql://[user]:[password]@[neon_hostname][:5432]/[dbname]?sslmode=require&channel_binding=require"

# Via Neon CLI (no connection string needed; `neon psql` requires no local psql install)
neon psql
neon connection-string --psql -- -c "SELECT version()"
```

支持全部标准 `psql` 元命令（`\d`、`\dt`、`\du`、`\dx`、`\l`、`\sf`、`\sv` 等）。不支持 SNI 的旧版 `psql` 需参考[故障排查](./troubleshooting.zh-CN.md)中的变通方案。

### `pgcli`

> 来源：[Connect with pgcli](https://neon.com/docs/connect/connect-pgcli)（更新于 2026-09-16）

交互式 Postgres 命令行客户端，提供语法高亮、自动补全、多行编辑、上下键历史记录与命名查询：

```bash
pgcli "postgresql://alex:AbC123dEf@ep-cool-darkness-123456.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require"
```

```sql
-- Save and execute named queries inside pgcli
\ns simple SELECT * FROM my_table;
\n simple
```

---

## GUI 应用与 BI 工具

### GUI 应用与 IDE

> 来源：[Connect a GUI application](https://neon.com/docs/connect/connect-postgres-gui)（更新于 2026-11-08）

通用连接参数为 `hostname`、端口 `5432`、`database`、`role`、`password` 及开启 SSL。基于 pgJDBC 的 Java 工具（DBeaver、DataGrip、CLion）需在独立字段中填写凭据而非写入 JDBC URL。BI 工具（Metabase、Tableau、Power BI）建议连接**只读副本（read replica）**。

#### 特定工具配置与 SNI 说明

多数现代 Postgres GUI 开箱即用（pgAdmin 4、DataGrip、CLion、Retool、Metabase、DbVisualizer、dbForge、DB Pro、DBX、Appsmith、AskYourDatabase、DBConvert Streams、Draxlr、OrcaQ、SQLPro Studio、VS Code PostgreSQL 扩展）。需特别配置的工具如下：

| 应用 | 配置要求与说明 |
| --- | --- |
| **AWS DMS** | SSL 模式设为 `require`；密码字段使用 SNI 方案 D 并以 `$` 分隔：`endpoint=<endpoint_id>$<password>` |
| **Azure Data Studio** | 需安装 PostgreSQL 扩展并应用 SNI 方案 D |
| **Beekeeper Studio / DronaHQ / Luna Modeler / Tableau** | 必须显式启用 SSL/TLS（`Require SSL`） |
| **Datagran / Segment** | 需使用 SNI 方案 D |
| **DBeaver** | 在 **Connection Settings > Initialization** 中将 **Keep-Alive (seconds)** 设为 `60`，防止 scale-to-zero 中断空闲连接 |
| **Forest Admin** | 数据库中至少需包含一张表 |
| **Grafana** | 需设置 `sslmode=verify-full`（Go 客户端 SNI 方案 C） |
| **Google Looker Studio / GCP** | 启用 SSL 并上传 Let's Encrypt 根证书 `isrgrootx1.pem` |
| **Postico** | v1.5.21+ 支持 SNI（旧版用 SNI 方案 B）。其默认保活机制可能阻止计算节点缩容至零 |
| **Skyvia** | 将 **SSL Mode** 设为 `Require`，**SSL TLS Protocol** 设为 `1.2` |
| **TablePlus** | macOS（build 436+）与 Windows（build 202+）支持 SNI；Linux 暂不支持（使用 SNI 方案 B） |
| **Zoho Analytics** | 选择 **Other Cloud Services**、**Connect directly using IP address** 与 **Use SSL** |

*（SNI 变通方案 B、C、D 详见[故障排查](./troubleshooting.zh-CN.md)。）*

### Google Looker Studio

> 来源：[Connect Looker Studio to Neon](https://neon.com/docs/connect/connect-looker-studio)（更新于 2026-10-27）

通过 Google 内置的 **PostgreSQL** 数据源连接器接入：

1. **基础字段：** 填入主机名（如 `ep-...-pooler.<region>.aws.neon.tech`），**Port** 留空（默认 `5432`），依次填入 `Database`、`Username` 与 `Password`。
2. **SSL 配置：**
   - 勾选 **Enable SSL**。
   - 保持 **Enable client authentication** 未勾选。
3. **服务器证书：** 从 `https://letsencrypt.org/certs/isrgrootx1.pem` 下载 Let's Encrypt 的 ISRG Root X1 证书，在 **Server Certificate** 处上传 `isrgrootx1.pem` 后点击 **Authenticate**。
