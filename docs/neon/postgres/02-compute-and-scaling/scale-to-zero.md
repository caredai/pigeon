---
title: "Scale to Zero"
category: "Compute & Scaling"
lang: en
canonical: "./scale-to-zero.md"
fetched_at: "2026-12-06"
sources:
  - title: "Scale to Zero"
    url: "https://neon.com/docs/introduction/scale-to-zero"
    last_updated: "2026-11-04"
  - title: "Configuring Scale to Zero for Neon computes"
    url: "https://neon.com/docs/guides/scale-to-zero-guide"
    last_updated: "2026-11-10"
---

# Scale to Zero

> Languages: **English** | [简体中文](./scale-to-zero.zh-CN.md)

Neon's Scale to Zero feature automatically suspends an inactive Postgres compute after a period of inactivity and reactivates it on demand, ensuring you pay only for active compute time rather than 24/7 provisioning.

## How Scale to Zero Works

> Source: [Scale to Zero](https://neon.com/docs/introduction/scale-to-zero) (updated 2026-11-04)

- **Automatic suspension**: By default, an inactive compute automatically transitions to an **Idle** (suspended) state after **5 minutes** of inactivity with no manual intervention.
- **Fast cold start (reactivation)**: On the next incoming connection or query, the compute automatically reactivates within **a few hundred milliseconds** (scaling immediately to its configured minimum CU allocation).
- **Compute size ceiling**: Scale to Zero is only available for computes **up to 16 CU**. Computes larger than 16 CU always remain active for optimal performance.

## Plan Limits & Configuration Parameters

> Source: [Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide) (updated 2026-11-10)

### Plan Availability

| Plan | Scale to Zero After | Can Be Disabled? |
| --- | --- | --- |
| Free | 5 minutes (fixed) | No |
| Launch | 5 minutes | Yes |
| Scale | Configurable (1 minute to 1 week) | Yes |

### `suspend_timeout_seconds` Parameter Reference

| Value | Meaning |
| --- | --- |
| `300` | Default (5 minutes). |
| `0` | Applies the plan default. |
| `60` | Minimum allowed timeout (1 minute, Scale plan). |
| `604800` | Maximum allowed timeout (1 week, Scale plan). |
| `-1` | Disables Scale to Zero (compute never suspends). Required on computes > 16 CU; any other value fails via the API. |

## Configuring Scale to Zero

> Source: [Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide) (updated 2026-11-10)

You can enable or disable Scale to Zero per compute (**Computes > Edit**) or set a project-level default (**Settings > Postgres > Compute defaults**). Project-level defaults apply only to **newly created computes** and do not affect existing computes.

### Setting a Custom Timeout (Scale Plan)

Initial configuration of a custom suspend timeout must be performed via the Neon API. Once a non-default value is configured via API, the time selector control becomes visible in the Console's **Edit compute** modal for future adjustments.

**Update an existing compute endpoint:**

```bash
curl --request PATCH \
     --url https://console.neon.tech/api/v2/projects/{project-id}/endpoints/{endpoint-id} \
     --header 'accept: application/json' \
     --header "authorization: Bearer $NEON_API_KEY" \
     --header 'content-type: application/json' \
     --data '
{
  "endpoint": {
    "suspend_timeout_seconds": 60
  }
}
'
```

**Update project default for future computes:**

```bash
curl --request PATCH \
     --url https://console.neon.tech/api/v2/projects/{project-id} \
     --header 'accept: application/json' \
     --header "authorization: Bearer $NEON_API_KEY" \
     --header 'content-type: application/json' \
     --data '
{
  "project": {
    "default_endpoint_settings": {
      "suspend_timeout_seconds": 60
    }
  }
}
'
```

## Monitoring & Activation

> Source: [Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide) (updated 2026-11-10)

- **Compute states**: On the **Branches** page in the Neon Console, each compute reports either **Active** or **Idle**, along with its last active timestamp.
- **Activation triggers**: An idle compute transitions back to **Active** when accessed via a Postgres client (e.g., `psql`), the Neon SQL Editor, or the Neon API (which also exposes a dedicated **Start endpoint** API method for explicitly activating or suspending a compute).

## Operational Considerations

> Source: [Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide) (updated 2026-11-10) · [Scale to Zero](https://neon.com/docs/introduction/scale-to-zero) (updated 2026-11-04)

- **Compute image updates (always-active computes)**: When Scale to Zero is disabled, the compute never restarts automatically and therefore will not pick up Neon's regular compute image updates. Manually restart always-active computes roughly **once a week** to avoid missing critical updates.
- **Logical replication interaction**: When Neon acts as a logical replication **publisher** (replicating *from* Neon), a connected subscriber keeps the compute active and prevents it from scaling to zero, resulting in ongoing compute usage. This does **not** apply when replicating *into* Neon from an external source.
- **Session context resets**: Suspending and restarting a compute resets Postgres session context—including **in-memory statistics**, **temporary tables**, **prepared statements**, and **autovacuum thresholds**. Workloads that depend on persistent session state should disable Scale to Zero on a paid plan.
