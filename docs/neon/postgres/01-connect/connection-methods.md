---
title: "Connection Methods"
category: "Connect to Postgres"
lang: en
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

# Connection Methods

> Languages: **English** | [简体中文](./connection-methods.zh-CN.md)

Neon speaks the standard PostgreSQL wire protocol over TCP (port `5432`) and also provides specialized HTTP/WebSocket transports (`@neondatabase/serverless`), a driver-free HTTP [Data API](https://neon.com/docs/data-api/overview), an AI-native MCP server, and compatibility with standard Postgres CLI, GUI, and BI clients.

---

## Choosing a Connection Method

> Source: [Connect to Neon](https://neon.com/docs/connect/connect-intro) (updated 2026-11-09) · [Choosing your connection method](https://neon.com/docs/connect/choose-connection) (updated 2026-11-06)

### Decision Matrix by Environment

| Environment | Recommended Driver | Pooling | Transport |
| --- | --- | --- | --- |
| Non-JS/TS backend (Python, Go, Rust, Java, Kotlin, Ruby, PHP, Elixir) | Native Postgres driver | Neon pooled connection | TCP |
| Long-lived JS/TS server (Railway, Render, VPS, Docker) | `pg`, `postgres.js`, or `Bun.SQL` | Client-side or Neon pooling | TCP |
| Vercel (Fluid compute) | `pg` (node-postgres) | `@vercel/functions` | TCP |
| Cloudflare Workers + Hyperdrive | `pg` (node-postgres) | Cloudflare Hyperdrive | TCP |
| Cloudflare Workers (no Hyperdrive) / Netlify Functions / Edge | `@neondatabase/serverless` | N/A (Neon-side) | HTTP / WebSocket |
| Client-side browser (no backend) | `@neon/neon-js` (Data API) | N/A | HTTP (REST + JWT/RLS) |

### Pooled vs. Direct Connections

- **Pooled connections (default):** Route through PgBouncer to support up to **10,000 concurrent client connections**. Identified by the `-pooler` suffix in the hostname.
- **Direct connections:** Bypass PgBouncer and connect directly to Postgres. Limited by `max_connections` (~100 to 4,000 depending on compute size). Use direct connections for operations unsupported by PgBouncer transaction pooling:
  - Schema migrations (Prisma Migrate, Drizzle Kit, `django-admin migrate`)
  - `CREATE INDEX CONCURRENTLY`
  - `LISTEN` / `NOTIFY`
  - Temporary tables or prepared statements persisted across queries

```text
# Pooled
postgresql://user:pass@ep-cool-rain-123456-pooler.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require

# Direct
postgresql://user:pass@ep-cool-rain-123456.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require
```

### Transport Comparison (Serverless & Browser)

- **Serverless driver over HTTP (`neon()`):** Uses `fetch` (~3 round trips vs. ~8 for TCP). Fastest for independent one-shot queries and non-interactive transactions.
- **Serverless driver over WebSockets (`Pool` / `Client`):** Maintains a persistent connection within a single request. Required for interactive transactions, sessions, or `node-postgres` (`pg`) API compatibility.
- **Data API (`@neon/neon-js`):** HTTP REST interface for browsers and edge runtimes; validates JWTs from any auth provider and enforces PostgreSQL Row-Level Security (RLS).

### JS/TS ORM Compatibility

| ORM | Supported Drivers |
| --- | --- |
| Drizzle | `pg`, `postgres.js`, `@neondatabase/serverless` |
| Kysely | `pg`, `postgres.js`, `@neondatabase/serverless` |
| Prisma | `pg`, `@neondatabase/serverless` |
| TypeORM | `pg` |

### Common Pitfalls

- **Double pooling:** Avoid layering a client-side pool on top of a Neon pooled (`-pooler`) connection; if client-side pooling is unavoidable, release connections promptly.
- **`max_connections` vs. `default_pool_size`:** Scaling compute increases `max_connections`, but PgBouncer's per user/database `default_pool_size` can remain the bottleneck (contact Support to raise `default_pool_size`).
- **Serverless WebSocket lifecycle:** In edge runtimes (Cloudflare Workers, Vercel Edge), WebSocket connections cannot outlive a request. Always create, use, and close `Pool`/`Client` inside the same request handler.

---

## Connection Strings & Application Setup

> Source: [Connect from any application](https://neon.com/docs/connect/connect-from-any-app) (updated 2026-09-16)

### Connection String Structure & Port

Neon uses the default PostgreSQL port **`5432`** and requires **SSL/TLS** on all connections. The hostname embeds the compute endpoint ID (`ep-` prefix) and optionally `-pooler`:

```text
postgresql://alex:AbC123dEf@ep-cool-darkness-a1b2c3d4-pooler.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require
             ^    ^         ^                         ^                              ^
       role -|    |         |- compute endpoint ID    |- pooler option               |- database
                  |- password
```

Retrieve connection strings from the Console (**Connect** modal, which defaults to pooled and supports saving to 1Password) or via the Neon CLI:

```bash
neon connection-string [branch-name] --database-name <db> --role-name <role> --pooled
```

The **Neon VS Code Extension** (for VS Code, Cursor, and compatible editors) also auto-detects workspace connection strings, writes to `.env`, browses schemas, manages branches, and auto-configures the Neon MCP Server.

### Environment Configuration & Minimal Snippets

Store credentials in environment variables rather than hardcoding them:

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

### Network Protocol Support & Notes

- **IP versions:** AWS-provisioned Neon projects support both **IPv4 and IPv6**; Azure-provisioned projects support **IPv4**.
- **SNI requirement:** Neon routes connections using TLS Server Name Indication (SNI). Older client libraries (`libpq` / `psql`) without SNI support require a workaround (see [Troubleshooting](./troubleshooting.md)).
- **pgJDBC tools:** Java-based tools using pgJDBC (DBeaver, DataGrip, CLion) often reject embedded `user:password` in JDBC URLs; enter role, password, and database in separate fields.
- **BI workloads:** Connect BI tools (Metabase, Tableau, Power BI) to a **read replica** to isolate long-running analytical queries from primary compute traffic.

---

## Neon Serverless Driver (`@neondatabase/serverless`)

> Source: [Neon serverless driver](https://neon.com/docs/serverless/serverless-driver) (updated 2026-11-18) · [Neon serverless driver configuration](https://neon.com/docs/serverless/serverless-driver-configuration) (updated 2026-10-05)

`@neondatabase/serverless` is a low-latency JS/TS Postgres driver using HTTP or WebSockets (with message pipelining) instead of TCP.

### Installation & Requirements

```bash
npm install @neondatabase/serverless
```

- Requires **Node.js 19+** (bundled TypeScript types included; no `@types/pg` needed).
- **npm only (not JSR):** `@neon/serverless` on JSR is frozen at `1.0.1` and no longer updated. Deno users should install via `deno add npm:@neondatabase/serverless`.
- Load `.env` in plain Node.js with `node --env-file=.env index.js` or `import 'dotenv/config'`.

### HTTP Transport (`neon()`)

Default transport for single queries and non-interactive transactions. **Maximum HTTP request and response size: 64 MB.**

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

### WebSocket Transport (`Pool` / `Client`)

Drop-in `node-postgres` (`pg`) replacement for interactive transactions and sessions:

```javascript
import { Pool, neonConfig } from '@neondatabase/serverless';
// Required only on Node.js <= 21 (Node.js 22+ has built-in WebSocket)
import ws from 'ws';
neonConfig.webSocketConstructor = ws;

const pool = new Pool({ connectionString: process.env.DATABASE_URL });
const { rows } = await pool.query('SELECT * FROM posts WHERE id = $1', [12]);
await pool.end();
```

In edge/serverless handlers (Next.js App Router, Vercel Functions, Cloudflare Workers), instantiate, query, and close `Pool` within the handler using `after(() => pool.end())` (Next.js) or `waitUntil(pool.end())` (`@vercel/functions`).

### Configuration Options

All options are optional; defaults work out of the box.

| Option | Applies To | Default | Description |
| --- | --- | --- | --- |
| `arrayMode` | `neon()`, `sql.query()`, `transaction()` | `false` | Return rows as arrays of values instead of objects |
| `fullResults` | `neon()`, `sql.query()`, `transaction()` | `false` | Return `node-postgres`-style metadata (`rows`, `fields`, `rowCount`, `rowAsArray`, `command`) |
| `fetchOptions` | `neon()`, `sql.query()`, `transaction()` | `{}` | Merged into underlying `fetch` options (e.g., `{ priority: 'high' }` or `{ signal: abortController.signal }` for timeouts) |
| `isolationLevel` | `transaction()` | Postgres default | `ReadUncommitted`, `ReadCommitted`, `RepeatableRead`, or `Serializable` |
| `readOnly` | `transaction()` | `false` | Execute transaction as `READ ONLY` |
| `deferrable` | `transaction()` | `false` | Execute as `DEFERRABLE` (requires `readOnly: true` and `isolationLevel: 'Serializable'`) |
| `disableWarningInBrowsers` | `neon()` / `neonConfig` | `false` | Suppress browser SQL security warning |

**Note on `transaction()` options:** Pass query/fetch/transaction options in the second argument of `sql.transaction(queries, options)`, never on individual queries inside it (the entire transaction executes as one `fetch` request).

#### Discrete & Dynamic Connection Parameters (v1.2.0+)

`neon()`, `sql.query()`, and `transaction()` accept `user`/`username`, `password`, `host`/`hostname`, `port`, `database`, and `connectionString`. Values may be strings (or number for `port`) or **sync/async functions resolved on every query** (ideal for short-lived OIDC tokens):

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

#### JWT Self-Verification with Row-Level Security (RLS)

Set transaction-local JWT claims via `set_config(..., true)` inside `sql.transaction()`. **Important:** Connect with a role that does **not** have `BYPASSRLS` (do not use `neondb_owner`).

```javascript
const [, rows] = await sql.transaction([
  sql`SELECT set_config('request.jwt.claims', ${JSON.stringify(payload)}, true)`,
  sql`SELECT * FROM my_table`,
]);
```

#### Local Development & Retries

- **Local dev:** Postgres does not natively speak Neon's HTTP/WebSocket protocol; run a local Neon proxy container (e.g., `local-neon-http-proxy` via Docker Compose) in front of local Postgres.
- **Transient drops:** Wrap HTTP queries in exponential backoff retry logic (e.g., `async-retry` with `retries: 5, factor: 2, minTimeout: 1000, randomize: true`).

### Common Serverless Driver Errors

| Error | Cause & Fix |
| --- | --- |
| `This function can now be called only as a tagged-template function` | Since v1.0.0, `sql(...)` requires tagged-template syntax `` sql`...` `` or `sql.query('...', [params])`. |
| `Wrong URL scheme or missing user, host or database` / `No database host or connection string was set` | `DATABASE_URL` is `undefined` or malformed. Verify `.env` loading and `postgresql://` scheme. |
| `All attempts to open a WebSocket to connect to the database failed` | Runtime lacks global `WebSocket` (Node.js <= 21). Upgrade to Node.js 22+, set `neonConfig.webSocketConstructor = ws`, or switch to HTTP `neon()`. |
| `WARNING: Running SQL directly from the browser...` | Expected browser safety warning; suppress via `disableWarningInBrowsers: true` only when data is protected (e.g., RLS). |

---

## Neon MCP Server

> Source: [Neon MCP Server overview](https://neon.com/docs/ai/neon-mcp-server) (updated 2026-11-27)

The hosted Neon MCP Server (`https://mcp.neon.tech/mcp`) implements the Model Context Protocol over **Streamable HTTP**, enabling AI assistants to manage Neon projects, branches, and SQL.

### Setup & Authentication

Run the interactive installer (or headless CI mode):

```bash
npx neon@latest mcp
# Headless / CI:
neon mcp -y --agent <agent> --api-key <key>
```

Manual client configuration (OAuth vs. API key):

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
*(Omit `headers` for browser-based OAuth; Neon MCP Server is also an official Claude.ai / Claude Desktop connector.)*

### Access Control URL Parameters

Append query parameters to `https://mcp.neon.tech/mcp` to enforce server-side restrictions (effective even for MCP gateways or programmatic tool-calling agents that bypass client approval prompts):

| Parameter | Behavior |
| --- | --- |
| `?readonly=true` | Restricts to read operations (`READ ONLY` SQL transactions). Disables writes, `run_sql_transaction`, `get_connection_string`, and `call_api`. Hides all secrets. `run_sql` and `explain_sql_statement` retain `destructiveHint: true`. |
| `?projectId=<id>` | Scopes all calls to one project; disables cross-project search and hides `list_projects` / `create_project`. |
| `?category=<name>` | Repeatable filter to expose only needed tool categories (reduces context overhead from 100+ tools). Verify active tools without auth via `curl "https://mcp.neon.tech/api/list-tools?readonly=true&category=querying"`. |
| `?roleName=<role>` | Pins all SQL tools to a specific login-capable Postgres role (must exist on each queried branch; avoids `neon_superuser` roles). Rejects mismatched `role_name` args, disables `get_connection_string`, and hides passwords in role tools. |
| `?secrets=<mode>` | Controls secret redaction (`***redacted***`): `setup` (default: Neon-issued credentials/connection strings), `all` (includes stored Auth OAuth/SMTP secrets), or `none` (hides all secrets and secret-only tools). With API key auth, `X-Neon-Secrets` header can tighten (never loosen) the URL mode. |

### SQL Results & Diagnostics

- **Row limits:** `run_sql` and `run_sql_transaction` return up to **100 rows** per statement by default (`max_rows` up to **10,000**). Failures return Postgres `SQLSTATE`, position, detail, and hint.
- **Database diagnostics (`inspect_database`):** In the `querying` category; runs 15 read-only checks matching `neon inspect db` (table/index sizes, unused indexes, sequential scans, locks, cache hit rate, autovacuum/bloat, replication, and `stalled-queries` running > 30s). Works with `?readonly=true`. Some checks require `pg_stat_statements` or `neon` extensions.

### Available Tool Categories

| Category | Capabilities |
| --- | --- |
| `projects` | List, create, describe, delete, count projects; consumption; organizations |
| `branches` | Create, reset, delete branches; roles, databases, branch credentials |
| `endpoints` | List, create, start, suspend, restart computes |
| `snapshots` | Create, restore, schedule snapshots |
| `schema` | Inspect tables/columns (accepts `schema.table`; defaults to `search_path`/`public`); compare schemas |
| `querying` | Run SQL/transactions, temp-branch migrations, `inspect_database` diagnostics |
| `neon_auth` | Managed Better Auth config, OAuth providers/clients, domains, users (largest tool group) |
| `data_api` | Enable, update, disable Data API |
| `observability` | Function & object storage logs (filters/LogQL), AI Gateway check (currently `aws-us-east-2`, `aws-us-east-1`, `aws-eu-central-1`, `aws-ap-southeast-1`) |
| `docs` | Search/read Neon docs & API reference (`search_api`), `list_incidents`, `send_feedback` (no OAuth needed) |
| `functions` | Manage Neon Functions and triggers (cron, storage) |
| `storage` | Manage buckets, objects, presigned URLs |
| `realtime` | Enable/disable Realtime; get/rotate secret |

- **`list_incidents`** is available on every connection (no credentials required) to check [neonstatus.com](https://neonstatus.com).
- **`call_api`** calls any Neon API route; exposed only on unrestricted write connections (all categories, all projects, no pinned role, `secrets=setup|all`) and blocks `/auth/` paths under default `secrets=setup`.
- For queries spanning many projects/branches, prefer scripting with the Neon Management SDK or `neon api` to avoid bloating agent context.

### Security, IP Allowlist & Legacy Transports

- **Security:** Recommended for **development and testing only** — never connect MCP agents to production or PII data. On OAuth approval, verify the return host / Client ID Metadata Document.
- **Static IP allowlist:** If Neon IP Allow is enabled, allowlist `34.192.103.46` and `23.22.233.166`.
- **Legacy transports:**
  - Local stdio (`@neondatabase/mcp-server-neon`) is **deprecated**. For stdio-only clients, bridge to Streamable HTTP with `npx -y mcp-remote@latest https://mcp.neon.tech/mcp`.
  - HTTP+SSE endpoints (`/sse`, `/message`) are **retired (`410 Gone`)**.
  - Stale OAuth `invalid redirect uri` errors: run `rm -rf ~/.mcp-auth`, restart client, and re-authenticate.

---

## Browser & CLI Clients

### Neon SQL Editor

> Source: [Query with Neon's SQL Editor](https://neon.com/docs/get-started/query-with-neon-sql-editor) (updated 2026-11-29)

Built into the Neon Console (**Postgres database > SQL Editor**) for running SQL against any branch/database without a local client:

- **Execution:** Multi-statement scripts return numbered result tabs. Uppercase identifiers must be double-quoted (e.g., `"Company"`), as unquoted Postgres identifiers fold to lowercase.
- **Saved queries & History:** Queries can be saved per project. History entries are capped at **9 KB**; longer queries still execute but are truncated in history with a `-- QUERY TRUNCATED` header.
- **Explain & Explain (Analyze):** Runs Postgres `EXPLAIN` / `EXPLAIN ANALYZE` with Neon's `PREFETCH` and `FILECACHE` options (showing compute cache hits/misses and prefetch stats). **Warning:** `Explain (Analyze)` executes DML statements (`INSERT`, `UPDATE`, `DELETE`, `MERGE`) and modifies data.
- **Time Travel:** Toggle to query historical data within the branch's history window.
- **Export:** Download results as `CSV`, `JSON`, or `XLSX`, or copy directly as JSON.
- **Meta-commands:** Supports common `psql` informational shortcuts (`\dt`, `\d [table]`, `\l`, `\h [CMD]`, `\?` for the full supported list).
- **AI features:** Schema-aware SQL generation (**Cmd/Ctrl+Shift+M**), **Fix with AI**, and AI-generated history names. Shares **schema only** (no row data) with **Amazon Bedrock** within AWS. Rate-limited to **10 AI requests per 60 seconds**.

### `psql`

> Source: [Connect with psql](https://neon.com/docs/connect/query-with-psql-editor) (updated 2026-10-09)

Native PostgreSQL CLI client connecting over SSL on port `5432`:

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

Supports all standard `psql` meta-commands (`\d`, `\dt`, `\du`, `\dx`, `\l`, `\sf`, `\sv`, etc.). Older `psql` builds lacking SNI support require a workaround (see [Troubleshooting](./troubleshooting.md)).

### `pgcli`

> Source: [Connect with pgcli](https://neon.com/docs/connect/connect-pgcli) (updated 2026-09-16)

Interactive Postgres CLI with syntax highlighting, autocompletion, multi-line editing, Up/Down history, and named queries:

```bash
pgcli "postgresql://alex:AbC123dEf@ep-cool-darkness-123456.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require"
```

```sql
-- Save and execute named queries inside pgcli
\ns simple SELECT * FROM my_table;
\n simple
```

---

## GUI Applications & BI Tools

### GUI Applications & IDEs

> Source: [Connect a GUI application](https://neon.com/docs/connect/connect-postgres-gui) (updated 2026-11-08)

Standard connection parameters: `hostname`, port `5432`, `database`, `role`, `password`, and SSL enabled. For Java/pgJDBC tools (DBeaver, DataGrip, CLion), enter credentials in separate UI fields rather than inside the JDBC URL. For BI tools (Metabase, Tableau, Power BI), connect to a **read replica**.

#### Notable Tool-Specific Requirements & SNI Notes

Most modern Postgres GUIs work out of the box (pgAdmin 4, DataGrip, CLion, Retool, Metabase, DbVisualizer, dbForge, DB Pro, DBX, Appsmith, AskYourDatabase, DBConvert Streams, Draxlr, OrcaQ, SQLPro Studio, VS Code PostgreSQL Extension). Tools with specific requirements:

| Application | Requirement / Note |
| --- | --- |
| **AWS DMS** | SSL mode `require`; SNI workaround D in password field using `$` separator: `endpoint=<endpoint_id>$<password>` |
| **Azure Data Studio** | PostgreSQL extension + SNI workaround D |
| **Beekeeper Studio / DronaHQ / Luna Modeler / Tableau** | Must explicitly enable SSL/TLS (`Require SSL`) |
| **Datagran / Segment** | Require SNI workaround D |
| **DBeaver** | Set **Keep-Alive (seconds)** to `60` under **Connection Settings > Initialization** to prevent scale-to-zero disconnects |
| **Forest Admin** | Database must contain at least one table |
| **Grafana** | Requires `sslmode=verify-full` (SNI workaround C for Go clients) |
| **Google Looker Studio / GCP** | Enable SSL and upload Let's Encrypt root certificate `isrgrootx1.pem` |
| **Postico** | SNI supported since v1.5.21 (older: SNI workaround B). Default keep-alive may prevent compute scale-to-zero |
| **Skyvia** | Set **SSL Mode** to `Require` and **SSL TLS Protocol** to `1.2` |
| **TablePlus** | SNI supported on macOS (build 436+) and Windows (build 202+); no SNI on Linux (use SNI workaround B) |
| **Zoho Analytics** | Select **Other Cloud Services**, **Connect directly using IP address**, and **Use SSL** |

*(For SNI workarounds B, C, and D, see [Troubleshooting](./troubleshooting.md).)*

### Google Looker Studio

> Source: [Connect Looker Studio to Neon](https://neon.com/docs/connect/connect-looker-studio) (updated 2026-10-27)

Connect using Google's built-in **PostgreSQL** data source connector:

1. **Basic fields:** Map hostname (e.g., `ep-...-pooler.<region>.aws.neon.tech`), leave **Port** blank (defaults to `5432`), and enter `Database`, `Username`, and `Password`.
2. **SSL configuration:**
   - Check **Enable SSL**.
   - Leave **Enable client authentication** unchecked.
3. **Server Certificate:** Download Let's Encrypt's ISRG Root X1 certificate (`https://letsencrypt.org/certs/isrgrootx1.pem`) and upload `isrgrootx1.pem` to the **Server Certificate** field before clicking **Authenticate**.
