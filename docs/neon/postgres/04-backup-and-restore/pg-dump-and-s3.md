---
title: "Manual and Automated pg_dump Backups to AWS S3"
category: "Backup & Restore"
lang: en
canonical: "./pg-dump-and-s3.md"
fetched_at: "2026-12-06"
sources:
  - title: "Backups with pg_dump"
    url: "https://neon.com/docs/manage/backup-pg-dump"
    last_updated: "2026-11-04"
  - title: "Automate pg_dump backups"
    url: "https://neon.com/docs/manage/backup-pg-dump-automate"
    last_updated: "2026-11-04"
  - title: "Create an S3 bucket to store Postgres backups"
    url: "https://neon.com/docs/manage/backups-aws-s3-backup-part-1"
    last_updated: "2026-06-05"
  - title: "Set up a GitHub Action to perform nightly Postgres backups"
    url: "https://neon.com/docs/manage/backups-aws-s3-backup-part-2"
    last_updated: "2026-11-04"
---

# Manual and Automated `pg_dump` Backups to AWS S3

> Languages: **English** | [简体中文](./pg-dump-and-s3.zh-CN.md)

## Manual Backups and Restores with `pg_dump` / `pg_restore`

> Source: [Backups with pg_dump](https://neon.com/docs/manage/backup-pg-dump) (updated 2026-11-04)

For accidental-delete recoveries within your project's history window, [Instant restore](./pitr-and-time-travel.md) is usually faster. Use `pg_dump` and `pg_restore` when you need:

- Off-platform redundancy or archival beyond your history window
- External copies for business continuity, disaster recovery, or compliance
- Region migrations or exporting to a different Postgres-compatible instance

> **Critical constraint**: Always use a **direct (unpooled) connection string** for both `pg_dump` and `pg_restore`. In the Neon Console **Connect** modal, deselect **Connection pooling** so the hostname does **not** include the `-pooler` suffix.

### Prerequisites and Client Installation

Verify your client version with `pg_dump -V`. Use the latest `pg_dump` and `pg_restore` binaries whose major version matches your Neon project's Postgres version.

| Platform | Installation Method |
| --- | --- |
| **macOS** | `brew install postgresql` (`pg_dump` and `pg_restore` added to `PATH`) |
| **Linux (Ubuntu/Debian)** | `sudo apt-get install postgresql-client` |
| **Windows** | Official PostgreSQL installer from `https://www.postgresql.org/download/windows/` (binaries in PostgreSQL `bin` directory) |
| **Docker** | `docker pull postgres` — verify with `docker run --rm postgres pg_dump --version` |

### Creating a Local Backup (`pg_dump`)

```bash
pg_dump -Fc -v -d "<neon_unpooled_connection_string>" -f <dump_file_name>
```

| Flag | Purpose |
| --- | --- |
| `-Fc` | Outputs a **custom-format archive** suitable for `pg_restore` (supports selective restore, e.g., single tables). |
| `-v` | Verbose mode to monitor dump progress. |
| `-d` | Target database libpq connection string (must be unpooled). |
| `-f <dump_file_name>` | Output archive file path (e.g., `mydatabase.bak`). |

### Restoring a Custom-Format Backup (`pg_restore`)

1. Create a target Neon project and create a database with the **same name** as the source database (e.g., `neondb`).
2. Retrieve the **unpooled** connection string for the target branch.
3. Run `pg_restore`:

```bash
pg_restore -v -d "<target_unpooled_connection_string>" <dump_file_name>
```

### End-to-End Cross-Project Example

```bash
cd mydump

# 1. Dump from source Neon project (unpooled connection string)
pg_dump -Fc -v \
  -d "postgresql://alex:AbC123dEf@ep-cool-darkness-123456.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require" \
  -f mydatabase.bak

# 2. Restore into destination Neon project (pre-created `neondb`, unpooled connection string)
pg_restore -v \
  -d "postgresql://alex:AbC123dEf@ep-dry-morning-a8vn5za2.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require" \
  mydatabase.bak
```

---

## Automated Nightly Backups to AWS S3 Overview

> Source: [Automate pg_dump backups](https://neon.com/docs/manage/backup-pg-dump-automate) (updated 2026-11-04)

While Neon Instant restore retains up to 30 days of history depending on your plan, long-term archival, disaster recovery, and compliance often require independent external backups with automated retention policies. The recommended two-part pipeline uses:

1. **AWS IAM OIDC + S3 bucket**: Short-lived federated credentials via GitHub Actions OIDC (no static AWS access keys) and a least-privilege S3 bucket policy.
2. **Scheduled GitHub Actions workflow**: Runs `pg_dump` nightly over an **unpooled** connection string (no `-pooler` suffix), compresses output with `gzip`, prunes `.gz` archives older than `RETENTION` days, and uploads to S3.

---

## Part 1: AWS IAM OIDC and S3 Bucket Setup

> Source: [Create an S3 bucket to store Postgres backups](https://neon.com/docs/manage/backups-aws-s3-backup-part-1) (updated 2026-06-05)

### AWS Prerequisites

An AWS user with permissions to manage IAM (create OIDC Identity Providers and IAM Roles) and S3 (create buckets and edit bucket policies) — typically `AdministratorAccess` or a custom IAM policy granting these privileges.

### 1. Create the GitHub OIDC Identity Provider

Navigate to **IAM** > **Access Management** > **Identity Providers** > **Add provider**:

- **Provider type**: `OpenID Connect`
- **Provider URL**: `https://token.actions.githubusercontent.com`
- **Audience**: `sts.amazonaws.com`

### 2. Create the IAM Role

Navigate to **IAM** > **Access Management** > **Roles** > **Create role**:

1. **Trusted entity type**: **Web Identity**.
2. **Identity Provider**: `token.actions.githubusercontent.com`.
3. **Audience**: `sts.amazonaws.com`, and configure the allowed GitHub organization/repository scope.
4. **Add permissions**: Skip (permissions are granted via the S3 bucket policy below).
5. **Name and create**: Give the role a descriptive name (e.g., `neon-s3-backup-github-actions`).

### 3. Create the S3 Bucket and Bucket Policy

Navigate to **S3** > **Buckets** > **Create bucket**:

- **Bucket type**: **General Purpose**.
- **Region**: Deploy the bucket in the **same AWS region as your Neon database** to minimize latency, reduce backup duration, and avoid cross-region transfer costs.

Under the bucket's **Permissions** tab, edit the **Bucket policy** to grant the IAM role `List`, `Get`, `Put`, and `Delete` permissions (replace the account ID, role name, and bucket name with your own):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": {
        "AWS": "arn:aws:iam::627917386332:role/neon-s3-backup-github-actions"
      },
      "Action": ["s3:ListBucket", "s3:GetObject", "s3:PutObject", "s3:DeleteObject"],
      "Resource": ["arn:aws:s3:::neon-s3-backup", "arn:aws:s3:::neon-s3-backup/*"]
    }
  ]
}
```

Record the following values for Part 2 GitHub Secrets:

- `AWS_ACCOUNT_ID`
- `S3_BUCKET_NAME` (e.g., `neon-s3-backup`)
- `IAM_ROLE` (e.g., `neon-s3-backup-github-actions`)

---

## Part 2: Scheduled GitHub Actions Workflow and Restore

> Source: [Set up a GitHub Action to perform nightly Postgres backups](https://neon.com/docs/manage/backups-aws-s3-backup-part-2) (updated 2026-11-04)

### Repository Secrets and Configuration

In your GitHub repository, navigate to **Settings** > **Secrets and variables** > **Actions** and add:

| Secret / Env Var | Source | Description |
| --- | --- | --- |
| `DATABASE_URL` | GitHub Secret (e.g., `secrets.ACME_CO_PROD`) | **Unpooled** Neon connection string (hostname must not contain `-pooler`). |
| `IAM_ROLE` | GitHub Secret | AWS IAM role name created in Part 1. |
| `AWS_ACCOUNT_ID` | GitHub Secret | 12-digit AWS account ID. |
| `S3_BUCKET_NAME` | GitHub Secret | Target S3 bucket name. |
| `RETENTION` | Inline `env` (e.g., `7`) | Number of days to retain `.gz` backups before deletion. |
| `AWS_REGION` | Inline `env` (e.g., `'us-east-1'`) | AWS region of the S3 bucket (match database region). |
| `PG_VERSION` | Inline `env` (e.g., `'17'`) | Postgres major version matching your Neon project. |

### Workflow Definition

Create `.github/workflows/<database-name>-backup.yml` (for example, `.github/workflows/acme-co-prod-backup.yml`). The workflow `name` is also used as the S3 folder prefix via `${{ github.workflow }}`.

```yml
name: acme-co-prod-backup

