---
title: "Organizations, Project Transfers, API, CLI & Consumption Metrics"
category: "Access & Collaboration"
lang: en
canonical: "./organizations.md"
fetched_at: "2026-12-06"
sources:
  - title: "Organizations"
    url: "https://neon.com/docs/manage/organizations"
    last_updated: "2026-11-25"
  - title: "Manage Neon Organizations"
    url: "https://neon.com/docs/manage/orgs-manage"
    last_updated: "2026-11-29"
  - title: "Add organization members by domain"
    url: "https://neon.com/docs/manage/orgs-add-members-by-domain"
    last_updated: "2026-11-27"
  - title: "Transfer projects"
    url: "https://neon.com/docs/manage/orgs-project-transfer"
    last_updated: "2026-12-01"
  - title: "Manage organizations using the Neon API"
    url: "https://neon.com/docs/manage/orgs-api"
    last_updated: "2026-12-01"
  - title: "Querying consumption metrics"
    url: "https://neon.com/docs/guides/consumption-metrics"
    last_updated: "2026-11-22"
  - title: "Manage Organizations using the Neon CLI"
    url: "https://neon.com/docs/manage/orgs-cli"
    last_updated: "2026-11-28"
---

# Organizations, Project Transfers, API, CLI & Consumption Metrics

> Languages: **English** | [简体中文](./organizations.zh-CN.md)

---

## 1. Organization Model & Console Management

