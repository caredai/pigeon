---
title: "Troubleshooting Connection Errors, Latency & Timeouts"
category: "Connect to Postgres"
lang: en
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

# Troubleshooting Connection Errors, Latency & Timeouts

> Languages: **English** | [简体中文](./troubleshooting.zh-CN.md)

Before debugging individual errors, check [neonstatus.com](https://neonstatus.com/) or run `neon incidents` to rule out ongoing platform incidents.

---

## SNI & Endpoint Routing Errors

> Source: [Connection errors](https://neon.com/docs/connect/connection-errors) (updated 2026-12-04)

### `ERROR: Endpoint ID is not specified`

Neon routes incoming connections using the compute endpoint ID (first hostname segment, e.g., `ep-cool-darkness-123456`) transmitted via TLS **Server Name Indication (SNI)**, because the Postgres wire protocol does not carry hostnames.

- **Primary fix:** Upgrade your Postgres client library (`libpq` >= **14**, released September 2021; check via `pg_config --version` on Linux/macOS or `libpq.dll` properties on Windows).
- **Workarounds** when upgrading is not possible:

| Workaround | Syntax / Configuration | Notes |
| --- | --- | --- |
| **A. URL `options` parameter** | `...?options=endpoint%3D<endpoint_id>` | `%3D` is URL-encoded `=`. Legacy `project` option is deprecated but still supported. |
| **B. `libpq` key=value in DB field** | `dbname=neondb options=endpoint=<endpoint_id>` | Works in `libpq`-based GUIs where the library cannot be upgraded. |
| **C. Go clients (`pgx`, `lib/pq`, `go-pg`)** | `sslmode=verify-full` | Causes Go's TLS stack to send SNI. |
| **D. Password field encoding** | `endpoint=<endpoint_id>;<password>` or `endpoint=<endpoint_id>$<password>` | Use `$` when `;` is disallowed (e.g., AWS DMS). Downgrades auth from `scram-sha-256` to `password` over TLS—always pair with `sslmode=verify-full` or channel binding. Planned for deprecation. |

### Tested Driver SNI Support

| Driver | Language | SNI | Notes |
| --- | --- | --- | --- |
| `npgsql` | C# | Yes | — |
| `Postgrex` | Elixir | Yes | Requires `ssl_opts` with `server_name_indication` |
| `github.com/lib/pq` | Go | Yes | Deprecated; use `pgx` instead |
| `pgx` | Go | Yes | Recommended; SNI in `v5.0.0-beta.3+` |
| `go-pg` | Go | Yes | Requires `sslmode=verify-full` |
| `JDBC` | Java | Yes | — |
| `node-postgres` (`pg`) | JS/TS | Yes | Requires `ssl: { sslmode: 'require' }` |
| `postgres.js` | JS/TS | Yes | Requires `ssl: 'require'` |
| `asyncpg` | Python | Yes | — |
| `pg8000` | Python | Yes | Requires `scramp >= 1.4.3` (bundled in `pg8000 >= 1.29.3`) |
| `PostgresClientKit` | Swift | No | Use SNI workaround |
| `PostgresNIO` | Swift | Yes | — |
| `postgresql-client` | TypeScript | Yes | — |

---

## Named Connection Errors Reference

> Source: [Connection errors](https://neon.com/docs/connect/connection-errors) (updated 2026-12-04)

| Error Message | Root Cause | Resolution |
| --- | --- | --- |
| `password authentication failed for user` / `connection is insecure` | Incorrect credentials, missing SSL (`sslmode=require`), or client lacks SNI support. | Verify user, password, hostname, port `5432`, and database from the Console; enforce SSL; apply an SNI workaround if needed. |
| `Couldn't connect to compute node` | Neon proxy failed to reach compute, often during rapid retries while waking from scale to zero. | Check status page, wait briefly for cold start (a few hundred ms), test with `psql`, and implement retry backoff. |
| `P1001: Can't reach database server` (Prisma) | Prisma query engine timed out while an idle compute was activating. | Increase `connectionTimeoutMillis` in `PrismaNeon` (or Prisma pool timeout) and add retry handling. |
| `Error undefined: Database error` / `prepared statement "s0" already exists` | Running Prisma Migrate (`prisma migrate dev`) against a `-pooler` (PgBouncer) endpoint. | Configure a **direct** (unpooled) connection string for migrations. |
| `Terminating connection due to administrator command` | Idle connection was closed when compute auto-suspended (default: **5 minutes**). | Reconnect or use a pool with health checks; on paid plans, adjust or disable scale to zero (cannot be disabled on Free plan). |
| `unsupported startup parameter` / `...in options` | Pooled connection received startup options PgBouncer does not track (PgBouncer only allows `client_encoding`, `datestyle`, `timezone`, `standard_conforming_strings`, `application_name`). | Remove the unsupported startup parameter or switch to a direct (unpooled) connection string. |
| `You have exceeded the limit of concurrently active endpoints` (`active endpoints limit exceeded`) | Plan's concurrent active compute cap reached. | Suspend other active computes or request a limit increase (available on Scale plan). |
| `Remaining connection slots are reserved for roles with the SUPERUSER attribute` | Postgres `max_connections` exhausted. | Terminate idle/long-running sessions, switch to `-pooler`, increase compute size, or contact Support to raise `default_pool_size`. |
| `Relation not found` | `SET search_path` executed over a pooled (transaction-mode) connection did not persist to subsequent transactions. | Use `SET LOCAL search_path`, explicit `schema.table`, `ALTER ROLE ... SET search_path`, or a direct connection. |
| `cannot execute ... in a read-only transaction (SQLSTATE 25006)` | (1) Connected to a **read replica** (`SELECT pg_is_in_recovery();` returns `t`), (2) session/tx set read-only (`SHOW default_transaction_read_only;`), or (3) pooled backend inherited `default_transaction_read_only = on` from another client. | Route writes to the primary read/write compute; replace session-level read-only `SET` with `BEGIN TRANSACTION READ ONLY` or `RESET default_transaction_read_only` / `DISCARD ALL`; run admin tasks on a direct connection. |
| `Postgrex: DBConnection ConnectionError ssl send: closed` | Elixir Postgrex `:idle_interval` defaults to `1000ms`, pinging idle connections and conflicting with scale to zero. | Increase `:idle_interval` in Repo config (e.g., `idle_interval: :timer.hours(24)`). |
| `query_wait_timeout SSL connection has been closed unexpectedly` | Query queued in PgBouncer longer than the **120-second** `query_wait_timeout`. | Optimize slow/batch `INSERT`/`UPDATE` queries and raise minimum compute size to increase `default_pool_size`. |
| `The request could not be authorized due to an internal error` | Neon Console session mismatch after signing into a different Neon account in another browser window. | Sign in with the Neon account that has access to the project. |
| `Terminating connection due to idle-in-transaction timeout` | Open transaction sat idle longer than `idle_in_transaction_session_timeout` (default: **`5min` / 300,000 ms**). | Keep transactions short; if temporarily needed, adjust via `SET` / `ALTER DATABASE` / `ALTER ROLE ... SET idle_in_transaction_session_timeout = <val or 0>` (caution: long idle transactions block vacuum and cause bloat). |

### Console Tables Page & DNS Resolution Failures

**`The browser couldn't reach the database` (Console Tables page)** — check causes in order:
1. **Compute cold start:** Wait 1–2 seconds and click **Retry** (verify `Idle`/`Active` state on **Branches** page).
2. **Browser extensions:** Ad-blockers/privacy tools (uBlock Origin, Privacy Badger) or corporate proxies blocking `*.neon.tech` (test in incognito or check DevTools Network tab).
3. **IP Allow (Scale plan):** The Tables page connects from your browser's IP; add it under **Settings > Networking** or enable **Restrict IP access to protected branches only**.
4. **DNS resolution failure:** Verify with `nslookup`:

```bash
# Test default resolver (failure often returns REFUSED)
nslookup ep-cool-darkness-a1b2c3d4.ap-southeast-1.aws.neon.tech

# Compare against public DNS
nslookup ep-cool-darkness-a1b2c3d4.ap-southeast-1.aws.neon.tech 8.8.8.8
```

If public DNS succeeds, switch OS/router/mobile DNS to Google (`8.8.8.8`, `8.8.4.4`) or Cloudflare (`1.1.1.1`, `1.0.0.1`), disable interfering OS-level HTTP/HTTPS web proxies (`http_proxy`/`https_proxy`), or connect via VPN.

---

## Connection Latency & Timeouts

> Source: [Connection latency and timeouts](https://neon.com/docs/connect/connection-latency) (updated 2026-11-20)

Neon computes automatically scale to zero after **300 seconds (5 minutes)** of inactivity by default. Waking an **Idle** compute to **Active** (cold start) adds **a few hundred milliseconds** (excluding network RTT and external service startup). Computes can also be managed programmatically via Neon's Start/Suspend Endpoint APIs.

### 1. Tune or Disable Scale to Zero

- **Paid plans:** Disable scale to zero entirely for zero cold starts, or adjust `suspend_timeout_seconds` up to **7 days** (or down to **1 minute** on the Scale plan) and combine with Autoscaling:

```bash
curl --request PATCH \
  --url https://console.neon.tech/api/v2/projects/{project_id}/endpoints/{endpoint_id} \
  --header "authorization: Bearer $NEON_API_KEY" \
  --header 'content-type: application/json' \
  --data '{"endpoint": {"suspend_timeout_seconds": 300}}'
```

- **Important:** Computes that never suspend do not automatically pick up Neon's weekly compute image updates—schedule a manual weekly restart.

### 2. Regional Co-Location & Caching

- Deploy your application and Neon project in the **same cloud region** to minimize network RTT.
- Use application-level caching (e.g., Redis) for frequently read data to reduce database round trips.

### 3. Configure Client Connection Timeouts

Give clients enough time to absorb cold starts:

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

### 4. Retry with Exponential Backoff & Jitter

Wrap connection attempts in retry logic with exponential backoff and randomization (jitter, e.g., `node-retry` with `retries: 5, minTimeout: 4000, randomize: true`) to prevent thundering herds during cold starts or transient drops.

### 5. Reduce TLS Handshake Latency with `sslnegotiation=direct`

PostgreSQL 17 clients support `sslnegotiation=direct`, eliminating an extra SSL negotiation round trip. Neon's proxy supports `sslnegotiation=direct` **regardless of your underlying Postgres version**—only the client needs to be PostgreSQL 17+:

```text
postgresql://[user]:[password]@[neon_hostname]/[dbname]?sslmode=verify-full&sslnegotiation=direct
```