on:
  schedule:
    - cron: '0 5 * * *' # Runs at midnight EST (us-east-1)
  workflow_dispatch:

jobs:
  db-backup:
    runs-on: ubuntu-latest

    permissions:
      id-token: write

    env:
      RETENTION: 7
      DATABASE_URL: ${{ secrets.ACME_CO_PROD }}
      IAM_ROLE: ${{ secrets.IAM_ROLE }}
      AWS_ACCOUNT_ID: ${{ secrets.AWS_ACCOUNT_ID }}
      S3_BUCKET_NAME: ${{ secrets.S3_BUCKET_NAME }}
      AWS_REGION: 'us-east-1'
      PG_VERSION: '17'

    steps:
      - name: Install PostgreSQL
        run: |
          sudo apt update
          yes '' | sudo /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh
          sudo apt install -y postgresql-${{ env.PG_VERSION }}

      - name: Set PostgreSQL binary path
        run: echo "POSTGRES=/usr/lib/postgresql/${{ env.PG_VERSION }}/bin" >> $GITHUB_ENV

      - name: Configure AWS credentials
        uses: aws-actions/configure-aws-credentials@v4
        with:
          role-to-assume: arn:aws:iam::${{ env.AWS_ACCOUNT_ID }}:role/${{ env.IAM_ROLE }}
          aws-region: ${{ env.AWS_REGION }}

      - name: Set file, folder and path variables
        run: |
          GZIP_NAME="$(date +'%B-%d-%Y@%H:%M:%S').sql.gz"
          FOLDER_NAME="${{ github.workflow }}"
          UPLOAD_PATH="s3://${{ env.S3_BUCKET_NAME }}/${FOLDER_NAME}/${GZIP_NAME}"

          echo "GZIP_NAME=${GZIP_NAME}" >> $GITHUB_ENV
          echo "FOLDER_NAME=${FOLDER_NAME}" >> $GITHUB_ENV
          echo "UPLOAD_PATH=${UPLOAD_PATH}" >> $GITHUB_ENV

      - name: Create folder if it doesn't exist
        run: |
          if ! aws s3api head-object --bucket ${{ env.S3_BUCKET_NAME }} --key "${{ env.FOLDER_NAME }}/" 2>/dev/null; then
            aws s3api put-object --bucket ${{ env.S3_BUCKET_NAME }} --key "${{ env.FOLDER_NAME }}/"
          fi

      - name: Run pg_dump
        run: |
          set -o pipefail
          : "${DATABASE_URL:?DATABASE_URL secret is not set}"
          "${POSTGRES}/pg_dump" "$DATABASE_URL" | gzip > "$GZIP_NAME"

      - name: Empty bucket of old files
        run: |
          THRESHOLD_DATE=$(date -d "-${{ env.RETENTION }} days" +%Y-%m-%dT%H:%M:%SZ)
          aws s3api list-objects --bucket ${{ env.S3_BUCKET_NAME }} --prefix "${{ env.FOLDER_NAME }}/" --query "Contents[?LastModified<'${THRESHOLD_DATE}'] | [?ends_with(Key, '.gz')].{Key: Key}" --output text | while read -r file; do
            aws s3 rm "s3://${{ env.S3_BUCKET_NAME }}/${file}"
          done

      - name: Upload to bucket
        run: |
          aws s3 cp "${{ env.GZIP_NAME }}" "${{ env.UPLOAD_PATH }}" --region ${{ env.AWS_REGION }}
