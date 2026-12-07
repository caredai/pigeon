---
title: "Neon Twin 与数据脱敏"
category: "Branching"
lang: zh-CN
canonical: "./twin-and-anonymization.md"
fetched_at: "2026-12-06"
sources:
  - title: "Create a Neon Twin"
    url: "https://neon.com/docs/guides/neon-twin-intro"
    last_updated: "2026-11-13"
  - title: "Full Twin with pg_dump and pg_restore"
    url: "https://neon.com/docs/guides/neon-twin-full-pg-dump-restore"
    last_updated: "2026-11-13"
  - title: "Partial Twin with pg_dump, pg_restore, and psql"
    url: "https://neon.com/docs/guides/neon-twin-partial-pg-dump-restore"
    last_updated: "2026-11-13"
  - title: "Data anonymization"
    url: "https://neon.com/docs/workflows/data-anonymization"
    last_updated: "2026-11-20"
  - title: "Data anonymization API reference"
    url: "https://neon.com/docs/workflows/data-anonymization-api"
    last_updated: "2026-11-10"
  - title: "Data anonymization with GitHub Actions"
    url: "https://neon.com/docs/workflows/data-anonymization-github-actions"
    last_updated: "2026-11-20"
---

# Neon Twin 与数据脱敏

> 语言：[English](./twin-and-anonymization.md) | **简体中文**

## Neon Twin 概述

