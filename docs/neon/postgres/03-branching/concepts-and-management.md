---
title: "Branching Concepts and Lifecycle Management"
category: "Branching"
lang: en
canonical: "./concepts-and-management.md"
fetched_at: "2026-12-06"
sources:
  - title: "Branching"
    url: "https://neon.com/docs/introduction/branching"
    last_updated: "2026-12-02"
  - title: "Database branching workflow primer"
    url: "https://neon.com/docs/get-started/workflow-primer"
    last_updated: "2026-09-01"
  - title: "Branch archiving"
    url: "https://neon.com/docs/guides/branch-archiving"
    last_updated: "2026-11-10"
  - title: "Branch expiration"
    url: "https://neon.com/docs/guides/branch-expiration"
    last_updated: "2026-11-10"
  - title: "Schema-only branches"
    url: "https://neon.com/docs/guides/branching-schema-only"
    last_updated: "2026-11-10"
  - title: "Reset from parent"
    url: "https://neon.com/docs/guides/reset-from-parent"
    last_updated: "2026-11-14"
---

# Branching Concepts and Lifecycle Management

> Languages: **English** | [简体中文](./concepts-and-management.zh-CN.md)

## Copy-on-Write Branching Model

> Source: [Branching](https://neon.com/docs/introduction/branching) (updated 2026-12-02) · [Database branching workflow primer](https://neon.com/docs/get-started/workflow-primer) (updated 2026-09-01)

A Neon branch is an isolated **copy-on-write clone** of your database created from a current or historical state (timestamp or LSN).

- **Instant creation (~1 second)**: Branch creation time is independent of database size.
- **Zero parent impact**: Creating or querying a branch does not add load to or affect the performance of the parent branch.
- **Delta storage**: A branch and its parent share underlying data up to the point of divergence; subsequent writes to a branch are stored as deltas.
- **Branch hierarchy**: Every Neon project starts with a root branch named `main`. Subsequent branches can be forked from `main` or from any existing child branch. Each branch has its own dedicated compute resources and unique Postgres connection string.
- **Sequences and identity columns**: A branch copies the current state of sequences and identity columns. Because parent and child branches can generate identical IDs after divergence, do not rely on generated IDs alone when comparing or combining rows across branches.

### Platform Services That Branch with Data

When you branch a Neon database, associated platform services isolate per branch:

- **Managed Better Auth**: Users, sessions, and auth configuration in the `neon_auth` schema branch with your data.
- **Object Storage, Functions, and AI Gateway**: Each branch gets its own isolated storage namespace, function deployment, and gateway endpoint.
- **Realtime**: Configured per branch; child branches inherit Realtime enabled state if enabled on the parent.
- **Data API**: Configured per branch.

### Data Recovery and History Window

Neon retains a log of data changes controlled by the project-wide **history window** (**Settings → Postgres**). This enables **Instant restore** (rolling a branch back to an earlier point in time), branching from the past, **Time Travel** queries, and snapshots.

| Plan | Default History Window | Maximum Configurable Window |
| :--- | :--- | :--- |
| Free | 6 hours | 6 hours |
| Launch | 1 day | 7 days |
| Scale | 1 day | 30 days |

Increasing the history window extends recovery reach at the cost of additional history storage.

---

## Branching Workflows & Naming Conventions

> Source: [Database branching workflow primer](https://neon.com/docs/get-started/workflow-primer) (updated 2026-09-01) · [Branching](https://neon.com/docs/introduction/branching) (updated 2026-12-02)

You can branch all environments directly from the default branch (simpler topology) or fork from a dedicated base branch (greater data isolation from production).

| Environment | Lifecycle Pattern | Recommended Naming Convention |
| :--- | :--- | :--- |
| **Development** | Long-lived per developer or feature; refresh via Reset from parent | `dev/<developer-name>` or `dev/<feature-name>` (e.g., `dev/alice`, `dev/new-onboarding`) |
| **Preview (PRs)** | Ephemeral per pull request via GitHub Actions or Neon-managed Vercel integration (auto-sets `NEON_AUTH_BASE_URL` and `VITE_NEON_AUTH_URL`) | `preview/pr-<pull_request_number>-<git_branch_name>` |
| **Automated Testing** | Ephemeral per test run with dedicated compute; branch from a fixed timestamp or LSN for deterministic test data | `test/<git_branch_name-test_run_name-commit_SHA-time_of_the_test_execution>` |

### Core Automation Interfaces

- **Neon CLI**:
  ```bash
  neon branches create [options]
  neon connection-string [branch] [options]
  neon branches delete <id|name> [options]
  ```
- **GitHub Actions**: Official actions include `neondatabase/create-branch-action@v5`, `neondatabase/delete-branch-action@v3`, `neondatabase/reset-branch-action`, and `neondatabase/schema-diff-action` (configured with `NEON_API_KEY` secret and `NEON_DATABASE_USER` variable).

---

## Branch Archiving

> Source: [Branch archiving](https://neon.com/docs/guides/branch-archiving) (updated 2026-11-10)

Neon automatically moves inactive branches to cost-effective object storage (**Amazon S3** on AWS regions; **Azure Blob Storage** on Azure regions). Archiving thresholds are **not configurable** and archiving cannot be globally disabled.

### Archiving Thresholds & Blocking Conditions

A branch is automatically archived when **both** conditions are met:

1. Older than **14 days**.
2. Not accessed in the past **24 hours**.

A branch **cannot** be archived if any of the following apply:

- It has an **unarchived child branch**.
- It has **computes running**.
- It is **in transition** (e.g., currently being created or unarchived).
- It is a **protected branch** (paid plans only — the only way to prevent a specific branch from archiving).

> **Paid plan unarchived branch cap:** Paid projects have a limit of **100 unarchived branches per project**. When reached, Neon archives branches immediately without waiting for the 14-day / 24-hour criteria. Scale plan users can request a limit increase from the Console.

### Automatic Unarchiving

No manual action is required to unarchive a branch. Unarchiving triggers automatically on first access, transferring data back to regular storage (large branches may experience slightly slower initial connection/query latency). **Unarchiving a branch also unarchives all ancestor branches up to the root branch.**

Actions that trigger automatic unarchiving include:

- Connecting to or querying the branch from an application, client, or the Neon SQL Editor
- Viewing the branch on the **Tables** page in the Console
- Creating a child branch, role, or database on the branch
- Resetting from parent, restoring the branch, or marking it as protected
- Running Neon CLI commands or API calls that access the branch

### Monitoring Branch Archiving

- **Console**: Check **Monitoring → System operations** for `Timeline archive` and `Timeline unarchive` events, or inspect the archive icon on the **Branches** page.
- **CLI**: `neon branches list --project-id <project_id>` reports `Current State`.
- **API**: `GET /api/v2/projects/{project_id}/branches/{branch_id}` returns `current_state`, `state_changed_at`, and `pending_state` (when transitioning).

| State | Meaning |
| :--- | :--- |
| `init` | Branch is being created and is not yet available for querying |
| `ready` | Branch is operational with normal query response times |
| `archived` | Branch is in archive storage; initial access triggers unarchiving with slower response times |

---

## Branch Expiration (TTL)

> Source: [Branch expiration](https://neon.com/docs/guides/branch-expiration) (updated 2026-11-10)

Branch expiration schedules automatic, **permanent** deletion of temporary branches (along with all associated data and compute endpoints) using a time-to-live (TTL) model.

### Defaults & Timestamp Format

| Interface | Default Expiration | Configuration |
| :--- | :--- | :--- |
| **Console** | Checked by default (**1 day**) | Presets: 1 hour, 1 day, 7 days, or uncheck to disable; custom date/time when updating |
| **CLI** | None (explicit only) | `--expires-at` flag |
| **API** | None (explicit only) | `expires_at` field |

- **Format**: RFC 3339 with second-level precision (`YYYY-MM-DDTHH:MM:SSZ` or `YYYY-MM-DDTHH:MM:SS±HH:MM`). Fractional seconds are accepted but truncated to seconds.
- **Time zone**: Required in API requests (`Z` or numeric offset; do not combine both). The CLI accepts naive timestamps as local time, though explicit time zones are recommended.
- **Bounds**: Must be in the future; **maximum expiration is 30 days** from the current time.

### TTL Mechanics & Restrictions

- Neon stores both `expires_at` (scheduled deletion timestamp) and read-only `ttl_interval_seconds` (duration between creation/update and expiration).
- If a branch with expiration is **reset from parent**, `expires_at` is recalculated from the reset time using the preserved `ttl_interval_seconds`.
- **Cannot set expiration on**:
  - **Protected branches** (and expiring branches cannot be protected)
  - **Default branches** (and expiring branches cannot be set as default)
  - **Parent branches** (and children cannot be created from expiring branches)
- Supported with **Data API** (its config lives in the branch database and is removed upon expiration) and **Managed Better Auth**.

### CLI & API Snippets

```bash
# CLI: Create branch with expiration
neon branches create --project-id <project-id> --name ci-test --parent development \
  --expires-at "2026-11-25T18:02:16Z"

# CLI: Update expiration (omit --expires-at to remove expiration)
neon branches set-expiration <branch-id> --expires-at "2026-11-25T12:00:00Z" --project-id <project-id>
neon branches set-expiration <branch-id> --project-id <project-id>
```

```bash
# API: Update or remove expiration (set "expires_at": null to remove)
curl -X PATCH "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"branch": {"expires_at": "2026-11-25T12:00:00Z"}}'
```

---

## Schema-Only Branches

> Source: [Schema-only branches](https://neon.com/docs/guides/branching-schema-only) (updated 2026-11-10)

> **Beta:** Schema-only branching and its API are in beta.

Schema-only branches copy only the database structure (tables, indexes, constraints across all databases on the source branch) without copying row data. Use this for confidential datasets where dev/test branches should be populated with synthetic or anonymized data.

### Architecture & Key Differences

- **Independent root branch**: A schema-only branch has **no parent branch** and **no shared history**; any data inserted into it counts independently toward storage.
- **Reset from parent not supported**: Because it has no parent, reset from parent is unavailable unless you perform a **restore** on it (which copies both schema and data from the source branch and assigns that source as its parent).
- **Branch protection**: Supported like any other branch.

### Plan Allowances

`main`, schema-only branches, and certain restore backup branches all count toward the project's **root branch allowance**. On Free, all branches share the 1 GB total project storage cap; on paid plans, ordinary branch storage is unlimited, while each schema-only branch has a per-branch cap:

| Plan | Root Branch Allowance per Project | Max Storage per Schema-Only Branch |
| :--- | :--- | :--- |
| Free | 3 | 1 GB |
| Launch | 5 | 3 GB |
| Scale | 25 | 20 GB |

### CLI & API Snippets

```bash
# CLI
neon branches create --schema-only --project-id <project-id>
```

```bash
# API: Requires parent_id, init_source: "schema-only", and a read_write endpoint
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branches" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "endpoints": [{"type": "read_write"}],
    "branch": {
      "parent_id": "br-super-mode-w371g4od",
      "name": "my_schema_only_branch",
      "init_source": "schema-only"
    }
  }'
```

---

## Reset from Parent

> Source: [Reset from parent](https://neon.com/docs/guides/reset-from-parent) (updated 2026-11-14)

**Reset from parent** instantly overwrites all databases on a child branch with the latest schema and data from its parent branch. Unlike **Instant restore** (which supports point-in-time timestamp/LSN recovery and preserves a backup branch), reset from parent always targets the parent's latest state and is designed for syncing dev/staging environments.

### Behavior & Side Effects

- **Complete overwrite (not a merge)**: Local changes to Postgres databases and **Managed Better Auth** (`neon_auth` cannot be excluded) are discarded. No backup branch is created unless explicitly requested via CLI/API.
- **Object Storage & Functions**: **Object Storage** buckets and objects on the branch are reset to the parent's current state (unlike Instant restore, which leaves Object Storage untouched). **Functions** are unaffected.
- **Connections**: Active connections are temporarily interrupted during the reset and re-established automatically; connection strings do not change.
- **Expiration**: If the branch has an expiration set, its timer restarts from the reset time using `ttl_interval_seconds`.

### CLI & API Snippets

```bash
# CLI: Reset without backup
neon branches reset development --parent --project-id <project-id>

# CLI: Reset and preserve previous state (required if branch has children)
neon branches reset development --parent \
  --preserve-under-name development-backup --project-id <project-id>
```

```bash
# API: Uses the restore endpoint with source_branch_id set to the parent branch ID
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/restore" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "source_branch_id": "br-autumn-tree-a4a9k5g8",
    "preserve_under_name": "development-backup"
  }'
```

### Limitations & Error Conditions

- **Root branches**: Cannot be reset because they have no parent (CLI returns `Branch has no parent`).
- **Branches with children**:
  - **Console**: Blocks reset until you delete the child branches via the prompt.
  - **CLI / API**: Returns `Branch has children, preserve_under_name is required` unless `--preserve-under-name` / `preserve_under_name` is provided. Neon moves the children to the new backup branch, which has **no compute** by default (`neon connection-string` fails until you run `neon branches add-compute`).
- **Snapshot restore cooldown**: If a parent branch was restored from a snapshot, child branches cannot use Reset from parent for **up to 24 hours** (use **Instant restore** from the parent directly as a workaround).
