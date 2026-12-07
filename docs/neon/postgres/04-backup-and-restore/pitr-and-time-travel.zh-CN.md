---
title: "时间点恢复（PITR）、Time Travel 与历史窗口"
category: "Backup & Restore"
lang: zh-CN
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

# 时间点恢复（PITR）、Time Travel 与历史窗口

> 语言：[English](./pitr-and-time-travel.md) | **简体中文**

## 备份策略概览

> 来源：[Backups](https://neon.com/docs/postgres/backup-restore/backups)（更新于 2026-11-04）

Neon 支持三种互补的备份策略，可根据恢复速度、保留周期和合规要求单独或组合使用：

| 策略 | 机制 | 保留时长 | 适用场景 |
| --- | --- | --- | --- |
| **Instant restore（PITR）** | 按项目持续保留 WAL 变更历史 | 最高 6 小时（Free）、7 天（Launch）或 30 天（Scale） | 无需额外工具，在异常事件后快速恢复 Postgres 与 Managed Better Auth（`neon_auth`）数据 |
| **手动 `pg_dump` / `pg_restore`** | 使用标准 Postgres 逻辑导出/恢复工具生成本地归档 | 用户自行管理 | 跨平台冗余、业务连续性、灾难恢复、合规审计，或迁移至其他 Postgres 实例 |
| **自动化 `pg_dump` 至 S3** | 通过定时 GitHub Actions 运行 `pg_dump` 并将 `.sql.gz` 归档上传至 AWS S3 | S3 中可配置保留清理脚本 | 超出 PITR 历史窗口的周期性长期归档与自动过期清理 |

采用 Instant restore 时，唯一必需的配置是设置项目的**历史窗口（History window）**（延长保留时间会增加存储用量）。关于 `pg_dump` 与自动化 S3 备份流程，请参阅[使用 `pg_dump` 手动备份与自动化 S3 备份](./pg-dump-and-s3.zh-CN.md)。

---

## Instant Restore（分支恢复 / PITR）

> 来源：[Instant restore](https://neon.com/docs/postgres/backup-restore/branch-restore)（更新于 2026-11-06）

Instant restore（时间点恢复，PITR）可将 Neon 的根分支（root branch）或子分支（child branch）恢复至其自身历史或其他分支历史中的任意先前状态，支持使用 RFC 3339 时间戳（精确至**毫秒级**）或精确的**日志序列号（LSN）**。在执行恢复前，可使用 **Time Travel Assist** 对目标时间点执行只读查询，并借助 **Schema Diff** 并排对比分支的 schema 差异。

### Instant Restore 内部工作原理

发起恢复操作时，Neon 会自动执行以下步骤：

1. 将所选时间戳映射到共享预写日志（WAL）记录中对应的 LSN，并构建一个时间点分支。
2. 目标分支保留其原有的 **branch ID、名称和计算节点（compute）**，因此连接字符串保持不变，同时数据被替换为目标恢复点的状态。
3. 恢复前的分支状态会自动保存至一个名为 `{branch_name}_old_{head_timestamp}` 的备份分支中。
4. 已恢复分支的父分支指针会更新为当前恢复数据的来源分支。

### 行为保障与作用范围

- **完全覆盖而非合并**：恢复操作会完整替换整个数据库时间线。分支上的所有 Postgres 数据与 schema——**包括存储在 `neon_auth` schema 中的 Managed Better Auth 数据**——都会被历史状态覆盖，目标恢复点之后的所有变更将被排除。无法在恢复时排除 `neon_auth`，但自动创建的备份分支仍保留恢复前的认证状态。
- **不包含非数据库服务**：Object Storage 和 Functions 不属于数据库时间线，Instant restore **不会**回滚其内容（这与 *Reset from parent* 不同，后者会将分支的 Object Storage 重置为父分支的当前状态）。
- **作用于分支上的所有数据库**：一个 Neon 分支可以包含多个数据库，恢复分支会同时恢复该分支上的**所有数据库**。恢复操作通常耗时数秒。Neon 建议每个代码仓库对应一个独立的 Neon 项目，而不是在单个项目中创建过多数据库。
- **连接短暂中断**：恢复期间，目标分支的现有连接会被短暂中断，但连接参数不变，恢复完成后应用程序可自动重新建立连接。

### 对根分支（Root Branch）的影响

恢复操作可能改变分支是否仍为根分支，这一点非常关键，因为**快照（snapshots）和备份计划（backup schedules）仅支持根分支**：

| 恢复场景 | 恢复后的目标分支类型 | 生成的备份分支 |
| --- | --- | --- |
| 从**自身历史**恢复**根分支** | 仍为**根分支** | 根分支 |
| 从**其他分支**恢复**根分支** | 变为源分支的**子分支**（不再支持快照与备份计划） | 保存原始数据的根分支 |
| 恢复**子分支** | 仍为**子分支** | 备份分支（若已保留） |

> **警告**：如果生产根分支依赖快照或备份计划，请勿通过从其他分支恢复的方式向其导入数据——恢复后生产分支将不再是根分支。

### 执行 Instant Restore

#### Neon Console

进入 **Postgres database** > **Backup & Restore** > **Restore from history**（在 Console 的 Backup & Restore 页面中，作为恢复来源的分支必须是根分支）：

- **从自身历史恢复**：选择目标 **Branch to restore** → 切换至 **From history** 标签页 → 选择时间戳或切换为 LSN → 点击 **Next** → 核对确认信息 → 点击 **Restore**。
- **从其他分支恢复**：选择目标分支 → 切换至 **From another branch** 标签页 → 选择源分支（默认启用 **Restore from latest data (head)**；关闭后可选择历史时间戳或 LSN）→ 点击 **Next** → 点击 **Restore**。

#### Neon CLI

```bash
neon branches restore <target id|name> <source id|name @ timestamp|lsn>
```

省略 `@timestamp|lsn` 时默认恢复至源分支最新数据（`HEAD`）。时间戳采用 RFC 3339 格式。

```bash
# 将分支恢复至自身历史中的指定时间戳（使用 ^self 时必须指定 --preserve-under-name）
neon branches restore development ^self@2024-01-01T00:00:00Z --preserve-under-name development_old

# 将子分支恢复至父分支的最新状态（^parent）
neon branches restore development ^parent

# 将分支恢复至另一分支的指定 LSN
neon branches restore development production@0/12345
```

#### Neon REST API

```bash
POST /projects/{project_id}/branches/{branch_id_to_restore}/restore
```

| 参数 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `source_branch_id` | `string` | 是 | 源分支 ID。省略 `source_timestamp` 和 `source_lsn` 表示恢复至 `HEAD`。从自身历史恢复（`source_branch_id` 等于目标分支 ID）时，必须同时提供时间标识（`source_timestamp` 或 `source_lsn`）**以及** `preserve_under_name`。 |
| `source_lsn` | `string` | 否 | 源分支上的目标 LSN。 |
| `source_timestamp` | `string` | 否 | 源分支上的目标时间点，RFC 3339 格式。 |
| `preserve_under_name` | `string` | 否 | 用于保存恢复前状态的备份分支名称。当分支存在子分支（所有子分支将迁移至该新备份分支下）或从自身历史恢复时为**必填**。 |

示例 — 将分支恢复至自身历史时间点并创建备份分支：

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

示例 — 将分支重置为另一分支的最新状态（`HEAD`）：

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

示例 — 将分支恢复至另一分支的历史时间点：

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

如需回滚恢复操作，可再次执行 Instant restore 并选择该备份分支作为源分支（备份分支本身不是父分支）。

### 备份分支管理、计费与限制

- **备份分支命名**：格式为 `{branch_name}_old_{head_timestamp}`，显示在 **Branches** 页面中。
- **删除规则**：除以下两种情况外，均可在 **Branches** 页面直接删除备份分支：
  1. 该备份分支是项目中**仅存的最后一个根分支**（例如将根分支从某个子分支恢复后可能出现此情况）。
  2. 该备份分支**下挂有子分支**。
- **释放不可删除备份分支的存储空间**：通过 Neon SQL Editor 或 `psql` 连接至该备份分支并删除其中的数据库或表（操作前务必确认所连分支正确）。对于计划保留的备份分支，可为其名称添加 `z` 前缀使其排列在列表底部。
- **计费说明**：备份分支会计入总分支数并产生存储费用，但**不挂载计算节点**，因此不产生计算费用。
- **已知限制**：
  - 将根分支从其他分支恢复后，该分支会变为子分支（失去快照和备份计划能力）。
  - Instant restore（PITR）目前**不支持从快照恢复创建的分支**；尝试执行会返回错误：`restore from snapshot on target branch is still ongoing`。

---

## Time Travel 与 Time Travel Assist

> 来源：[Time Travel](https://neon.com/docs/postgres/backup-restore/time-travel-assist)（更新于 2026-08-24）

Time Travel 基于 WAL 记录与 Neon 的即时分支能力，支持对项目历史窗口内的任意时间点执行**只读**查询。可查询范围涵盖 Postgres 数据库状态与 Managed Better Auth（`neon_auth`），而 Object Storage 存储桶、Functions 与 AI Gateway 配置不属于数据库时间线，无法进行历史查询。

### 工作机制、临时计算节点与计费

- **临时分支与计算节点**：Time Travel 会在所选时间戳或 LSN 处创建一个临时分支及计算节点。这类临时计算节点**不会**出现在 **Branches** 页面或 CLI/API 的分支列表中，但相关生命周期事件（`start_compute`、`create_branch`、`delete_timeline`、`suspend_compute`）会记录在 **Operations** 页面。
- **规格与自动回收**：临时端点固定采用 **0.50 CU（2 GB RAM）**规格（Neon 第二小的计算规格）。持续查询期间端点保持活跃；停止查询 **30 秒无活动后**，时间线与端点将被自动挂起并删除。
- **只读保护**：Time Travel 连接仅允许非破坏性的只读查询；任何尝试修改历史数据的写操作或 DDL 均会报错。
- **计费说明**：临时端点在活跃期间计入计算资源消耗，但由于规格仅为 0.50 CU 且 30 秒无活动即销毁，总体费用极低。

### 使用方式

1. **SQL Editor**（**Postgres database** > **SQL Editor**）：开启 **Time Travel**（🕣）开关，在历史窗口内选择日期与时间，直接运行只读 SQL（无需在 SQL 中附加时间条件）。适用于异常排查、新功能影响评估、故障诊断与合规审计。
2. **Backup & Restore 中的 Time Travel Assist**（**Postgres database** > **Backup & Restore** > **Restore from history**）：选定分支和时间戳后，内置 SQL Editor 会自动同步该上下文；选择目标数据库并点击 **Query at timestamp**，即可在正式恢复前验证恢复点是否准确。
3. **Neon CLI**：

```bash
# 获取时间点连接字符串（RFC 3339 时间戳；省略分支名则连接默认分支）
neon connection-string main@2024-04-21T00:00:00Z
# -> postgresql://alex:AbC123dEf@br-broad-mouse-123456.us-east-2.aws.neon.tech/neondb?sslmode=require&channel_binding=require&options=neon_timestamp%3A2024-04-21T00%3A00%3A00Z

# 直接通过 psql 连接（使用别名 cs）
neon cs main@2024-01-01T00:00:00Z --psql

# 按精确 LSN 查询
neon cs main@0/234235

# 多项目环境下指定 project ID 或设置持久上下文
neon cs main@2024-01-01T00:00:00Z --project-id noisy-pond-12345678
neon set-context --project-id <project id>
```

### 实战排障示例：功能开关回归定位

> 来源：[Time Travel tutorial](https://neon.com/docs/guides/time-travel-tutorial)（更新于 2026-11-02）

在不恢复任何分支的前提下，可以利用 Time Travel 快速验证线上故障是否与某次 CI/CD 发布或配置变更时间吻合：

1. **定位变更时间戳**：从部署/CI/CD 日志或 Neon SQL Editor 左侧的 **History** 面板获取变更时间。注意 Neon Console 按**本地时区**显示时间戳（例如 `2025-08-06 10:52 PM IST` 对应 `2025-08-06 17:22 UTC`），而 CLI 参数使用 RFC 3339 格式（通常为 UTC）。
2. **查询变更前状态**（例如 `10:51 PM IST` / `2025-08-06T17:21:00Z`）：

   ```sql
   SELECT * FROM feature_flags WHERE feature_name = 'new_checkout_process';
   -- 返回 enabled = f (false)
   ```

3. **查询变更后状态**（例如 `10:53 PM IST`）：

   ```sql
   SELECT * FROM feature_flags WHERE feature_name = 'new_checkout_process';
   -- 返回 enabled = t (true)
   ```

4. **CLI 等价命令**：

   ```bash
   neon connection-string main@2025-08-06T17:21:00Z --psql
   ```

---

## 历史窗口（History Window）：配额、存储与计费

> 来源：[History window](https://neon.com/docs/postgres/backup-restore/history-window)（更新于 2026-11-29）

**历史窗口（History window）**是**项目级**配置（作用于该项目中的**所有分支**），用于控制 Neon 保留 WAL 变更记录的时长，从而决定 **Instant restore**、**Time Travel**、**从历史状态创建分支**以及**快照**能够回溯的最大时间范围。超出配置窗口的 WAL 记录会被自动清除，不再计入存储费用。

### 各套餐默认值、上限与费用

| 套餐 | 默认值 | 上限 | 历史存储费用（History） |
| --- | --- | --- | --- |
| **Free** | 6 小时 | 6 小时（历史存储上限 1 GB） | 免费（上限 1 GB） |
| **Launch** | 1 天 | 7 天 | $0.20/GB-month |
| **Scale** | 1 天 | 30 天 | $0.20/GB-month |

在用量面板和账单中，**History**（账单中计为 instant restore storage）与常规 **Storage** 分开计量：

- **Storage**：根分支的实际数据大小，或子分支中“累计变更量”与“逻辑数据大小”二者的较小值。
- **History**：历史窗口内保留的 WAL 变更历史。

> **提示**：历史窗口仅用于分支级时间点恢复（PITR），与用于恢复整个已删除项目的**删除恢复期（deletion recovery period）**不同。

### 配置历史窗口

- **Console**：进入 **Settings** > **Postgres** > **History window**，拖动滑块选择时长并点击 **Save**。
- **API**：通过 `PATCH` 更新 `project.history_retention_seconds`：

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

`history_retention_seconds` 常用取值：

| 保留时长 | `history_retention_seconds` |
| --- | --- |
| 禁用（关闭 PITR 与 Time Travel） | `0` |
| 6 小时 | `21600` |
| 1 天 | `86400` |
| 7 天（生产环境推荐） | `604800` |
| 30 天 | `2592000` |

> **重要**：将 `history_retention_seconds` 设为 `0` 可将 History 存储成本降至最低，但会**完全禁用 Instant restore 与 Time Travel**。对于生产工作负载，Neon 建议将历史窗口延长至 **7 天**，以防范数日后才被发现的人为或应用层数据误操作，并满足行业留存合规要求。
