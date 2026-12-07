---
title: "分支概念与生命周期管理"
category: "Branching"
lang: zh-CN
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

# 分支概念与生命周期管理

> 语言：[English](./concepts-and-management.md) | **简体中文**

## 写时复制（Copy-on-Write）分支模型

> 来源：[Branching](https://neon.com/docs/introduction/branching)（更新于 2026-12-02） · [Database branching workflow primer](https://neon.com/docs/get-started/workflow-primer)（更新于 2026-09-01）

Neon 分支是数据库基于当前或历史状态（时间戳或 LSN）创建的隔离**写时复制（copy-on-write）克隆**。

- **瞬时创建（约 1 秒）**：创建分支的耗时与数据库大小无关。
- **对父分支零影响**：创建或查询分支不会增加父分支负载，也不会影响父分支性能。
- **增量存储**：分支与父分支共享分叉点之前的底层数据；后续写入分支的数据以增量（delta）形式存储。
- **分支层级**：每个 Neon 项目默认包含一个名为 `main` 的根分支（root branch）。后续分支可从 `main` 或任意已有子分支分叉。每个分支拥有独立的计算资源和唯一的 Postgres 连接字符串。
- **序列与自增列**：分支会复制序列（sequences）与自增列（identity columns）的当前状态。分叉后父子分支可能生成相同的 ID，因此在跨分支对比或合并数据时，切勿仅依赖生成的 ID 区分行。

### 随数据一同分支的平台服务

创建 Neon 数据库分支时，关联的平台服务也会按分支隔离：

- **Managed Better Auth**：`neon_auth` schema 中的用户、会话和认证配置会随数据一同分支。
- **Object Storage、Functions 与 AI Gateway**：每个分支拥有独立的存储命名空间、函数部署和网关端点。
- **Realtime**：按分支启用；如果父分支启用了 Realtime，子分支也会继承启用状态。
- **Data API**：按分支配置。

### 数据恢复与历史窗口（History Window）

Neon 保留的数据变更日志时长由项目级设置 **history window**（**Settings → Postgres**）控制，支撑 **Instant restore**（将分支回滚至早期时间点）、基于历史创建分支、**Time Travel** 查询及快照功能。

| 方案（Plan） | 默认历史窗口 | 最大可配置窗口 |
| :--- | :--- | :--- |
| Free | 6 小时 | 6 小时 |
| Launch | 1 天 | 7 天 |
| Scale | 1 天 | 30 天 |

增大历史窗口可扩展恢复范围，但会因保留更多历史而增加存储成本。

---

## 分支工作流与命名规范

> 来源：[Database branching workflow primer](https://neon.com/docs/get-started/workflow-primer)（更新于 2026-09-01） · [Branching](https://neon.com/docs/introduction/branching)（更新于 2026-12-02）

所有环境既可以直接从默认分支分叉（拓扑更简单），也可以从专用的基准分支分叉（与生产数据隔离更强）。

| 环境 | 生命周期模式 | 推荐命名规范 |
| :--- | :--- | :--- |
| **Development** | 按开发者或特性长期存在；通过 Reset from parent 刷新 | `dev/<developer-name>` 或 `dev/<feature-name>`（如 `dev/alice`、`dev/new-onboarding`） |
| **Preview (PRs)** | 按 Pull Request 临时创建，通过 GitHub Actions 或 Neon-managed Vercel 集成自动化（自动设置 `NEON_AUTH_BASE_URL` 和 `VITE_NEON_AUTH_URL`） | `preview/pr-<pull_request_number>-<git_branch_name>` |
| **Automated Testing** | 按测试运行临时创建并分配独立计算资源；可基于固定时间戳或 LSN 创建分支以获得确定性测试数据 | `test/<git_branch_name-test_run_name-commit_SHA-time_of_the_test_execution>` |

### 核心自动化接口

- **Neon CLI**：
  ```bash
  neon branches create [options]
  neon connection-string [branch] [options]
  neon branches delete <id|name> [options]
  ```
- **GitHub Actions**：官方提供 `neondatabase/create-branch-action@v5`、`neondatabase/delete-branch-action@v3`、`neondatabase/reset-branch-action` 与 `neondatabase/schema-diff-action`（需配置 `NEON_API_KEY` secret 及 `NEON_DATABASE_USER` 变量）。

---

## 分支归档（Branch Archiving）

> 来源：[Branch archiving](https://neon.com/docs/guides/branch-archiving)（更新于 2026-11-10）

Neon 会自动将不活跃分支迁移至低成本对象存储（AWS 区域使用 **Amazon S3**；Azure 区域使用 **Azure Blob Storage**）。归档阈值**不可配置**，且无法全局禁用归档。

### 归档阈值与阻塞条件

当**同时满足**以下两个条件时，分支将被自动归档：

1. 创建时间超过 **14 天**。
2. 过去 **24 小时**内未被访问。

若满足以下任一条件，分支**不会**被归档：

- 存在**未归档的子分支**。
- 存在**运行中的计算节点（computes）**。
- 处于**过渡状态**（如正在创建或正在取消归档）。
- 被设为**受保护分支（protected branch）**（仅限付费方案——这是阻止特定分支被归档的唯一方法）。

> **付费方案未归档分支上限**：付费项目每个项目最多允许 **100 个未归档分支**。达到上限后，Neon 会立即归档分支，不再等待 14 天 / 24 小时阈值。Scale 方案用户可在 Console 中申请提升限额。

### 自动取消归档（Unarchiving）

取消归档无需手动操作，首次访问时自动触发，将数据迁回常规存储（大数据量分支在取消归档期间的首次连接与查询延迟可能略高）。**取消归档某个分支时，其所有祖先分支（直至根分支）也会一并取消归档。**

触发自动取消归档的操作包括：

- 通过应用、客户端或 Neon SQL Editor 连接或查询分支
- 在 Console 的 **Tables** 页面查看分支
- 在分支上创建子分支、角色或数据库
- 执行 Reset from parent、恢复（restore）分支或设为受保护分支
- 运行访问该分支的 Neon CLI 命令或 API 调用

### 监控分支归档

- **Console**：在 **Monitoring → System operations** 中查看 `Timeline archive` 和 `Timeline unarchive` 事件，或在 **Branches** 页面查看归档图标。
- **CLI**：`neon branches list --project-id <project_id>` 显示 `Current State`。
- **API**：`GET /api/v2/projects/{project_id}/branches/{branch_id}` 返回 `current_state`、`state_changed_at` 及过渡期间的 `pending_state`。

| 状态值 | 含义 |
| :--- | :--- |
| `init` | 分支正在创建中，尚不可查询 |
| `ready` | 分支正常运行，查询响应时间正常 |
| `archived` | 分支位于归档存储中；首次访问会触发取消归档，响应时间较慢 |

---

## 分支过期（TTL）

> 来源：[Branch expiration](https://neon.com/docs/guides/branch-expiration)（更新于 2026-11-10）

分支过期功能基于存活时间（TTL）模型，在预定时间自动**永久删除**临时分支（连同其所有数据及关联计算端点）。

### 默认行为与时间戳格式

| 接口 | 默认过期设置 | 配置方式 |
| :--- | :--- | :--- |
| **Console** | 默认勾选（**1 天**） | 预设选项：1 小时、1 天、7 天，或取消勾选禁用；更新已有分支时可自定义日期与时间 |
| **CLI** | 无默认值（需显式指定） | `--expires-at` 参数 |
| **API** | 无默认值（需显式指定） | `expires_at` 字段 |

- **格式**：秒级精度的 RFC 3339（`YYYY-MM-DDTHH:MM:SSZ` 或 `YYYY-MM-DDTHH:MM:SS±HH:MM`）。支持小数秒，但仅保存秒级精度。
- **时区**：API 请求中必须包含时区（`Z` 或数字偏移，不可混用）。CLI 会将无时区时间戳按本地时间解析，但建议显式指定时区。
- **范围限制**：必须为未来时间，且距当前时间**最长 30 天**。

### TTL 机制与限制

- 系统同时保存 `expires_at`（预定删除时间）和只读字段 `ttl_interval_seconds`（创建/更新至过期的间隔秒数）。
- 对设置了过期时间的分支执行 **Reset from parent** 后，系统会使用保留的 `ttl_interval_seconds` 从重置时间重新计算 `expires_at`。
- **不可设置过期时间的分支**：
  - **受保护分支（Protected branches）**（设置过期的分支也无法设为受保护）
  - **默认分支（Default branches）**（设置过期的分支也无法设为默认）
  - **父分支（Parent branches）**（无法基于设置过期的分支创建子分支）
- 兼容 **Data API**（配置存于分支数据库内，随分支过期删除）和 **Managed Better Auth**。

### CLI 与 API 示例

```bash
# CLI: 创建带过期时间的分支
neon branches create --project-id <project-id> --name ci-test --parent development \
  --expires-at "2026-11-25T18:02:16Z"

# CLI: 更新或移除过期时间（省略 --expires-at 即移除）
neon branches set-expiration <branch-id> --expires-at "2026-11-25T12:00:00Z" --project-id <project-id>
neon branches set-expiration <branch-id> --project-id <project-id>
```

```bash
# API: 更新或移除过期时间（设置 "expires_at": null 即移除）
curl -X PATCH "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"branch": {"expires_at": "2026-11-25T12:00:00Z"}}'
```

---

## 仅 Schema 分支（Schema-Only Branches）

> 来源：[Schema-only branches](https://neon.com/docs/guides/branching-schema-only)（更新于 2026-11-10）

> **Beta**：仅 Schema 分支及其 API 目前处于 Beta 阶段。

仅 Schema 分支只复制源分支所有数据库的表结构（表、索引、约束），不复制任何行数据。适用于包含敏感数据的场景——可在结构一致的分支中填充合成或脱敏数据以供开发和测试。

### 架构与核心差异

- **独立根分支**：仅 Schema 分支**没有父分支**，也**不共享历史**；向其中写入的数据会独立计入存储用量。
- **不支持 Reset from parent**：由于没有父分支，无法直接从父分支重置。只有对其进行 **restore** 操作后（会同时复制源分支的 schema 与数据，并将源分支设为其父分支），才能使用 Reset from parent。
- **支持分支保护**：与其他分支一样，可启用分支保护。

### 方案配额

`main`、仅 Schema 分支以及部分恢复操作生成的备份分支均计入项目的**根分支配额（root branch allowance）**。Free 方案下所有分支共享 1 GB 项目总存储上限；付费方案下普通分支存储无上限，但每个仅 Schema 分支有独立的存储上限：

| 方案（Plan） | 每项目根分支配额 | 单个仅 Schema 分支存储上限 |
| :--- | :--- | :--- |
| Free | 3 | 1 GB |
| Launch | 5 | 3 GB |
| Scale | 25 | 20 GB |

### CLI 与 API 示例

```bash
# CLI
neon branches create --schema-only --project-id <project-id>
```

```bash
# API: 必须提供 parent_id、init_source: "schema-only" 以及至少一个 read_write 端点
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

## 从父分支重置（Reset from Parent）

> 来源：[Reset from parent](https://neon.com/docs/guides/reset-from-parent)（更新于 2026-11-14）

**Reset from parent** 会立即用父分支最新的 schema 和数据覆盖子分支上的所有数据库。与 **Instant restore**（支持按时间戳/LSN 恢复且保留备份分支）不同，Reset from parent 始终对齐父分支最新状态，专为同步开发/预发环境而设计。

### 行为与副作用

- **完全覆盖（非合并）**：分支上对 Postgres 数据库及 **Managed Better Auth**（`neon_auth` 无法排除）的本地修改都会被丢弃。除非通过 CLI/API 显式指定，否则不会保留备份分支。
- **Object Storage 与 Functions**：分支上的 **Object Storage** 存储桶和对象会一并重置为父分支的当前状态（不同于 Instant restore，后者不触动 Object Storage）。**Functions** 不受影响。
- **连接行为**：重置期间现有连接会短暂中断并自动重连，连接字符串保持不变。
- **过期时间**：若分支设置了过期时间，倒计时将使用 `ttl_interval_seconds` 从重置时间重新开始。

### CLI 与 API 示例

```bash
# CLI: 不保留备份直接重置
neon branches reset development --parent --project-id <project-id>

# CLI: 重置并保留原状态为备份分支（当分支有子分支时必填）
neon branches reset development --parent \
  --preserve-under-name development-backup --project-id <project-id>
```

```bash
# API: 调用 restore 端点并将 source_branch_id 设为父分支 ID
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/restore" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "source_branch_id": "br-autumn-tree-a4a9k5g8",
    "preserve_under_name": "development-backup"
  }'
```

### 限制与报错处理

- **根分支**：无父分支，无法重置（CLI 返回 `Branch has no parent`）。
- **存在子分支的分支**：
  - **Console**：阻止重置，需在弹窗提示中先删除子分支。
  - **CLI / API**：未指定 `--preserve-under-name` / `preserve_under_name` 时返回 `Branch has children, preserve_under_name is required`。指定后，Neon 会将子分支迁移至新建的备份分支；该备份分支默认**无计算节点**（在运行 `neon branches add-compute` 之前 `neon connection-string` 会失败）。
- **快照恢复冷却期**：父分支从快照恢复后的**最多 24 小时**内，其子分支无法执行 Reset from parent（替代方案：直接使用 **Instant restore** 从父分支恢复子分支）。