```

### Key Implementation Details

- **OIDC permission**: `permissions: id-token: write` allows `aws-actions/configure-aws-credentials@v4` to exchange GitHub's OIDC JWT for temporary AWS STS credentials.
- **Triggering**: `schedule` uses POSIX cron syntax (`0 5 * * *` = midnight EST), and `workflow_dispatch` enables manual runs from the GitHub UI.
- **Fail-safe dump step**: Explicitly setting `set -o pipefail` ensures a `pg_dump` failure fails the job rather than being masked by a `0` exit code from `gzip`. The `: "${DATABASE_URL:?DATABASE_URL secret is not set}"` guard fails fast if the secret is missing.
- **Retention pruning (optional step)**: Computes `THRESHOLD_DATE` (`RETENTION` days ago in UTC ISO-8601) and deletes matching `.gz` objects under `${FOLDER_NAME}/` before uploading the new archive (e.g., `February-20-2025@07:53:02.sql.gz`).

### Restoring from an Automated S3 Backup

Because the workflow produces a **gzip-compressed plain SQL dump** (`.sql.gz`), restore it with **`psql`**, **not** `pg_restore`, into a new, empty database (such as one in a new Neon project):

```bash
aws s3 cp "s3://<bucket>/<folder>/<file>.sql.gz" .
gunzip -c <file>.sql.gz | psql "<target_unpooled_connection_string>"
```

If you need `pg_restore` capabilities (for example, restoring a single table selectively), update the workflow's dump step to use `pg_dump -Fc` and restore with `pg_restore` as shown in [Restoring a Custom-Format Backup (`pg_restore`)](#restoring-a-custom-format-backup-pg_restore).
