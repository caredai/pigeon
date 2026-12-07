---
title: "Connection Pooling, Security & Latency"
category: "Connect to Postgres"
lang: en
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

# Connection Pooling, Security & Latency

> Languages: **English** | [简体中文](./pooling-and-security.zh-CN.md)

This reference covers Neon's managed PgBouncer connection pooling, serverless pool sizing and container-suspension safeguards, mandatory SSL/TLS and channel binding, passwordless CLI authentication, and latency benchmarking methodology.

---

## Connection Pooling (PgBouncer)

> Source: [Connection pooling](https://neon.com/docs/connect/connection-pooling) (updated 2026-11-26)

Neon provides managed connection pooling via **PgBouncer in transaction mode (`pool_mode=transaction`)**, multiplexing up to **10,000 concurrent client connections** onto a smaller set of Postgres backend sessions.

- **Enable pooling:** Append `-pooler` to the compute endpoint ID in the hostname. The pooled endpoint is always active; the Console **Connection pooling** toggle only switches the displayed connection string.
- **Per-user, per-database pools:** PgBouncer maintains an independent pool for each `(role, database)` pair, each capped at `default_pool_size` (90% of `max_connections`), while all pools share the compute's overall `max_connections` budget.

```text
# Pooled (default for application traffic)
postgresql://user1:AbC123dEf@ep-cool-darkness-123456-pooler.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require

# Direct (session-dependent / admin workloads)
postgresql://user1:AbC123dEf@ep-cool-darkness-123456.us-east-2.aws.neon.tech/dbname?sslmode=require&channel_binding=require
```

### Pooled vs. Direct Workloads

- **Use pooled connections for:** Web/serverless apps, connection-per-request workloads, and high-churn short-lived connections.
- **Use direct connections for:** Schema migrations, `pg_dump` / `pg_restore`, logical replication, `LISTEN` / `NOTIFY`, session-level advisory locks, `SET` / temporary tables / persistent prepared statements, `CREATE INDEX CONCURRENTLY`, and long-running analytics queries.

### Transaction Mode Limitations & `SET` Carryover

In `pool_mode=transaction`, backend connections return to the pool after each transaction without resetting session state.

**Unsupported on pooled connections:**
- `SET` / `RESET` (session variables)
- `LISTEN` / `NOTIFY`
- `WITH HOLD CURSOR`
- SQL-level `PREPARE` / `DEALLOCATE`
- Temporary tables with `PRESERVE` / `DELETE ROWS`
- `LOAD`
- Session-level advisory locks

**`SET` / `search_path` hazard:** PgBouncer tracks and restores only 7 client parameters (`client_encoding`, `DateStyle`, `TimeZone`, `standard_conforming_strings`, `application_name`, `IntervalStyle`, `default_transaction_read_only`). Other settings—including `search_path`, `statement_timeout`, and `synchronous_commit`—leak to other clients sharing the same `(role, database)` pool. Mitigate via:
1. `SET LOCAL` inside a transaction (`BEGIN; SET LOCAL search_path TO myschema, public; ... COMMIT;`)
2. Explicit schema qualification (`SELECT * FROM myschema.mytable`)
3. Role-level defaults (`ALTER ROLE user1 SET search_path TO myschema, public;` — applies to new server connections)
4. Direct connection (required for tools like `pg_dump` that rely on `SET`)

**Protocol-level prepared statements:** Supported (PgBouncer 1.22.0+, up to `max_prepared_statements=1000` per connection). Use driver-level prepared statements (e.g., named queries in `pg` or `prepare=True` in `psycopg 3`) instead of SQL `PREPARE`.

### Compute Connection Limits & PgBouncer Settings

Seven connections are reserved for the Neon superuser (e.g., on 0.25 CU, 105 of 112 direct connections are available to applications). Above 9 CU, `max_connections` is capped at **4,000**.

| Compute Size (CU) | RAM | `max_connections` | `default_pool_size` (90%) |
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
| 9 – 56 | 36 – 224 GB | 4000 (capped) | 3600 |

**Managed PgBouncer configuration** (not user-editable; contact Support to adjust `default_pool_size`):

```ini
[pgbouncer]
pool_mode=transaction
max_client_conn=10000
default_pool_size=0.9 * max_connections
max_prepared_statements=1000
query_wait_timeout=120
```

| Limit | Value | Failure Mode When Exceeded |
| --- | --- | --- |
| `max_client_conn` | 10,000 | Immediate error: `no more connections allowed (max_client_conn)` |
| `default_pool_size` | 90% of `max_connections` | Queries queue in PgBouncer, then fail after 120s (`query_wait_timeout`) |
| `max_connections` | 112 – 4,000 (by CU) | Direct connections fail: `FATAL: remaining connection slots are reserved` |

### Inspection, Resilience & Monitoring

```sql
SHOW max_connections;

SELECT usename, count(*)
FROM pg_stat_activity
WHERE datname = '<database_name>'
GROUP BY usename;
```

- **Resilience across compute restarts:** Configure health checks (`pool_pre_ping` in SQLAlchemy, validation queries in HikariCP), connection lifecycle limits (`maxLifetime`, `idleTimeoutMillis`), and exponential backoff retries.
- **Monitoring:** Track **Pooler client connections** (active/idle/waiting) and **Pooler server connections** (active/idle vs. `default_pool_size`) in the Neon Console Monitoring page, or export PgBouncer metrics via OpenTelemetry / Datadog.

---

## Serverless Connection Pooling

> Source: [Using Neon from highly elastic serverless platforms](https://neon.com/docs/guides/serverless-connection-pooling) (updated 2026-10-29)

Highly elastic runtimes (AWS Fargate, Google Cloud Run, Modal, Vercel, AWS Lambda) scale from zero to hundreds of instances in seconds. Establishing a raw Postgres TCP connection (TCP handshake + TLS + auth + backend process fork) adds **50–100 ms**, while naive pooling causes connection storms.

### Concurrency Model & Driver Strategy

- **Single-request isolation (e.g., AWS Lambda):** Each concurrent request spawns an isolated instance. Standard client pools (5–10 connections/instance) create spikes and "zombie" connections when frozen. Prefer the HTTP serverless driver (`@neondatabase/serverless`, ~3 round trips vs. ~8 for TCP).
- **Multi-request concurrency (Cloud Run, Fargate, Vercel Fluid Compute, Modal):** One container handles multiple concurrent requests in shared memory. Initialize a global client-side TCP pool at container startup with a **small max pool size (`1–2` per container)** pointed at Neon's `-pooler` endpoint.

### Container Suspension Leak Blind Spot & Capacity Math

When a serverless platform suspends an idle container, CPU execution pauses and client-side cleanup timers (`idleTimeoutMillis`, Python pool cleaners) **stop firing**, leaving physical TCP sockets open on Neon/PgBouncer ("phantom" connections).

Peak attempted connections follow $\text{Total Connections} = C \times P$ ($C$ = concurrent containers, $P$ = local pool size):

| Compute Model | Concurrent Containers ($C$) | Local Pool Size ($P$) | Total Pool Clients | Risk |
| --- | --- | --- | --- | --- |
| Monolithic Server | 5 | 20 | 100 | Static, predictable |
| Unconfigured Serverless | 300 | 10 | **3,000** | Exhausts `max_connections` / PgBouncer |
| Optimized Serverless | 300 | 1 | **300** | Matches live concurrency |

### Production Best Practices

1. **Always use `-pooler` for app traffic (`DATABASE_URL`)** and reserve direct (`DIRECT_URL`) for migrations / `pg_dump`.
2. **Initialize pools globally** (outside request handlers) with **`max: 1` or `max: 2`**.
3. **Clean up before suspension/termination:**
   - **Vercel Fluid Compute:** Wrap `pg.Pool` with `attachDatabasePool(pool)` from `@vercel/functions` and set `idleTimeoutMillis: 5000`.
   - **Modal:** Open `ConnectionPool` in `@modal.enter()`, match `max_size` to `@modal.concurrent(max_inputs=...)`, and close in `@modal.exit()` (30s grace period).
   - **Google Cloud Run / generic containers:** Close pool on `SIGTERM` / `SIGINT` and set a short **5–10s idle timeout**.
4. **Coordinate with Neon autoscaling:** Sudden bursts can outpace autoscaling and trigger `query_wait_timeout` (120s). Set **minimum compute size to 1 or 2 CU** for burst headroom.
5. **Bulkhead Pattern (soft workload isolation):** Create distinct Postgres roles (e.g., `web_api_user` vs. `worker_user`) so PgBouncer assigns separate per-role pools, preventing background workers from starving API pools. *(Note: both pools still share the compute's `max_connections`; hard per-role caps require self-hosted PgBouncer.)*

---

## Securing Connections (SSL/TLS & Channel Binding)

> Source: [Connect to Neon securely](https://neon.com/docs/connect/connect-securely) (updated 2026-12-01)

Neon enforces SSL/TLS encryption on all connections (equivalent to `hostssl`-only `pg_hba.conf`) and rejects plaintext attempts with `ERROR: connection is insecure (try using 'sslmode=require')`.

### `sslmode` Levels

| `sslmode` | Protection |
| --- | --- |
| `require` | Enforces encryption; does not verify CA chain or hostname |
| `verify-ca` | Enforces encryption and verifies server certificate is signed by a trusted CA |
| `verify-full` *(recommended)* | Enforces encryption, CA signature verification, hostname matching, expiration, and revocation checks (full MITM protection) |

### Channel Binding (`channel_binding=require`)

`channel_binding=require` enforces **SCRAM-SHA-256-PLUS** mutual authentication, binding password auth to the specific TLS session to prevent MITM relay even under `sslmode=require`. Neon connection strings include both `sslmode=require&channel_binding=require` by default.

- **Compatibility:** Requires **`libpq` 13+** (check `psql --version`). Some tools (e.g., `pgloader`) do not support it, and some drivers use different names (JDBC: `channelBinding`; Npgsql: `Channel Binding=Require`).
- **Fallback:** If a client rejects `channel_binding`, remove `&channel_binding=require` and use `sslmode=verify-full` instead (still encrypted and authenticated via SCRAM-SHA-256).

### Verifying Encryption

Neon's proxy terminates SSL/TLS for both direct and pooled connections. Because Postgres only sees the internal proxy-to-compute hop, server-side queries (`SELECT ssl, version FROM pg_stat_ssl WHERE pid = pg_backend_pid();` and `SHOW ssl;`) report `f` / `off`. Verify encryption **client-side** instead (e.g., `\conninfo` in `psql`):

```text
SSL connection (protocol: TLSv1.3, cipher: TLS_AES_256_GCM_SHA384, compression: off, ALPN: postgresql)
```

### Root CA Certificate & OS Root Stores

Neon uses Let's Encrypt's **ISRG Root X1** (`https://letsencrypt.org/certs/isrgrootx1.pem`). Configure `PGSSLROOTCERT` (for `psql`/`libpq`) or `sslrootcert` (e.g., `psycopg2`) when using `sslmode=verify-full`:

```bash
export PGSSLROOTCERT="/etc/ssl/certs/ca-certificates.crt"
```

| Operating System | Default Root CA Store Path |
| --- | --- |
| Debian / Ubuntu / Gentoo | `/etc/ssl/certs/ca-certificates.crt` |
| CentOS / Fedora / RedHat | `/etc/pki/tls/certs/ca-bundle.crt` |
| OpenSUSE | `/etc/ssl/ca-bundle.pem` |
| Alpine Linux | `/etc/ssl/cert.pem` |
| macOS | `/etc/ssl/cert.pem` |
| Android | `/system/etc/security/cacerts` |
| Windows | Uses Windows internal root store (C#, Java, Go); for C/PHP download Mozilla CA bundle from `https://curl.se/docs/caextract.html` |

---

## Passwordless Authentication

> Source: [Passwordless auth](https://neon.com/docs/connect/passwordless-connect) (updated 2026-07-24)

- **Recommended (`neon psql`):** The Neon CLI opens an interactive `psql` session against any branch, role, and database without a connection string or a local `psql` installation, and supports pooled connections and Time Travel:
  ```bash
  neon psql
  ```
- **Legacy (`psql -h pg.neon.tech`, planned for deprecation):** Generates a browser authentication link (expires in **2 minutes**) to connect a local `psql` client without entering a password. Connects only to the first database on the branch; running `\c <database_name>` restarts the browser authentication flow.

---

## Benchmarking Latency

> Source: [Benchmarking latency in Neon's serverless Postgres](https://neon.com/docs/guides/benchmarking-latency) (updated 2026-11-10)

### Cold vs. Hot Queries

Always measure cold and hot queries separately:
- **Cold queries:** Trigger activation of a suspended compute, adding **several hundred milliseconds** of startup latency. Free plan computes auto-suspend after **5 minutes** of inactivity; paid plans can configure or disable auto-suspend to eliminate cold starts.
- **Hot queries:** Execute on an already-active compute, representing steady-state production latency.

### Environment & Protocol Methodology

- **Geographic proximity:** Benchmark from a server in the **same cloud region** as your Neon database (e.g., `us-east-1`), not from `localhost`. Separate server-to-database vs. client-to-database tests.
- **HTTP vs. WebSocket profiles:**
  - **HTTP (`neon()`):** Minimal per-query overhead; excels at stateless and parallel queries. Does not support sessions, interactive transactions, `NOTIFY`, or `COPY`. Measure total per-query execution time.
  - **WebSocket (`Pool`/`Client`):** Higher initial handshake (multiple round trips), then per-query latency comparable to HTTP in the same region. Supports full Postgres features. Measure connection establishment and post-connect query execution separately.
- **Realistic simulation:** Test persistent/pooled connections for long-lived servers rather than connect-query-disconnect loops.
- **Reference tool:** Neon's open-source [Latency Benchmarks Dashboard](https://neon.com/demos/regional-latency) (`github.com/neondatabase/latency-benchmarks`) compares HTTP vs. WebSocket and cold vs. hot latencies across regions.
