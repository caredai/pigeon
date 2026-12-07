---
title: "使用 pg_dump 手动备份与自动化 S3 备份"
category: "Backup & Restore"
lang: zh-CN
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

# 使用 `pg_dump` 手动备份与自动化 S3 备份

> 语言：[English](./pg-dump-and-s3.md) | **简体中文**

## 使用 `pg_dump` / `pg_restore` 手动备份与恢复

> 来源：[Backups with pg_dump](https://neon.com/docs/manage/backup-pg-dump)（更新于 2026-11-04）

对于项目历史窗口内的误删恢复，使用 [Instant restore](./pitr-and-time-travel.zh-CN.md) 通常更快。在以下场景中应使用 `pg_dump` 与 `pg_restore`：

- 需要跨平台冗余或超出历史窗口的长期归档
- 满足业务连续性、灾难恢复或合规审计所需的外部独立副本
- 跨区域迁移或导出至其他兼容 Postgres 的数据库实例

> **关键约束**：执行 `pg_dump` 和 `pg_restore` 时，必须始终使用**直连（unpooled）连接字符串**。在 Neon Console 的 **Connect** 弹窗中取消勾选 **Connection pooling**，确保主机名**不包含** `-pooler` 后缀。

### 前置条件与客户端安装

运行 `pg_dump -V` 检查客户端版本。建议使用最新版本的 `pg_dump` 和 `pg_restore`，并确保客户端主版本与 Neon 项目的 Postgres 版本一致。

| 平台 | 安装方式 |
| --- | --- |
| **macOS** | `brew install postgresql`（自动将 `pg_dump` 和 `pg_restore` 加入 `PATH`） |
| **Linux (Ubuntu/Debian)** | `sudo apt-get install postgresql-client` |
| **Windows** | 通过 `https://www.postgresql.org/download/windows/` 安装官方 PostgreSQL（工具位于 `bin` 目录） |
| **Docker** | `docker pull postgres` — 可运行 `docker run --rm postgres pg_dump --version` 验证 |

### 创建本地备份（`pg_dump`）

```bash
pg_dump -Fc -v -d "<neon_unpooled_connection_string>" -f <dump_file_name>
```

| 参数 | 作用 |
| --- | --- |
| `-Fc` | 输出**自定义格式归档（custom-format archive）**，供 `pg_restore` 使用（支持按表选择性恢复）。 |
| `-v` | 启用详细输出（verbose）模式以监控导出进度。 |
| `-d` | 目标数据库的 libpq 连接字符串（必须为直连 unpooled）。 |
| `-f <dump_file_name>` | 导出归档文件名（例如 `mydatabase.bak`）。 |

### 恢复自定义格式备份（`pg_restore`）

1. 创建一个新的 Neon 项目，并在其中创建与源数据库**同名**的数据库（例如 `neondb`）。
2. 获取目标分支的**直连（unpooled）**连接字符串。
3. 运行 `pg_restore`：

```bash
pg_restore -v -d "<target_unpooled_connection_string>" <dump_file_name>
```

### 跨项目端到端示例

```bash
cd mydump

# 1. 从源 Neon 项目导出（使用直连连接字符串）
pg_dump -Fc -v \
  -d "postgresql://alex:AbC123dEf@ep-cool-darkness-123456.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require" \
  -f mydatabase.bak

# 2. 恢复至目标 Neon 项目（预先创建的 `neondb`，使用直连连接字符串）
pg_restore -v \
  -d "postgresql://alex:AbC123dEf@ep-dry-morning-a8vn5za2.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require" \
  mydatabase.bak
```

---

## 自动化每晚备份至 AWS S3 概览

> 来源：[Automate pg_dump backups](https://neon.com/docs/manage/backup-pg-dump-automate)（更新于 2026-11-04）

尽管 Neon Instant restore 可根据套餐保留最长 30 天历史记录，但长期归档、灾难恢复和监管合规通常需要独立存储在外部系统且具备自动清理策略的备份文件。官方推荐的两阶段流水线包括：

1. **AWS IAM OIDC + S3 存储桶**：通过 GitHub Actions OIDC 获取短期联合凭证（无需静态 AWS Access Key），并配置最小权限的 S3 存储桶策略。
2. **定时 GitHub Actions 工作流**：每晚通过**直连（unpooled）**连接字符串（不含 `-pooler` 后缀）执行 `pg_dump`，经 `gzip` 压缩后清理超过 `RETENTION` 天的旧 `.gz` 归档，并将新备份上传至 S3。

---

## 第一部分：AWS IAM OIDC 与 S3 存储桶配置

> 来源：[Create an S3 bucket to store Postgres backups](https://neon.com/docs/manage/backups-aws-s3-backup-part-1)（更新于 2026-06-05）

### AWS 前置权限

需要具备管理 IAM（创建 OIDC 身份提供商和 IAM 角色）及 S3（创建存储桶并修改存储桶策略）权限的 AWS 用户——通常需要 `AdministratorAccess` 或包含相应权限的自定义 IAM 策略。

### 1. 创建 GitHub OIDC 身份提供商

进入 **IAM** > **Access Management** > **Identity Providers** > **Add provider**：

- **Provider type**：`OpenID Connect`
- **Provider URL**：`https://token.actions.githubusercontent.com`
- **Audience**：`sts.amazonaws.com`

### 2. 创建 IAM 角色

进入 **IAM** > **Access Management** > **Roles** > **Create role**：

1. **Trusted entity type**：选择 **Web Identity**。
2. **Identity Provider**：选择 `token.actions.githubusercontent.com`。
3. **Audience**：选择 `sts.amazonaws.com`，并按需填写允许的 GitHub 组织/仓库信息。
4. **Add permissions**：跳过此步（访问权限将通过下方 S3 存储桶策略授予）。
5. **命名并创建**：指定清晰的辨识名称（例如 `neon-s3-backup-github-actions`）。

### 3. 创建 S3 存储桶与存储桶策略

进入 **S3** > **Buckets** > **Create bucket**：

- **Bucket type**：**General Purpose**。
- **Region**：强烈建议将存储桶部署在**与 Neon 数据库相同的 AWS 区域**，以降低延迟、缩短备份耗时并避免跨区域流量费用。

在存储桶的 **Permissions** 标签页中编辑 **Bucket policy**，为上述 IAM 角色授予 `List`、`Get`、`Put`、`Delete` 权限（将账号 ID、角色名与存储桶名替换为实际值）：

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

记录以下三个值，供第二部分配置 GitHub Secrets 使用：

- `AWS_ACCOUNT_ID`
- `S3_BUCKET_NAME`（例如 `neon-s3-backup`）
- `IAM_ROLE`（例如 `neon-s3-backup-github-actions`）

---

## 第二部分：定时 GitHub Actions 工作流与恢复

> 来源：[Set up a GitHub Action to perform nightly Postgres backups](https://neon.com/docs/manage/backups-aws-s3-backup-part-2)（更新于 2026-11-04）

### 仓库 Secrets 与环境变量

在 GitHub 仓库的 **Settings** > **Secrets and variables** > **Actions** 中添加以下配置：

| Secret / 环境变量 | 来源 | 说明 |
| --- | --- | --- |
| `DATABASE_URL` | GitHub Secret（如 `secrets.ACME_CO_PROD`） | **直连（unpooled）**Neon 连接字符串（主机名不可包含 `-pooler`）。 |
| `IAM_ROLE` | GitHub Secret | 第一部分创建的 AWS IAM 角色名称。 |
| `AWS_ACCOUNT_ID` | GitHub Secret | 12 位 AWS 账号 ID。 |
| `S3_BUCKET_NAME` | GitHub Secret | 目标 S3 存储桶名称。 |
| `RETENTION` | 内联 `env`（如 `7`） | `.gz` 备份文件在被自动删除前的保留天数。 |
| `AWS_REGION` | 内联 `env`（如 `'us-east-1'`） | S3 存储桶所在 AWS 区域（建议与数据库同区域）。 |
| `PG_VERSION` | 内联 `env`（如 `'17'`） | 与 Neon 项目一致的 Postgres 主版本号。 |

### 工作流配置

创建 `.github/workflows/<database-name>-backup.yml`（例如 `.github/workflows/acme-co-prod-backup.yml`）。工作流 `name` 同时会通过 `${{ github.workflow }}` 作为 S3 存储桶内的目录前缀。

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

### 关键实现细节

- **OIDC 权限**：`permissions: id-token: write` 允许 `aws-actions/configure-aws-credentials@v4` 使用 GitHub OIDC JWT 换取 AWS STS 临时凭证。
- **触发方式**：`schedule` 采用 POSIX cron 语法（`0 5 * * *` 对应 EST 午夜），`workflow_dispatch` 支持在 GitHub UI 中手动触发。
- **导出步骤容错**：显式设置 `set -o pipefail` 可确保 `pg_dump` 失败时直接让步骤失败，避免被 `gzip` 的 `0` 退出码掩盖；`: "${DATABASE_URL:?DATABASE_URL secret is not set}"` 会在 Secret 缺失时立即中止并报错。
- **过期清理（可选步骤）**：计算 `RETENTION` 天前的 UTC ISO-8601 时间戳 `THRESHOLD_DATE`，删除 `${FOLDER_NAME}/` 目录下早于该时间的 `.gz` 文件，再上传新归档（文件名示例：`February-20-2025@07:53:02.sql.gz`）。

### 从自动化 S3 备份恢复

由于该工作流生成的是 **gzip 压缩的纯文本 SQL 导出文件**（`.sql.gz`），恢复时应使用 **`psql`** 而**非** `pg_restore`，并将其导入至一个新的空数据库（例如新建 Neon 项目中的数据库）：

```bash
aws s3 cp "s3://<bucket>/<folder>/<file>.sql.gz" .
gunzip -c <file>.sql.gz | psql "<target_unpooled_connection_string>"
```

如需使用 `pg_restore` 的能力（例如仅恢复单张表），可将工作流中的导出命令修改为 `pg_dump -Fc`，并参照[恢复自定义格式备份（`pg_restore`）](#恢复自定义格式备份pg_restore)进行恢复。
