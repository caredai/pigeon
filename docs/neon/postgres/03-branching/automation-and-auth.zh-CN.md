---
title: "分支自动化（CLI、API）与分支认证"
category: "Branching"
lang: zh-CN
canonical: "./automation-and-auth.md"
fetched_at: "2026-12-06"
sources:
  - title: "Test queries on a branch"
    url: "https://neon.com/docs/guides/branching-test-queries"
    last_updated: "2026-11-13"
  - title: "Branching with the Neon CLI"
    url: "https://neon.com/docs/guides/branching-neon-cli"
    last_updated: "2026-12-01"
  - title: "Branching with the Neon API"
    url: "https://neon.com/docs/guides/branching-neon-api"
    last_updated: "2026-12-01"
  - title: "Branching authentication"
    url: "https://neon.com/docs/auth/branching-authentication"
    last_updated: "2026-09-16"
---

# 分支自动化（CLI、API）与分支认证

> 语言：[English](./automation-and-auth.md) | **简体中文**

## 在临时分支上安全测试查询

> 来源：[Test queries on a branch](https://neon.com/docs/guides/branching-test-queries)（更新于 2026-11-13）

在生产环境执行破坏性 DML（`DELETE`、`UPDATE`）或 DDL schema 变更前，可从生产分支分叉出一个临时写时复制分支，基于真实生产数据验证查询效果，完成后立即删除该分支：

```bash
# 1. 从默认分支创建隔离测试分支
neon branches create --project-id <project-id> --name my_test_branch

# 2. 通过 SQL Editor 或 psql 在 my_test_branch 上执行并验证查询

# 3. 清理测试分支
neon branches delete my_test_branch --project-id <project-id>
```

对于不能复制生产行数据的敏感业务场景，请改用 `--schema-only`。

---

## 使用 Neon CLI 管理分支

> 来源：[Branching with the Neon CLI](https://neon.com/docs/guides/branching-neon-cli)（更新于 2026-12-01）

### 认证、上下文与输出格式

- **认证**：支持浏览器交互登录、环境变量 `export NEON_API_KEY=<key>`（CLI 自动读取）或单条命令传入 `--api-key "$NEON_API_KEY"`。
- **默认项目上下文**：运行 `neon set-context --project-id <project-id>` 可避免在后续命令中重复指定 `--project-id`。
- **输出格式**：默认为 `table`；脚本集成时可传入 `--output json` 或 `--output yaml`。
- **在 CI 日志中隐藏凭据**：在 `neon branches create` 中传入 `--no-secrets`（Neon CLI **4.9.0+**）可避免将连接字符串输出到终端回滚缓冲或 CI 日志（旧版本会忽略该参数）。

### 常用 CLI 操作

```bash
# 列出项目与分支
neon projects list
neon branches list --project-id <project-id>

# 基于非默认父分支创建带过期时间的分支
neon branches create \
  --project-id <project-id> \
  --name hotfix/critical-fix \
  --parent development \
  --expires-at "2026-12-01T18:02:16Z" \
  --no-secrets

# 以编程方式获取连接字符串
neon connection-string hotfix/critical-fix --project-id <project-id>

# 更新或移除过期时间（省略 --expires-at 即清除）
neon branches set-expiration <branch-id> --expires-at "2026-12-05T12:00:00Z" --project-id <project-id>
neon branches set-expiration <branch-id> --project-id <project-id>

# 重置分支到父分支 HEAD（存在子分支时必须传入 --preserve-under-name）
neon branches reset feature/user-auth --parent \
  --preserve-under-name feature/user-auth-backup --project-id <project-id>

# 将分支恢复到自身或其他分支的指定历史时间点
neon branches restore production ^self@2026-05-06T10:00:00.000Z \
  --preserve-under-name production_restore_backup_2026-05-06 --project-id <project-id>

# 按分支 ID 或名称删除分支
neon branches delete br-lucky-mud-123456 --project-id <project-id>
```

> **说明**：对设置了过期时间的分支执行重置后，过期倒计时将使用保留的 `ttl_interval_seconds` 从重置时刻重新开始。

---

## 使用 Neon API 管理分支

> 来源：[Branching with the Neon API](https://neon.com/docs/guides/branching-neon-api)（更新于 2026-12-01）

所有 REST 接口均使用基础地址 `https://console.neon.tech/api/v2`，并需携带请求头 `Authorization: Bearer $NEON_API_KEY`。分支 ID 统一以 `br-` 为前缀。

### 核心端点速查

| 方法与路径 | 行为与关键说明 |
| :--- | :--- |
| `POST /projects/{project_id}/branches` | 创建分支。请求体为空时从默认分支分叉且**不创建**计算节点。可通过 `endpoints` 指定 `read_write` 或 `read_only`（只读副本）以附加计算节点。响应包含 `branch`、`endpoints` 及异步 `operations`（`create_branch`、`start_compute`）。 |
| `GET /projects/{project_id}/branches` | 列出项目下所有分支（`id`、`parent_id`、`parent_lsn`、`current_state`、`logical_size`、`physical_size`）。 |
| `DELETE /projects/{project_id}/branches/{branch_id}` | 删除指定分支，并触发 `suspend_compute` 和 `timeline_archive` 操作。 |
| `POST /projects/{project_id}/branches/{branch_id}/restore` | 将分支恢复到自身历史、其他分支历史或父分支 HEAD。 |

### 代表性 API 请求示例

```bash
# 创建带 read_write 计算节点与 TTL 的分支（RFC 3339，未来时间，最长 30 天）
curl -X POST "https://console.neon.tech/api/v2/projects/<project_id>/branches" \
  -H "Accept: application/json" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "branch": {
      "name": "feature-test-branch",
      "parent_id": "br-super-mode-w371g4od",
      "expires_at": "2026-11-20T18:02:16Z"
    },
    "endpoints": [{"type": "read_write"}]
  }'
```

```bash
# 创建仅 Schema 分支（Beta；必填 parent_id、init_source 与 read_write 端点）
curl -X POST "https://console.neon.tech/api/v2/projects/<project_id>/branches" \
  -H "Accept: application/json" \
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

```bash
# 删除分支
curl -X DELETE "https://console.neon.tech/api/v2/projects/<project_id>/branches/<branch_id>" \
  -H "Accept: application/json" \
  -H "Authorization: Bearer $NEON_API_KEY"
```

---

## 分支认证（Managed Better Auth）

> 来源：[Branching authentication](https://neon.com/docs/auth/branching-authentication)（更新于 2026-09-16）

由于 **Managed Better Auth** 将用户、会话、配置、OAuth 提供商凭据、JWKS 密钥和组织数据直接存储在数据库的 `neon_auth` schema 中，创建数据库分支时会自动将认证状态与业务数据一同克隆。

- **数据库与计算要求**：Managed Better Auth 默认使用分支的默认数据库（通常为 `neondb`），通过 API 启用 Auth 时可通过 `database_name` 指定其他数据库；必须具备 `read_write` 端点。

### 三层隔离机制

| 隔离层级 | 分支后的行为 |
| :--- | :--- |
| **数据隔离（Data Isolation）** | 用户、会话与组织数据在分叉时刻被复制；之后的写入（创建/删除用户、修改密码）完全隔离在各自分支内。 |
| **配置隔离（Config Isolation）** | 认证配置（邮件模板、Token 设置、OAuth 提供商）互为独立副本，修改不会影响父分支。 |
| **端点隔离（Endpoint Isolation）** | 每个分支分配唯一的 Auth API URL（如 `https://ep-<id>.neonauth.<region>.aws.neon.tech/neondb/auth`）；某一分支签发的 Token 在其他分支无效。 |

### 跨分支会话行为

会话**不会**跨分支传递：尽管分叉前已存在的会话记录会被复制到子分支数据库，但浏览器会话 Cookie 绑定于原域名。用户在预发或预览域名上必须重新登录，从而防止跨环境会话泄漏。

### 典型工作流

- **开发者隔离**：每位开发者拥有独立分支（`dev-alice`、`dev-bob`），可并行测试账号删除等破坏性流程，无需维护独立认证租户或 Mock 数据。
- **安全测试 OAuth 与认证配置**：将 `.env.local` 中的 `VITE_NEON_AUTH_URL` 指向测试分支的 Auth URL，在本地验证新 OAuth 提供商、邮箱验证或密码重置流程后再应用到生产环境。
- **PR 预览环境**：在 CI/CD（如 GitHub Actions）中：
  1. 为 PR 创建 Neon 分支。
  2. 部署预览应用并注入分支 Auth URL 环境变量。
  3. 调用 Managed Better Auth API（`add-branch-neon-auth-trusted-domain`）将预览域名添加为可信重定向域名。
- **RBAC / RLS 策略重构**：在包含真实生产用户及角色分配的分支上修改行级安全（RLS）策略，避免误配置导致生产用户被锁定或数据暴露。
- **大版本 "v2" 公测**：从生产分叉 `v2-beta` 分支，老用户可直接使用原有凭据登录（哈希密码已随 `neon_auth` 克隆），分叉后的密码修改在 v1 与 v2 间相互独立。
- **AI Agent 临时沙箱**：Agent 通过 API 创建分支获取专属 Auth URL，使用 Playwright/Puppeteer 针对真实认证与 RLS 流程执行端到端测试，任务结束后删除分支。由于 Agent 无法获取生产用户的浏览器 Cookie，建议在生产库中保留已知凭据的专用测试账号（自动随分支克隆）或由 Agent 执行注册流程。
