---
title: "Production Checklist, Platform Maintenance, Compute Updates & Regions"
category: "Operations & Maintenance"
lang: en
canonical: "./operations-and-maintenance.md"
fetched_at: "2026-12-06"
sources:
  - title: "Getting ready for production"
    url: "https://neon.com/docs/get-started/production-checklist"
    last_updated: "2026-11-28"
  - title: "Maintenance & updates overview"
    url: "https://neon.com/docs/manage/maintenance-updates-overview"
    last_updated: "2026-10-09"
  - title: "Platform maintenance"
    url: "https://neon.com/docs/manage/platform-maintenance"
    last_updated: "2026-07-15"
  - title: "Updates"
    url: "https://neon.com/docs/manage/updates"
    last_updated: "2026-11-30"
  - title: "Regions"
    url: "https://neon.com/docs/introduction/regions"
    last_updated: "2026-11-21"
---

# Production Checklist, Platform Maintenance, Compute Updates & Regions

> Languages: **English** | [简体中文](./operations-and-maintenance.zh-CN.md)

---

## 1. Production Readiness Checklist (15 Essential Practices)

> Source: [Getting ready for production](https://neon.com/docs/get-started/production-checklist) (updated 2026-11-28)

1. **Use a paid plan**: Usage-based without Free-plan compute hour caps; Scale adds standard technical support.
2. **Co-locate region**: Deploy in the AWS region closest to your application servers (region is immutable after creation).
3. **Production on default root branch**: Enables scheduled snapshots, simplifies storage billing, and prevents accidental deletion.
4. **Protect production branch**: Guard against accidental resets, restores, or destructive operations.
5. **Size autoscaling min/max**: Set `min CU` high enough to keep the **working set** cached in memory (shrinking evicts cache); set `max CU` for traffic spikes and local temp-file disk (`max(20 GiB, 15 GiB × max_CU)`).
6. **Evaluate Scale to Zero**: Disable on latency-sensitive production workloads or apps with long-lived sessions; keep enabled for dev/bursty internal tools.
7. **Test connection retries**: Trigger a compute restart (`neon postgres computes restart <endpoint_id> --project-id <project_id>` or `POST /projects/{project_id}/endpoints/{endpoint_id}/restart`) and verify driver/pool reconnection without user-facing errors.
8. **Size History Window**: Paid default is `1 day` (up to `7d` Launch / `30d` Scale); balance PITR depth against History storage cost.
9. **Configure Snapshot Schedules** (root branches only): Daily/weekly/monthly durable restore points independent of the history window.
10. **Drill restore workflows**: Rehearse in-place instant restore vs. snapshot-to-same-branch vs. snapshot-to-new-branch cutover.
11. **Clean up branches**: Set branch expiration times and CI delete steps to prevent aging branches from accumulating storage costs.
12. **Use connection pooling selectively**: Up to 10,000 pooled clients for web/serverless; use **direct (unpooled)** connections for migrations, session-state workloads, `pg_dump`, and logical replication/CDC.
13. **Restrict access with IP Allow**: Note that **IP Allow protects Postgres connections only** (does not cover Data API, Object Storage, AI Gateway, or Functions) and **Realtime and Managed Better Auth stop working while IP Allow is enabled**.
14. **Install `pg_stat_statements`**: Optional for Console Query Performance (system-managed), but required for custom SQL queries or `neon inspect`.
15. **Export observability**: Connect Datadog, Grafana Cloud, or OpenTelemetry (OTLP).

---

## 2. Platform Maintenance vs. Compute Updates

> Source: [Maintenance & updates overview](https://neon.com/docs/manage/maintenance-updates-overview) (updated 2026-10-09) · [Platform maintenance](https://neon.com/docs/manage/platform-maintenance) (updated 2026-07-15) · [Updates](https://neon.com/docs/manage/updates) (updated 2026-11-30)

| Aspect | Platform Maintenance | Compute Updates |
| --- | --- | --- |
| **Scope** | Neon infrastructure (K8s clusters, compute nodes), resource rebalancing, critical zero-day security patches | Postgres minor version upgrades (quarterly), OS/security patches, Neon compute image & feature updates (released ~weekly) |
| **Where to track** | Regional [Neon Status](https://neonstatus.com/) + Console top **Maintenance** banner | Project **Settings → Postgres** or `GET /projects/{project_id}` (`maintenance_scheduled_for`) |
| **Scheduling** | Planned maintenance runs in your update window; urgent/zero-day maintenance may occur outside windows (usually off-hours) | Paid plans choose a `maintenance_window` (weekday `1–7`, UTC `HH:MM`, ≥1h interval, same day); Free plan scheduled by Neon |

### Compute Update Rules & Prewarming

- **Automatic cache prewarming**: Updates restart the compute (typically a few seconds) and **automatically prewarm** Postgres buffer cache from storage at **no extra cost**, avoiding cold-cache latency spikes.
- **Eligibility rules**:
  - Applies automatically to computes **≤ 16 CU** (including all autoscaling computes; threshold raised from 8 CU to 16 CU in Nov 2026) that have been active **≥ 28 days**.
  - Any compute restart (manual or Scale-to-Zero wake) immediately picks up pending updates and resets the 28-day clock.
  - **Large fixed-size computes (`> 16 CU`)** are **excluded from automatic updates** and do not scale to zero — schedule manual restarts (recommended weekly).
- **Notifications**: Console notice at least **1 day** in advance on all plans; **Scale & Enterprise** also receive **email notifications** ≥1 day ahead (Launch is Console-only).
- **Protecting critical events**:
  - `< 1 week`: Move `maintenance_window` outside the event.
  - `1 week – 27 days`: Manually restart every compute (including read replicas) a few days beforehand to reset the 28-day timer, disable Scale to Zero if needed, and move `maintenance_window` to the quietest hour.
  - Always configure client-side **connection & API retry logic** for brief restarts or urgent maintenance.

---

## 3. Cloud Regions, Product Availability & NAT Gateway IPs

> Source: [Regions](https://neon.com/docs/introduction/regions) (updated 2026-11-21)

- **Immutability**: Each project resides in **one AWS region fixed at creation**. Changing regions requires creating a new project and migrating data.
- **Azure deprecation**: `azure-eastus2`, `azure-westus3`, `azure-gwc` are **deprecated** (no new projects; Free-plan projects inactive ≥90 days subject to deletion as of Oct 5, 2026).

### AWS Regions & Platform Product Availability

| Region ID | Location | Postgres & Managed Better Auth | Object Storage, Functions, AI Gateway & Realtime |
| --- | --- | :---: | :---: |
| `aws-us-east-1` | US East (N. Virginia) | Yes | Yes |
| `aws-us-east-2` | US East (Ohio) | Yes | Yes |
| `aws-us-west-2` | US West (Oregon) | Yes | — |
| `aws-eu-central-1` | Europe (Frankfurt) | Yes | Yes |
| `aws-eu-west-2` | Europe (London) | Yes | — |
| `aws-ap-southeast-1` | Asia Pacific (Singapore) | Yes | Yes |
| `aws-ap-southeast-2` | Asia Pacific (Sydney) | Yes | — |
| `aws-sa-east-1` | South America (São Paulo) | Yes | — |

- **Checking a project's region**: Console Overview, `neon projects list` / `get`, hostname segment before `.aws.neon.tech`, or `region_id` in `GET /projects/{project_id}`.
- **Outbound NAT Gateway IPs**: External systems (e.g., logical replication publishers) that allowlist Neon outbound traffic must allow **all** NAT Gateway IPs for the project's region and track expansions announced in the Neon Changelog (see the live IP table on [Regions](https://neon.com/docs/introduction/regions#nat-gateway-ip-addresses), last updated Nov 16, 2026).