> Source: [Organizations](https://neon.com/docs/manage/organizations) (updated 2026-11-25) · [Manage Neon Organizations](https://neon.com/docs/manage/orgs-manage) (updated 2026-11-29)

Every Neon project lives inside an **Organization** (new accounts automatically receive a free organization). Each organization manages its own plan, billing, members, and projects independently.

- **Key Admin-only controls**: Inviting/editing members, enforcing org-wide **2FA / Passkey** (Admin must have 2FA/Passkey enrolled first), managing billing, downgrading to Free (must fit within Free plan limits), renaming, and deleting the organization (requires deleting all projects first; irreversible).
- **Sole-Admin safeguard**: The sole Admin cannot leave or be downgraded until another member is promoted to Admin.
- **Project ownership**: Projects created by any member (Admin, Editor, or Viewer) are owned by the **organization**; the creator becomes project **Admin**. Deleting a project requires project Admin (or org Admin).
- **Deactivated members**: Shown with a **Deactivated** badge on the **People** page for audit visibility.
- **Current limitations**:
  - All users can currently manage **protected branches** regardless of role/permission level.
  - Per-project permissions are additive only (cannot subtract access from an org role baseline).

---

## 2. Auto-Provisioning Members by Verified Domain

> Source: [Add organization members by domain](https://neon.com/docs/manage/orgs-add-members-by-domain) (updated 2026-11-27)

Admins can verify email domains under **Organization → Settings → Verified domains** so matching users automatically join on sign-up or next login (no manual invite email).

- **Verification**: Add domain (e.g., `example.com`) → publish DNS TXT record (`neon-domain-verification=...`) on the exact domain (not a subdomain) → click **Verify** (propagation takes minutes to 48 hours). TXT record can be deleted after verification.
- **Multi-org / multi-domain**: One org can have multiple verified domains; the same domain can be verified in multiple orgs (matching users join all of them).
- **Default role**: Auto-added users receive **Editor** (reported as legacy `member` in some API responses); Admins can adjust roles afterward.
- **Toggle & removal**: Turning **Auto-add new users** off or removing a domain stops future auto-adds without affecting existing members.

---

## 3. Transferring Projects Between Organizations

> Source: [Transfer projects](https://neon.com/docs/manage/orgs-project-transfer) (updated 2026-12-01)

Moving a project preserves credentials and connection strings (zero app downtime); billing, usage, and limits shift to the destination organization.

- **Methods**:
  - **Console**: Single project (**Settings → General → Transfer project**) or bulk up to **200** projects (**Org Settings → Transfer projects**).
  - **Claim link** (transfer to a *different* Neon account): Generates a shareable link (expires in **24 hours** by default); checks project settings against destination plan limits instead of strict tier-to-tier comparison.
  - **API** (up to **400** projects per call; **personal API key only**, org API keys return `404`):
    ```bash
    curl -X POST "https://console.neon.tech/api/v2/organizations/$SOURCE_ORG_ID/projects/transfer" \
      -H "Authorization: Bearer $PERSONAL_API_KEY" -H "Content-Type: application/json" \
      -d '{"project_ids": ["project-id-1"], "destination_org_id": "dest-org-id"}'
    ```
- **Requirements & failure codes**:
  - **Permissions**: **Admin** in source org + **Admin/Editor/Viewer** (not Collaborator) in destination org.
  - **Plan tier**: Between your own orgs, destination plan must be **same tier or higher** (e.g., Launch → Scale OK; Scale → Launch returns `406` with `subscription_type`). HIPAA projects can only move to HIPAA-enabled orgs.
  - **Integrations**: Disconnect all project integrations (GitHub, Vercel, etc.) first, or API returns `422`.
  - **Vercel-managed organizations**: Cannot be source or destination of transfers (must migrate data to a new Neon-managed project).

---

## 4. Organizations API & Key-Type Matrix

> Source: [Manage organizations using the Neon API](https://neon.com/docs/manage/orgs-api) (updated 2026-12-01)

Organization API keys auto-scope requests to their org; Personal API keys require explicit `org_id` parameters. Several sensitive operations **reject organization API keys** and require a personal Admin key:

| Operation | Endpoint | Personal API Key | Org API Key |
| --- | --- | :---: | :---: |
| Create org / project-scoped API key | `POST /organizations/{org_id}/api_keys` | Yes | No |
| List / revoke org API keys | `GET / DELETE /organizations/{org_id}/api_keys[/{key_id}]` | Yes | Yes |
| Get org details | `GET /organizations/{org_id}` | Yes | Yes |
| List / get members | `GET /organizations/{org_id}/members[/{member_id}]` | Yes | Yes |
| Update member role | `PATCH /organizations/{org_id}/members/{member_id}` | Yes | Yes |
| Remove member | `DELETE /organizations/{org_id}/members/{member_id}` | Yes | No |
| List invitations | `GET /organizations/{org_id}/invitations` | Yes | Yes |
| Create invitations | `POST /organizations/{org_id}/invitations` | Yes | No |
| Transfer projects | `POST /organizations/{org_id}/projects/transfer` | Yes | No |

- **Members list pagination**: `GET /organizations/{org_id}/members` supports `limit` (`1–500`), `sort_by` (`email`, `role`, `joined_at`), `sort_order` (`asc`/`desc`), cursor pagination (`pagination.next`), and optional `has_mfa` / `deactivated_at` fields.
- **Role values**: `admin`, `editor`, `viewer`, `collaborator` (`member` still accepted/returned as legacy alias for `editor`).

---

## 5. Consumption Metrics API (`/consumption_history/v2`)

> Source: [Querying consumption metrics](https://neon.com/docs/guides/consumption-metrics) (updated 2026-11-22)

Available on **Launch, Scale, Agent, and Enterprise** plans (Free returns `403`). Queries **do not wake suspended computes**.

| Endpoint | Granularity & Max Window | Scope & Required Params |
| --- | --- | --- |
| `GET /consumption_history/v2/projects` | `hourly` (last 168h / 7d), `daily` (last 60d), `monthly` (last 1y); earliest `from`: `2024-03-01T00:00:00Z` | Required: `from`, `to` (RFC 3339 UTC), `granularity`, `org_id`, `metrics`. Optional: `project_ids` (0–100), `limit` (1–100, default 10), `cursor`. Returns all **20** metrics. |
| `GET /consumption_history/v2/branches` | Same granularity & window limits | Required: `project_ids` (1–100), `from`, `to`, `granularity`, `org_id`, `metrics`. Optional: `branch_ids` (up to 100), `limit` (1–1000, default 100), `cursor`. Returns **17** metrics (excludes `extra_branches_month`, `snapshot_storage_bytes_month`, `object_storage_bytes_month`). |

### Supported Metrics (20 total)

- **Postgres Compute & Storage**: `compute_unit_seconds`, `root_branch_bytes_month`, `child_branch_bytes_month`, `instant_restore_bytes_month`, `snapshot_storage_bytes_month` (manual = full; scheduled = first full, subsequent incremental), `extra_branches_month`.
- **Network**: `public_network_transfer_bytes`, `private_network_transfer_bytes`.
- **Functions**: `functions_active_capacity_microseconds`, `functions_waiting_capacity_microseconds`, `functions_invocations`, `functions_egress_bytes`.
- **AI Gateway** (summed across all models; no per-model price breakdown): `ai_gateway_input_tokens`, `ai_gateway_output_tokens`, `ai_gateway_total_tokens`, `ai_gateway_cached_input_tokens`, `ai_gateway_cache_creation_tokens`, `ai_gateway_reasoning_tokens`.
- **Object Storage**: `object_storage_bytes_month` (project endpoint only), `object_storage_network_transfer_bytes`.

### Polling & Rate Limits

- Data refreshes approximately every **15 minutes** (recommended minimum polling interval).
- Shared token-bucket rate limit of **~50 requests/minute per account**.
- Key errors: `400` (invalid `from` or unsupported metric), `403` (Free plan), `404` (not a member of `org_id`), `406` (date range exceeds granularity window), `429` (rate limited).

---

## 6. Organizations CLI

> Source: [Manage Organizations using the Neon CLI](https://neon.com/docs/manage/orgs-cli) (updated 2026-11-28)

CLI OAuth credentials are stored in `~/.config/neon/credentials.json` (tied to your user account across all orgs). Avoid repeating `--org-id` by setting a persistent context with `neon set-context`.

```bash
neon orgs list
neon orgs members list --org-id <org_id>
neon orgs invitations create --email dana@example.com --role editor --org-id <org_id>
neon projects list --org-id <org_id>

# Monthly spending notification threshold (USD; alert at 80% & 100%, NOT a hard cap; Launch/Scale Admin only)
neon orgs spending-limit set 500 --org-id <org_id>

# Per-project permissions via API passthrough
neon api /projects/{project_id}/members/{member_id}/role -X PUT -F role=editor
```
