---
title: "Third-Party Monitoring Integrations (Datadog, Grafana Cloud, OTel, pgAdmin, PgHero)"
category: "Monitoring & Observability"
lang: en
canonical: "./third-party-integrations.md"
fetched_at: "2026-12-06"
sources:
  - title: "Datadog integration"
    url: "https://neon.com/docs/guides/datadog"
    last_updated: "2026-11-06"
  - title: "Grafana Cloud integration"
    url: "https://neon.com/docs/guides/grafana-cloud"
    last_updated: "2026-11-13"
  - title: "OpenTelemetry"
    url: "https://neon.com/docs/guides/opentelemetry"
    last_updated: "2026-12-02"
  - title: "Monitor Neon with pgAdmin"
    url: "https://neon.com/docs/introduction/monitor-pgadmin"
    last_updated: "2026-09-16"
  - title: "Monitor Neon with PgHero"
    url: "https://neon.com/docs/introduction/monitor-pghero"
    last_updated: "2026-11-04"
---

# Third-Party Monitoring Integrations

> Languages: **English** | [简体中文](./third-party-integrations.zh-CN.md)

Because Neon computes are managed serverless instances, **host-level monitoring agents are not supported**. External observability relies on either Neon's **native push integrations** (Scale plan, exporting from all computes in a project) or **external Postgres-protocol clients**.

---

## 1. Native Export Integrations (Scale Plan)

> Source: [Datadog integration](https://neon.com/docs/guides/datadog) (updated 2026-11-06) · [Grafana Cloud integration](https://neon.com/docs/guides/grafana-cloud) (updated 2026-11-13) · [OpenTelemetry](https://neon.com/docs/guides/opentelemetry) (updated 2026-12-02)

| Integration | Status & Plan | Transport & Routing | Key Notes |
| --- | --- | --- | --- |
| **Datadog** | Metrics GA, Logs Beta · **Scale** | Datadog API key + regional site | Exports all project computes; labels map to Datadog **tags**; pre-built Dashboard JSON available. |
| **Grafana Cloud** | Metrics GA, Logs Beta · **Scale** | Native **OTLP** → auto-routes metrics to **Mimir** & Postgres logs to **Loki** | Uses Grafana Cloud OTLP endpoint (`https://otlp-gateway-{region}.grafana.net/otlp`) + Instance ID/API Token; pre-built Dashboard JSON & LogQL support. |
| **OpenTelemetry (OTLP)** | Beta · **Scale** | **HTTP (HTTP/2, recommended)** or **gRPC** to any OTLP backend (Grafana OSS LGTM, New Relic, Honeycomb, Better Stack, etc.) | For **HTTP**, enter **base URL only** — Neon automatically appends `/v1/metrics` and `/v1/logs` (gRPC uses the URL as-is). Supports custom resource attributes (e.g., `service.name`). Collector must be **publicly reachable** (not `localhost`; open port `4318` HTTP or `4317` gRPC). |

**Shared operational caveats**:
- Exports cover **all computes** across all branches in the project (excluding ephemeral Time Travel endpoints).
- Suspended (Scale-to-Zero) computes emit no data (causing chart gaps); activate a compute with a query to verify a new integration.
- Postgres log export runs in-compute via `rsyslogd` and counts toward **public network transfer**.

---

## 2. External Postgres-Protocol Tools (`pgAdmin` & `PgHero`)

> Source: [Monitor Neon with pgAdmin](https://neon.com/docs/introduction/monitor-pgadmin) (updated 2026-09-16) · [Monitor Neon with PgHero](https://neon.com/docs/introduction/monitor-pghero) (updated 2026-11-04)

- **pgAdmin 4**:
  - Real-time GUI dashboard for active sessions, TPS, tuple ops, and block I/O over standard Postgres TLS connection.
  - **Caveats**: Continuous polling **prevents Scale to Zero** (compute stays awake); the `system_stats` extension required for pgAdmin's System Statistics tab is **not supported** on Neon.
- **PgHero**:
  - Open-source performance dashboard (commonly run via Docker with `DATABASE_URL=<neon_connection_string>`) highlighting slow queries, vacuum needs, duplicate/missing indexes, and per-user connection counts.
  - **Prerequisite**: Enable `pg_stat_statements` on the target database.