> 来源：[Create a Neon Twin](https://neon.com/docs/guides/neon-twin-intro)（更新于 2026-11-13）

**Neon Twin** 是托管在 Neon 上的外部生产或预发数据库的全量或部分克隆。它将开发与测试负载从生产库中剥离，通过定时任务或 PR 合并工作流保持自动同步，并支持开发者基于 Twin 瞬时创建隔离的 Neon 分支。

| 模式 | 同步范围 | 核心机制 | 适用场景 |
| :--- | :--- | :--- | :--- |
| **Full Twin（全量）** | 完整 schema 及全部行数据 | `pg_dump -Fc` + `pg_restore` | 需要完整生产数据保真度的工作流 |
| **Partial Twin（部分）** | 完整 schema + 指定表的行子集 | `pg_dump --schema-only` + `psql \copy` + `pg_restore --schema-only` | 生产库体量庞大、开发/测试仅需轻量数据切片的场景 |

---

## Full Twin 与 Partial Twin 工作流

### Full Twin（`pg_dump` 与 `pg_restore`）

> 来源：[Full Twin with pg_dump and pg_restore](https://neon.com/docs/guides/neon-twin-full-pg-dump-restore)（更新于 2026-11-13）

- **连接字符串**：指向 Neon 时，`PROD_DATABASE_URL` 和 `DEV_DATABASE_URL` 必须使用**非池化（unpooled）**连接字符串，切勿通过池化连接运行 `pg_dump`。
- **Postgres 版本**：`PG_VERSION` 必须与生产数据库主版本相同或更新（`pg_dump` 拒绝导出主版本高于自身的服务器）。
- **核心参数**：
  - `pg_dump`：`-Fc`（自定义归档格式）、`-f`（输出文件路径）。
  - `pg_restore`：`--clean`（重建前删除已有对象）、`--if-exists`（避免删除不存在对象时报错）、`--no-owner`（忽略原属主，由执行恢复的用户拥有）、`--no-acl`（跳过 `GRANT`/`REVOKE` 权限语句）、`-d`（目标数据库）。

```yaml
# 核心 GitHub Actions 模式（.github/workflows/create-neon-twin.yml）
on:
  schedule:
    - cron: '0 0 * * *'
  pull_request:
    types: [closed]
    branches: [main]
  workflow_dispatch:

jobs:
  dump-and-restore:
    runs-on: ubuntu-latest
    concurrency:
      group: 'dump-and-restore'
      cancel-in-progress: true
    if: |
      github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' ||
      (github.event_name == 'pull_request' && github.event.pull_request.merged == true)
    steps:
      # 安装 postgresql-${PG_VERSION} 并设置 POSTGRES=/usr/lib/postgresql/${PG_VERSION}/bin
      - name: Dump and restore data
        run: |
          $POSTGRES/pg_dump -Fc -f "${{ github.workspace }}/dump-file.bak" "${{ env.PROD_DATABASE_URL }}"
          $POSTGRES/pg_restore --clean --no-owner --no-acl --if-exists \
            -d "${{ env.DEV_DATABASE_URL }}" "${{ github.workspace }}/dump-file.bak"
```

- **任务时长限制**：GitHub 托管 Runner 单个 Job 上限为 **6 小时**；若导出/恢复耗时超过 6 小时，请改用自托管 Runner（self-hosted runners）。

### Partial Twin（`pg_dump`、`pg_restore` 与 `psql`）

> 来源：[Partial Twin with pg_dump, pg_restore, and psql](https://neon.com/docs/guides/neon-twin-partial-pg-dump-restore)（更新于 2026-11-13）

Partial Twin 将 schema 导出与选择性 CSV 行提取分离：

1. 仅导出 schema：`pg_dump -Fc --schema-only -f all-schema.bak "$PROD_DATABASE_URL"`。
2. 通过 `psql -c "\copy (SELECT ...) TO 'subset.csv' WITH CSV HEADER"` 提取行子集。
3. 重置目标库 `public` schema（`DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;`）。
4. 仅恢复 schema：`pg_restore --clean --no-owner --no-acl --if-exists --schema-only -d "$DEV_DATABASE_URL" all-schema.bak`。
5. 通过 `psql -c "\copy public.<table> FROM 'subset.csv' WITH CSV HEADER"` 导入 CSV 子集。

**多表外键完整性**：对存在外键关系的表提取子集时（如 `transactions` 引用 `products.product_id` 与 `users.user_id`），需过滤父表确保所有被引用的键均包含在导出结果中，并**先恢复父表再恢复子表**：

```bash
# 导出保持外键引用一致的父子表子集
psql "$PROD_DATABASE_URL" -c "\copy (SELECT * FROM products ORDER BY product_id DESC LIMIT 50) TO 'products.csv' WITH CSV HEADER"
psql "$PROD_DATABASE_URL" -c "\copy (SELECT * FROM transactions WHERE product_id IN (SELECT product_id FROM products ORDER BY product_id DESC LIMIT 10)) TO 'transactions.csv' WITH CSV HEADER"
psql "$PROD_DATABASE_URL" -c "\copy (SELECT * FROM users WHERE user_id IN (SELECT user_id FROM transactions WHERE product_id IN (SELECT product_id FROM products ORDER BY product_id DESC LIMIT 10))) TO 'users.csv' WITH CSV HEADER"

# 先恢复父表，再恢复子表
psql "$DEV_DATABASE_URL" -c "\copy public.users FROM 'users.csv' WITH CSV HEADER"
psql "$DEV_DATABASE_URL" -c "\copy public.products FROM 'products.csv' WITH CSV HEADER"
psql "$DEV_DATABASE_URL" -c "\copy public.transactions FROM 'transactions.csv' WITH CSV HEADER"
```

Partial Twin 与 Full Twin 具有相同的非池化连接要求、`PG_VERSION` 规则、PR 合并并发控制及 6 小时 GitHub Actions Job 时长限制。

---

## 数据脱敏（静态脱敏）

> 来源：[Data anonymization](https://neon.com/docs/workflows/data-anonymization)（更新于 2026-11-20）

> **Beta**：数据脱敏处于 Beta 阶段，目前仅支持 **Postgres 14 至 18**（因 `anon` 扩展尚未支持 PG 19，**暂不支持 Postgres 19**）。

脱敏分支基于 **PostgreSQL Anonymizer**（`anon`）扩展实现**静态脱敏（static masking）**，在分支副本中永久替换个人敏感信息（PII），同时保持父分支数据不变。

- **静态脱敏语义**：数据在执行脱敏时被永久改写。重复运行脱敏会作用于分支上**已脱敏的数据**，而非父分支的新鲜数据；如需重新拉取生产最新数据，请创建新的脱敏分支。
- **多接口互通**：可通过 **Console**、**REST API** 或 **SQL**（`SECURITY LABEL`）定义和读取规则，三者完全等价并互通。Console 提供常用脱敏函数下拉列表，并以文本形式显示和保留通过 API/SQL 定义的自定义表达式。
- **SQL 规则管理**（需分支先达到 `anonymized` 状态，修改规则后再通过 Console 或 API 触发脱敏）：
  ```sql
  -- 添加或更新脱敏规则
  SECURITY LABEL FOR anon ON COLUMN users.email
  IS 'MASKED WITH FUNCTION anon.dummy_free_email()';

  -- 移除脱敏规则
  SECURITY LABEL FOR anon ON COLUMN users.email IS NULL;

  -- 查询所有已生效规则（涵盖 Console、API 与 SQL 创建的规则）
  SELECT relnamespace, relname, attname, masking_function, masking_value
  FROM anon.pg_masking_rules
  ORDER BY relname, attname;
  ```

### 约束与限制

- **脱敏期间不可用**：脱敏任务执行期间分支无法接受连接。
- **受限操作**：脱敏分支**不支持**从父分支重置（reset from parent）、恢复（restore）或删除 `read_write` 端点。
- **外键约束**：外键列**不能**直接脱敏。应对其引用的主键列配置脱敏规则；Neon 会在脱敏期间临时将外键约束调整为级联更新，完成后自动恢复原状。
- **唯一约束**：脱敏尚不能完全强制执行所有数据库约束。对带唯一约束的邮箱列，建议使用 **Random Unique Email**（API 表达式：`pg_catalog.concat(anon.dummy_uuidv4(), '@example.com')`）。
- **过期默认行为差异**：Console 创建时默认勾选 1 天自动删除；API 创建的脱敏分支默认无过期时间。

---

## 数据脱敏 REST API

> 来源：[Data anonymization API reference](https://neon.com/docs/workflows/data-anonymization-api)（更新于 2026-11-10）

基础地址：`https://console.neon.tech/api/v2`，认证头：`Authorization: Bearer $NEON_API_KEY`。

| 方法与路径 | 用途与关键行为 |
| :--- | :--- |
| `POST /projects/{project_id}/branch_anonymized` | 创建脱敏分支，支持传入 `masking_rules` 和 `start_anonymization: true`。响应包含 `restricted_actions`（`restore`、`delete-rw-endpoint`）以及 `enabled_libraries: ["anon"]`。 |
| `GET /projects/{project_id}/branches/{branch_id}/anonymized_status` | 轮询脱敏状态：`created`、`initialized`、`initialization_error`、`anonymizing`、`anonymized`、`error`（含 `status_message` 及失败时的 `failed_at`）。 |
| `POST /projects/{project_id}/branches/{branch_id}/anonymize` | 对处于 `initialized`、`error` 或 `anonymized` 状态的分支启动或重新执行脱敏。 |
| `GET /projects/{project_id}/branches/{branch_id}/masking_rules` | 获取分支上的全部脱敏规则（无论通过 Console、API 还是 SQL 创建）。 |
| `PATCH /projects/{project_id}/branches/{branch_id}/masking_rules` | **原子替换全部规则**（新增规则时必须一并传入所有现有规则）。更新后需调用 `POST .../anonymize` 生效。 |

`masking_rules` 中每条规则均需指定 `database_name`、`schema_name`、`table_name`、`column_name`，并从以下两项中**二选一**：

- `masking_function`：动态 Postgres 表达式，可组合 `anon.*` 与 `pg_catalog.*` 函数（如 `anon.random_int_between(25,65)` 或 `pg_catalog.concat(anon.dummy_uuidv4(), '@example.com')`）。
- `masking_value`：静态字面量（如 `'REDACTED'`、`0`、`NULL`）。

```bash
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branch_anonymized" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "masking_rules": [
      {
        "database_name": "neondb",
        "schema_name": "public",
        "table_name": "users",
        "column_name": "email",
        "masking_function": "pg_catalog.concat(anon.dummy_uuidv4(), '\''@example.com'\'')"
      }
    ],
    "start_anonymization": true
  }'
```

---

## 使用 GitHub Actions 自动化数据脱敏

> 来源：[Data anonymization with GitHub Actions](https://neon.com/docs/workflows/data-anonymization-github-actions)（更新于 2026-11-20）

在 `neondatabase/create-branch-action@v6` 中传入 `masking_rules` JSON 数组，即可在 Pull Request 触发时一步创建脱敏分支（要求项目运行 Postgres 14–18，并配置 `NEON_PROJECT_ID` 与 `NEON_API_KEY` secrets；Neon GitHub 集成可自动配置这两个密钥）。

> **说明**：`masking_rules` 仅用于创建**新的**脱敏分支，无法应用于已有分支。

```yaml
# .github/workflows/create-anon-branch.yml
on:
  pull_request:
    types: [opened, reopened]

jobs:
  create-anon-branch:
    runs-on: ubuntu-latest
    steps:
      - uses: neondatabase/create-branch-action@v6
        id: create-branch
        with:
          project_id: ${{ secrets.NEON_PROJECT_ID }}
          branch_name: anon-pr-${{ github.event.number }}
          api_key: ${{ secrets.NEON_API_KEY }}
          masking_rules: |
            [
              {
                "database_name": "neondb",
                "schema_name": "public",
                "table_name": "users",
                "column_name": "email",
                "masking_function": "anon.dummy_free_email()"
              }
            ]
```

建议配套一个监听 `pull_request`（`types: closed`）的清理工作流，使用 `neondatabase/delete-branch-action@v3` 删除对应的 `branch: anon-pr-${{ github.event.number }}`。
