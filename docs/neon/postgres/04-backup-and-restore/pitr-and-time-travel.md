---
title: "Point-in-Time Restore (PITR), Time Travel, and History Window"
category: "Backup & Restore"
lang: en
canonical: "./pitr-and-time-travel.md"
fetched_at: "2026-12-06"
sources:
  - title: "Backups"
    url: "https://neon.com/docs/postgres/backup-restore/backups"
    last_updated: "2026-11-04"
  - title: "Instant restore"
    url: "https://neon.com/docs/postgres/backup-restore/branch-restore"
    last_updated: "2026-11-06"
  - title: "Time Travel"
    url: "https://neon.com/docs/postgres/backup-restore/time-travel-assist"
    last_updated: "2026-08-24"
  - title: "Time Travel tutorial"
    url: "https://neon.com/docs/guides/time-travel-tutorial"
    last_updated: "2026-11-02"
  - title: "History window"
    url: "https://neon.com/docs/postgres/backup-restore/history-window"
    last_updated: "2026-11-29"
---

# Point-in-Time Restore (PITR), Time Travel, and History Window

> Languages: **English** | [简体中文](./pitr-and-time-travel.zh-CN.md)

## Backup Strategies Overview

> Source: [Backups](https://neon.com/docs/postgres/backup-restore/backups) (updated 2026-11-04)

Neon supports three complementary backup strategies that can be used independently or combined based on recovery speed, retention, and compliance requirements:

| Strategy | Mechanism | Retention | Best For |
| --- | --- | --- | --- |
| **Instant restore (PITR)** | Continuous WAL change history retained per project | Up to 6 hours (Free), 7 days (Launch), or 30 days (Scale) | Fast recovery of Postgres and Managed Better Auth (`neon_auth`) data after unexpected events without extra tooling |
| **Manual `pg_dump` / `pg_restore`** | Standard Postgres logical dump/restore to local files | User-managed | Off-platform redundancy, business continuity, disaster recovery, compliance, or migrating to another Postgres instance |
| **Automated `pg_dump` to S3** | Scheduled GitHub Actions running `pg_dump` and uploading `.sql.gz` archives to AWS S3 | Configurable retention script in S3 | Recurring long-term archival beyond the PITR history window with automated cleanup |

With Instant restore, the only required setup is configuring the project's **history window** (longer retention increases storage usage). For `pg_dump` and automated S3 pipelines, see [Manual and Automated `pg_dump` Backups to S3](./pg-dump-and-s3.md).

---

## Instant Restore (Branch Restore / PITR)

> Source: [Instant restore](https://neon.com/docs/postgres/backup-restore/branch-restore) (updated 2026-11-06)

Instant restore (point-in-time restore, PITR) reverts a Neon root branch or child branch to an earlier state in its own history or another branch's history, down to **millisecond precision** using an RFC 3339 timestamp or an exact **Log Sequence Number (LSN)**. Before committing a restore, you can use **Time Travel Assist** to run read-only queries against the target point in time and **Schema Diff** to inspect side-by-side schema differences.

### How Instant Restore Works Internally

When a restore is initiated:

1. Neon maps the chosen timestamp to the corresponding LSN in the shared Write-Ahead Log (WAL) record and builds a point-in-time branch.
2. The target branch retains its **branch ID, name, and compute**, so connection strings remain unchanged while its data is replaced with the state at the restore point.
3. The branch's pre-restore state is automatically preserved in a backup branch named `{branch_name}_old_{head_timestamp}`.
4. The restored branch's parent pointer is updated to reflect the source of its restored data.

### Behavioral Guarantees and Scope

- **Complete overwrite, not a merge**: Restoring replaces the entire database timeline. All Postgres data and schemas — **including Managed Better Auth data in the `neon_auth` schema** — are overwritten with the historical state, and all changes after the restore point are excluded. You cannot exclude `neon_auth` from a restore, though the automatic backup branch preserves the earlier auth state.
- **Non-database services excluded**: Object Storage and Functions are not part of the database timeline and are **not** reverted by Instant restore. (This differs from *Reset from parent*, which resets Object Storage to the parent's current state.)
- **Applies to all databases on the branch**: Because a Neon branch can hold multiple databases, restoring a branch reverts **every database** on that branch. The operation typically takes a few seconds. Neon recommends using one Neon project per source code repository rather than placing many unrelated databases in a single project.
- **Temporary connection interruption**: Active connections to the target branch are briefly interrupted during the restore. Connection details do not change, so applications can reconnect automatically once the restore finishes.

### Impact on Root Branches

A restore can change whether a branch remains a root branch. This matters because **snapshots and backup schedules are only supported on root branches**:

| Restore Scenario | Resulting Target Branch Type | Resulting Backup Branch |
| --- | --- | --- |
| Restore a **root branch** from its **own history** | Remains a **root branch** | Root branch |
| Restore a **root branch** from **another branch** | Becomes a **child** of the source branch (loses snapshot & backup schedule support) | Root branch holding the original data |
| Restore a **child branch** | Remains a **child branch** | Backup branch (if preserved) |

> **Warning**: Do not restore a production root branch from another branch to move data into it if you rely on snapshots or backup schedules — the production branch will cease to be a root branch.

### Executing Instant Restore

#### Neon Console

Navigate to **Postgres database** > **Backup & Restore** > **Restore from history** (on the Console's Backup & Restore page, the source branch you restore from must be a root branch):

- **From own history**: Select the target **Branch to restore** → **From history** tab → choose a timestamp or switch to LSN → **Next** → review confirmation → **Restore**.
- **From another branch**: Select the target branch → **From another branch** tab → choose the source branch (defaults to **Restore from latest data (head)**; disable to select a timestamp or LSN) → **Next** → **Restore**.

#### Neon CLI

```bash
neon branches restore <target id|name> <source id|name @ timestamp|lsn>
```

Omitting `@timestamp|lsn` defaults to the latest data (`HEAD`) of the source branch. Timestamps use RFC 3339 format.

```bash
# Restore a branch to its own earlier timestamp (^self requires --preserve-under-name)
neon branches restore development ^self@2024-01-01T00:00:00Z --preserve-under-name development_old

# Restore a child branch to its parent's HEAD (^parent)
neon branches restore development ^parent

# Restore a branch to another branch's specific LSN
neon branches restore development production@0/12345
```

#### Neon REST API

```bash
POST /projects/{project_id}/branches/{branch_id_to_restore}/restore
```

| Parameter | Type | Required | Description |
| --- | --- | --- | --- |
| `source_branch_id` | `string` | Yes | ID of the source branch. Omit `source_timestamp` and `source_lsn` to restore to `HEAD`. Restoring to own history (`source_branch_id` = target branch ID) requires a time identifier (`source_timestamp` or `source_lsn`) **and** `preserve_under_name`. |
| `source_lsn` | `string` | No | Target LSN on the source branch. |
| `source_timestamp` | `string` | No | Target point in time on the source branch in RFC 3339 format. |
| `preserve_under_name` | `string` | No | Name for the backup branch preserving the pre-restore state. **Required** if the branch has child branches (all children are moved to the new backup branch) or when restoring a branch to its own history. |

Example — restore a branch to its own earlier timestamp with a backup branch:

```bash
curl --request POST \
     --url https://console.neon.tech/api/v2/projects/floral-disk-86322740/branches/br-twilight-river-31791249/restore \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY" \
     --header 'Content-Type: application/json' \
     --data '
{
  "source_branch_id": "br-twilight-river-31791249",
  "source_timestamp": "2024-02-27T00:00:00Z",
  "preserve_under_name": "backup-before-restore"
}
' | jq
```

Example — reset a branch to the latest data (`HEAD`) of another branch:

```bash
curl --request POST \
     --url https://console.neon.tech/api/v2/projects/floral-disk-86322740/branches/br-twilight-river-31791249/restore \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY" \
     --header 'Content-Type: application/json' \
     --data '
{
  "source_branch_id": "br-jolly-star-07007859"
}
' | jq
```

Example — restore a branch to an earlier timestamp of another branch:

```bash
curl --request POST \
     --url https://console.neon.tech/api/v2/projects/floral-disk-86322740/branches/br-damp-smoke-91135977/restore \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY" \
     --header 'Content-Type: application/json' \
     --data '
{
  "source_branch_id": "br-jolly-star-07007859",
  "source_timestamp": "2024-02-26T12:00:00Z"
}
' | jq
```

To roll back a restore, run Instant restore again and select the backup branch as the source (because the backup branch is not a parent branch).

### Managing Backup Branches, Billing, and Limitations

- **Backup branch naming**: `{branch_name}_old_{head_timestamp}`, visible on the **Branches** page.
- **Deletion rules**: Backup branches can be deleted from the **Branches** page **except** when:
  1. The backup branch is the project's **last remaining root branch** (for example, after restoring a root branch from a child branch).
  2. The backup branch **has child branches**.
- **Reclaiming storage from undeletable backup branches**: Connect directly to the backup branch via the Neon SQL Editor or `psql` and drop its databases or tables (verify you are connected to the backup branch first). You can also rename retained backup branches with a `z` prefix to sort them to the bottom of the list.
- **Billing**: Backup branches count toward your branch limit and incur storage costs, but have **no compute attached** so they do not add compute charges.
- **Known limitations**:
  - Restoring a root branch from another branch turns it into a child branch (losing snapshot and backup schedule eligibility).
  - Instant restore (PITR) is **not supported on branches created from a snapshot restore**; attempting to do so returns `restore from snapshot on target branch is still ongoing`.

---

## Time Travel and Time Travel Assist

> Source: [Time Travel](https://neon.com/docs/postgres/backup-restore/time-travel-assist) (updated 2026-08-24)

Time Travel runs **read-only** queries against any point in time within your project's history window using WAL records and Neon's instant branching. It covers Postgres database state and Managed Better Auth (`neon_auth`), while Object Storage buckets, Functions, and AI Gateway configuration cannot be queried historically.

### Mechanics, Ephemeral Computes, and Billing

- **Ephemeral branch & compute**: Time Travel spins up a temporary branch and compute at the target timestamp or LSN. Ephemeral computes are **not** shown on the **Branches** page or in CLI/API branch listings, though lifecycle events (`start_compute`, `create_branch`, `delete_timeline`, `suspend_compute`) appear on the **Operations** page.
- **Compute size & auto-cleanup**: Ephemeral endpoints are provisioned at **0.50 CU (2 GB RAM)** (Neon's second smallest compute size). They stay active while you run queries and are automatically suspended and deleted after **30 seconds of inactivity**.
- **Read-only enforcement**: Write or DDL statements against a Time Travel connection are rejected with an error, preserving historical data integrity.
- **Billing**: Ephemeral endpoints contribute to compute consumption while active, but costs are minimal due to the 0.50 CU size and 30-second inactivity teardown.

### Using Time Travel

1. **SQL Editor** (**Postgres database** > **SQL Editor**): Click the **Time Travel** (🕣) toggle, pick a date and time within the history window, and run read-only SQL directly (no time predicates needed in SQL). Useful for investigating anomalies, assessing feature impact, troubleshooting, and compliance auditing.
2. **Time Travel Assist in Backup & Restore** (**Postgres database** > **Backup & Restore** > **Restore from history**): Selecting a branch and timestamp automatically populates the embedded SQL Editor; pick the target database and click **Query at timestamp** to confirm the exact restore point before executing a restore.
3. **Neon CLI**:

```bash
# Get a point-in-time connection string (RFC 3339 timestamp; omit branch for default branch)
neon connection-string main@2024-04-21T00:00:00Z
# -> postgresql://alex:AbC123dEf@br-broad-mouse-123456.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require&options=neon_timestamp%3A2024-04-21T00%3A00%3A00Z

# Connect directly with psql (using `cs` alias)
neon cs main@2024-01-01T00:00:00Z --psql

# Query at an exact LSN
neon cs main@0/234235

# Target a specific project or set durable project context
neon cs main@2024-01-01T00:00:00Z --project-id noisy-pond-12345678
neon set-context --project-id <project id>
```

### Practical Debugging Workflow: Feature Flag Regression

> Source: [Time Travel tutorial](https://neon.com/docs/guides/time-travel-tutorial) (updated 2026-11-02)

A common production debugging pattern is verifying whether a deployment or configuration change aligns with user-reported issues without restoring any branch:

1. **Identify the change timestamp**: Inspect deployment/CI/CD logs or the **History** pane in the Neon SQL Editor. Note that the Neon Console displays timestamps in your **local time zone** (for example, `2025-08-06 10:52 PM IST` corresponds to `2025-08-06 17:22 UTC`), whereas CLI timestamps use RFC 3339 (typically UTC).
2. **Query just before the change** (e.g., `10:51 PM IST` / `2025-08-06T17:21:00Z`):

   ```sql
   SELECT * FROM feature_flags WHERE feature_name = 'new_checkout_process';
   -- Returns enabled = f (false)
   ```

3. **Query just after the change** (e.g., `10:53 PM IST`):

   ```sql
   SELECT * FROM feature_flags WHERE feature_name = 'new_checkout_process';
   -- Returns enabled = t (true)
   ```

4. **CLI equivalent**:

   ```bash
   neon connection-string main@2025-08-06T17:21:00Z --psql
   ```

---

## History Window: Limits, Storage, and Billing

> Source: [History window](https://neon.com/docs/postgres/backup-restore/history-window) (updated 2026-11-29)

The **history window** is a **per-project** setting (affecting **all branches** in the project) that determines how long Neon retains WAL records. It bounds how far back **Instant restore**, **Time Travel**, **branching from past states**, and **snapshots** can reach. WAL records older than the configured window are automatically purged and stop incurring storage charges.

### Plan Defaults, Limits, and Pricing

| Plan | Default | Maximum | History Storage Cost |
| --- | --- | --- | --- |
| **Free** | 6 hours | 6 hours (capped at 1 GB of history) | No charge (capped at 1 GB) |
| **Launch** | 1 day | 7 days | $0.20/GB-month |
| **Scale** | 1 day | 30 days | $0.20/GB-month |

On invoices and the usage dashboard, **History** (billed as instant restore storage) is metered separately from regular **Storage**:

- **Storage**: Actual data size for root branches, or the minimum of accumulated changes or logical data size for child branches.
- **History**: WAL records retained within the history window.

> **Note**: The history window governs branch-level PITR and is distinct from the **deletion recovery period**, which allows undeleting an entire deleted project.

### Configuring the History Window

- **Console**: Navigate to **Settings** > **Postgres** > **History window**, adjust the slider, and click **Save**.
- **API**: Set `project.history_retention_seconds` via `PATCH`:

```bash
curl -X PATCH 'https://console.neon.tech/api/v2/projects/{project_id}' \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{
    "project": {
      "history_retention_seconds": 604800
    }
  }'
```

Common values for `history_retention_seconds`:

| Duration | `history_retention_seconds` |
| --- | --- |
| Disabled (no PITR or Time Travel) | `0` |
| 6 hours | `21600` |
| 1 day | `86400` |
| 7 days (recommended for production) | `604800` |
| 30 days | `2592000` |

> **Important**: Setting `history_retention_seconds` to `0` minimizes History storage cost, but **disables Instant restore and Time Travel completely**. For production workloads, Neon recommends extending the history window to **7 days** to protect against delayed detection of human or application errors and to satisfy retention requirements.
