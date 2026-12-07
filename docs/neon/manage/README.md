---
title: "Neon Platform Management & Operations Documentation"
category: "Overview"
lang: en
canonical: "./README.md"
fetched_at: "2026-12-06"
sources:
  - title: "Platform overview"
    url: "https://neon.com/docs/manage/platform"
    last_updated: "2026-11-21"
---

# Neon Platform Management & Operations Documentation

> Languages: **English** | [简体中文](./README.zh-CN.md)

> Source: [Platform overview](https://neon.com/docs/manage/platform) (updated 2026-11-21)

This directory contains a structured, provenance-tracked engineering summary of Neon's **Manage & operate** platform documentation (all **40** unique pages under `Platform → Manage & operate` starting from [`https://neon.com/docs/manage/platform`](https://neon.com/docs/manage/platform)).

- **Canonical version**: English (`*.md`)
- **Chinese companion**: Simplified Chinese (`*.zh-CN.md`)
- **Full provenance ledger**: [SOURCES.md](./SOURCES.md) (tracks all 40 official pages, URLs, upstream `last_updated` dates, and local document mappings)

---

## Neon Platform in Brief

Neon is a serverless backend platform for apps and agents where every service branches alongside your database for dev, test, and preview:

- **Lakebase Postgres**: Serverless Postgres with branching, autoscaling, scale to zero, and instant restore (see [`../postgres/README.md`](../postgres/README.md)).
- **Auth**: Managed Better Auth (sign-up, OAuth, sessions) stored in Postgres and branched with it.
- **Data API**: PostgREST-compatible HTTPS queries with no backend code.
- **Object Storage**: S3-compatible object storage that branches with your database.
- **Functions**: Long-running serverless Node.js functions deployed alongside your database.
- **AI Gateway**: Unified API for frontier and open-source LLMs built into a Neon project.
- **Realtime**: Live SQL queries and reactive DX for apps and agents.

This documentation set focuses on the **day-to-day management and operations** layer: accounts, RBAC & organizations, project/resource lifecycle, observability & third-party telemetry, production readiness, maintenance windows, and regional availability.

---

## Documentation Map

| Section | Document (EN) | Companion (ZH-CN) | Source Pages | Scope |
| --- | --- | --- | ---: | --- |
| **00. Overview** | [README.md](./README.md) | [README.zh-CN.md](./README.zh-CN.md) | 1 | Platform management overview & navigation map |
| **01. Access & Collaboration** | [accounts-and-permissions.md](./01-access-and-collaboration/accounts-and-permissions.md) | [accounts-and-permissions.zh-CN.md](./01-access-and-collaboration/accounts-and-permissions.zh-CN.md) | 7 | Accounts (2FA, passkeys, deletion), two-layer RBAC & per-project permissions, legacy project sharing, Postgres role access, API keys, account recovery |
| | [organizations.md](./01-access-and-collaboration/organizations.md) | [organizations.zh-CN.md](./01-access-and-collaboration/organizations.zh-CN.md) | 7 | Organization management, domain auto-join, project transfers, Organizations API, consumption metrics API, Organizations CLI |
| **02. Projects & Resources** | [projects-and-resources.md](./02-projects-and-resources/projects-and-resources.md) | [projects-and-resources.zh-CN.md](./02-projects-and-resources/projects-and-resources.zh-CN.md) | 8 | Projects, multitenancy patterns, branches, computes, Postgres roles, databases, Tables UI, third-party integrations |
| **03. Monitoring & Observability** | [built-in-monitoring.md](./03-monitoring-and-observability/built-in-monitoring.md) | [built-in-monitoring.zh-CN.md](./03-monitoring-and-observability/built-in-monitoring.zh-CN.md) | 7 | Monitoring overview, metrics & logs reference, Console dashboard, system operations, active queries, query performance, Postgres/proxy logs |
| | [third-party-integrations.md](./03-monitoring-and-observability/third-party-integrations.md) | [third-party-integrations.zh-CN.md](./03-monitoring-and-observability/third-party-integrations.zh-CN.md) | 5 | Datadog, Grafana Cloud, OpenTelemetry (OTLP), pgAdmin, PgHero |
| **04. Operations & Maintenance** | [operations-and-maintenance.md](./04-operations-and-maintenance/operations-and-maintenance.md) | [operations-and-maintenance.zh-CN.md](./04-operations-and-maintenance/operations-and-maintenance.zh-CN.md) | 5 | Production checklist, platform maintenance, compute/Postgres updates & maintenance windows, cloud regions |
| **Provenance** | [SOURCES.md](./SOURCES.md) | — | 40 / 40 | Complete source inventory and sync tracking ledger |
