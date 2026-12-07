---
title: "账号、权限模型、数据库访问控制与 API Keys"
category: "Access & Collaboration"
lang: zh-CN
canonical: "./accounts-and-permissions.md"
fetched_at: "2026-12-06"
sources:
  - title: "Accounts"
    url: "https://neon.com/docs/manage/accounts"
    last_updated: "2026-10-28"
  - title: "Get started with project permissions"
    url: "https://neon.com/docs/manage/project-permissions-get-started"
    last_updated: "2026-11-29"
  - title: "User permissions"
    url: "https://neon.com/docs/manage/user-permissions"
    last_updated: "2026-11-29"
  - title: "Project collaboration"
    url: "https://neon.com/docs/guides/project-collaboration-guide"
    last_updated: "2026-11-09"
  - title: "Manage database access"
    url: "https://neon.com/docs/manage/database-access"
    last_updated: "2026-12-01"
  - title: "Manage API Keys"
    url: "https://neon.com/docs/manage/api-keys"
    last_updated: "2026-11-25"
  - title: "Account recovery"
    url: "https://neon.com/docs/manage/account-recovery"
    last_updated: "2026-06-05"
---

# 账号、权限模型、数据库访问控制与 API Keys

> 语言：[English](./accounts-and-permissions.md) | **简体中文**

---

## 1. 个人账号与认证安全

> 来源：[Accounts](https://neon.com/docs/manage/accounts)（更新于 2026-10-28）

**Neon 账号**是你在所有所属组织中的统一个人身份（管理入口：`https://console.neon.tech/app/settings`）。

- **登录方式切换**：
  - 第三方登录（Google/GitHub）→ 邮箱密码登录：可通过修改邮箱并设置密码自助切换（会自动解绑原社交账号）。
  - 邮箱密码登录 → 第三方登录：暂不支持自助切换，需联系 Support。
- **双因素认证（TOTP 2FA）**：
  - 支持标准 6 位动态码验证器（Google Authenticator、Authy、1Password）。
  - **24 小时移除冷静期**：移除 2FA 需输入当前 6 位验证码，并强制延迟 24 小时生效（期间可通过邮件或账号设置取消）。
  - **暂不支持恢复码（Recovery codes）**：请务必备份或跨设备同步验证器，遗失需联系 Support。
  - 若组织强制要求 2FA，成员可任选 TOTP 2FA 或 Passkey 满足要求。
- **Passkeys**：
  - 支持设备生物识别（Touch ID、Windows Hello）与硬件安全密钥，可与 TOTP 2FA 并存。
  - 移除 Passkey 同样受 **24 小时安全冷静期**保护（需现有 Passkey 验证，期间可取消）。
- **注销账号**：
  - 须先退出或删除所有组织和项目（若为组织唯一 Admin，需先提拔其他成员为 Admin；删除组织前须移除所有成员与项目）。
  - **30 天恢复期**：删除后 30 天内重新登录可恢复个人资料（已吊销的 API Keys 不会恢复）；超过 30 天所有数据永久清除。

---

## 2. 双层用户权限与项目级 RBAC

> 来源：[User permissions](https://neon.com/docs/manage/user-permissions)（更新于 2026-11-29） · [Get started with project permissions](https://neon.com/docs/manage/project-permissions-get-started)（更新于 2026-11-29）

Neon 采用**累加式双层权限模型**（新建组织默认启用；存量组织与 Vercel 托管组织在迁移前沿用旧版模型）：

1. **组织角色（基线权限）**：作用于组织内所有项目。
2. **项目级权限（显式授权）**：在单个项目上额外提升访问级别。

**核心规则**：
- **仅可累加、不可扣减**：有效权限 = `max(组织角色默认权限, 项目显式授权)`，无法从更高的组织基线中单独剥夺某个项目的权限。若需将成员（或 AI Agent/外包人员）限制在特定项目，应赋予 **Collaborator** 组织角色并逐项显式授权。
- **Collaborator 默认关闭**：未显式授权的项目对 Collaborator 完全不可见（接口返回 `404`）。
- **项目创建者规则**：除 Collaborator 外的所有组织成员均可创建项目，并自动成为该项目的 **Admin**（即使后续组织角色变更也会保留）。
- **存储上限告警邮件**：组织所属项目的存储逼近上限通知仅发送给**组织 Admin**。

### 组织角色权限表

| 操作 | Admin | Editor | Viewer | Collaborator |
| --- | :---: | :---: | :---: | :---: |
| 默认项目权限 | Admin | Editor | Viewer | 无 |
| 管理组织成员、角色、计费，重命名或删除组织 | 是 | 否 | 否 | 否 |
| 创建组织级或项目级 API Keys | 是 | 否 | 否 | 否 |
| 将项目**转出**组织 | 是 | 否 | 否 | 否 |
| 将项目**转入**组织 | 是 | 是 | 是 | 否 |
| 查看组织内所有项目并创建项目 | 是 | 是 | 是 | 否 |

### 项目级权限矩阵

| 能力 | Viewer | Editor | Admin |
| --- | :---: | :---: | :---: |
| 查看项目元数据、分支、端点、数据库、角色、快照、Object Storage 列表 | 是 | 是 | 是 |
| 获取连接串、使用 SQL Editor、增删改分支/端点/数据库/角色/快照 | 否 | 是 | 是 |
| 配置第三方集成（GitHub、Vercel）与项目设置 | 否 | 是 | 是 |
| Object Storage 下载/预签名 URL、上传/删除、创建私有桶；轮换 Storage/AI Gateway 凭证 | 否 | 是 | 是 |
| 部署/更新/删除 Neon Functions 及触发器；启停/轮换 Realtime | 否 | 是 | 是 |
| 创建公开读（`public_read`）对象存储桶；注册/删除 Functions 自定义域名 | 否 | 否 | 是 |
| 管理项目访问权限与删除项目 | 否 | 否 | 是 |

- **API 拒绝响应语义**：`OBJECT_DOWNLOAD_ACCESS_DENIED`、`PUBLIC_BUCKET_ADMIN_REQUIRED`、`CUSTOM_DOMAIN_ADMIN_REQUIRED` 返回 `403`，其余越权操作返回 `404`。
- **凭证留存效应**：已被复制的凭证在权限撤销后仍有效，直至过期、轮换或吊销（预签名 URL 最长 7 天）。组织级与项目级 API Keys 保持既有写权限，不受用户级 Admin 校验限制。
- **Managed Better Auth**：项目级权限支持仍在逐步完善中。

### 通过 API 管理项目权限

必须使用**用户凭证**（具备该项目/组织 Admin 权限的个人 API Key 或 OAuth Token）；组织 API Key 会被拒绝（`404`: `"Project permissions can only be managed by user-backed requests"`）。请求体角色为小写（`viewer`、`editor`、`admin`），响应中的权限字段为大写（`VIEWER`、`EDITOR`、`ADMIN`）。

```bash
# 查询项目成员及有效权限
curl -H "Authorization: Bearer $PERSONAL_API_KEY" \
  "https://console.neon.tech/api/v2/projects/$PROJECT_ID/members"

# 授予或更新显式项目角色（也可通过 CLI 透传：neon api ...）
curl -X PUT -H "Authorization: Bearer $PERSONAL_API_KEY" -H "Content-Type: application/json" \
  -d '{"role": "editor"}' \
  "https://console.neon.tech/api/v2/projects/$PROJECT_ID/members/$MEMBER_ID/role"

# 移除显式授权（回退至组织角色基线）
curl -X DELETE -H "Authorization: Bearer $PERSONAL_API_KEY" \
  "https://console.neon.tech/api/v2/projects/$PROJECT_ID/members/$MEMBER_ID/role"
```

`PUT`/`DELETE` 响应会附带凭证轮换提示：`credential_rotation_recommended`（从 Editor/Admin 降为 Viewer/无权限时为 `true`）与 `org_api_key_rotation_recommended`（移除创建过项目级 API Key 的 Admin 时为 `true`）。

**AI Agent 推荐隔离模式**：组织角色设为 **Collaborator** + 单项目显式授权 + **项目级 API Key**（`neon api-keys create --name analytics-agent --project-id $PROJECT_ID`）。

---

## 3. 旧版权限模型与项目共享（已弃用）

> 来源：[Project collaboration](https://neon.com/docs/guides/project-collaboration-guide)（更新于 2026-11-09） · [User permissions](https://neon.com/docs/manage/user-permissions)（更新于 2026-11-29）

- **旧版模型**（Admin、Member、外部项目共享 Collaborator）正在逐步淘汰；迁移至新版模型时无缝保留现有权限（`Member` → `Editor`，项目创建者 → 项目 `Admin`，项目共享协作者 → 项目 `Editor`）。
- **旧版项目共享**（仍适用于未迁移组织与 Vercel 托管组织）：在 **Settings → Collaborators** 按邮箱邀请外部 Neon 账号；受邀者可通过 Console/API/CLI 操作，无权删除项目，受**项目所有者**的套餐配额约束，所有费用均计入所有者账单。

---

## 4. 数据库访问控制（Postgres 角色）

> 来源：[Manage database access](https://neon.com/docs/manage/database-access)（更新于 2026-12-01）

每个 Neon 项目默认创建与数据库同名的所有者角色（如 `neondb_owner`），并自动赋予 `neon_superuser`。通过 Console、API 或未带 `--access` 的 CLI 创建的角色同样拥有 `neon_superuser`。最佳实践是仅将 `neon_superuser` 用于管理任务，为应用与开发者创建**最小权限 SQL 角色**。

- **CLI 一键创建只读角色**：
  ```bash
  neon roles create --name readonly_user1 --access read_only --database neondb
  ```
- **SQL 角色分组授权模式**（先将权限授予无登录组角色，再将组角色赋给 `LOGIN` 用户；密码建议 ≥12 位且包含大小写、数字与符号；支持 `NOLOGIN`）：
  ```sql
  -- 只读角色
  CREATE ROLE readonly NOLOGIN;
  GRANT CONNECT ON DATABASE <db> TO readonly;
  GRANT USAGE ON SCHEMA <schema> TO readonly;
  GRANT SELECT ON ALL TABLES IN SCHEMA <schema> TO readonly;
  ALTER DEFAULT PRIVILEGES IN SCHEMA <schema> GRANT SELECT ON TABLES TO readonly;
  CREATE ROLE readonly_user1 WITH LOGIN PASSWORD '<password>';
  GRANT readonly TO readonly_user1;

  -- 读写角色需额外授予：
  -- GRANT USAGE, CREATE ON SCHEMA <schema> TO readwrite;
  -- 表级 SELECT/INSERT/UPDATE/DELETE（含 ALTER DEFAULT PRIVILEGES）
  -- 序列级 USAGE（含 ALTER DEFAULT PRIVILEGES）

  -- 回收权限：移除角色成员关系
  REVOKE readonly FROM readonly_user1;
  ```
- **开发分支权限模式**：在**父分支**上创建含 `ALL PRIVILEGES` 的 `dev_users` 角色（子分支自动继承），随后仅在子开发分支上创建个人 `dev_user1` 登录角色并加入 `dev_users`。
- **`public` Schema 默认权限差异**：
  - Postgres 14：`PUBLIC` 默认拥有 `CREATE` + `USAGE`，建议执行 `REVOKE CREATE ON SCHEMA public FROM PUBLIC;` 收紧。
  - Postgres 15+：`PUBLIC` 默认仅有 `USAGE`。
  - 执行 `REVOKE ALL ON DATABASE <db> FROM PUBLIC;` 可禁止默认连接自建库。注意：`postgres` 与 `template1` 由系统角色 `cloud_admin` 拥有，无法回收其 `PUBLIC` `CONNECT` 权限（但单库 `CONNECT` 不授予其他库访问权，不影响数据隔离）。
- **内置 `pg_catalog` 与大对象（Large Object）权限**：`cloud_admin` 拥有所有 `pg_catalog` 函数，无法回收 `lo_*` 函数的 `EXECUTE` 权限（`lo_compat_privileges` 固定为 `off`）；大对象需按 OID 逐个控制（`GRANT SELECT, UPDATE ON LARGE OBJECT <oid> TO <role>`）。

---

## 5. API Keys 管理

> 来源：[Manage API Keys](https://neon.com/docs/manage/api-keys)（更新于 2026-11-25）

Neon REST API Key 为 Bearer Token（前缀 `napi_` + 64 位随机字符），**永不自动过期**，直至主动吊销。密钥仅在创建时展示**一次**。

| 密钥类型 | 创建者 | 作用域 | 生命周期说明 |
| --- | --- | --- | --- |
| **Personal API Key** | 任意用户 | 用户所属的全部组织项目（受用户角色约束） | 用户离开组织后自动失去对应组织访问权 |
| **Organization API Key** | 仅组织 Admin | 组织内全部项目的 Admin 级权限 | 归属组织；批量创建受 API 限流约束 |
| **Project-scoped API Key** | 仅组织 Admin | 单个项目的 **Editor** 权限（不可删项目、不可管权限、不可建项目或签发密钥） | 归属组织（列举/吊销需传 `--org-id`）；项目转出组织后立即失效 |

### 常用 CLI 与 API 操作

```bash
# 创建密钥（个人 / 组织 / 项目级）
neon api-keys create --name dev-key
neon api-keys create --name org-key --org-id <org_id>
neon api-keys create --name proj-key --project-id <project_id>

# 列举与吊销（需传数字 key_id；吊销立即且永久生效，请求返回 401）
neon api-keys list [--org-id <org_id>]
neon api-keys revoke <key_id> [--org-id <org_id>]
```

- **个人密钥查询组织项目**：若账号属于组织，调用 `GET /api/v2/projects` 必须附带 `?org_id=<org_id>`，否则返回 `400 org_id is required`。
- **零停机轮换**：先创建同作用域新密钥 → 更新 CI/Terraform/CLI/MCP 等调用方 → 再吊销旧密钥。若发生泄露，应立即先吊销旧密钥。

---

## 6. 账号恢复

> 来源：[Account recovery](https://neon.com/docs/manage/account-recovery)（更新于 2026-06-05）

当前员工离职且未完成项目或账号交接时：

1. **第三方身份提供商登录（Google、GitHub、Microsoft、Hasura）**：须通过企业自身的 IdP 找回账号，Neon 无法绕过第三方认证。
2. **邮箱密码登录**：若可访问该员工企业邮箱，直接通过 **Forgot Password** 重置密码，随后修改邮箱、迁移项目、添加 Admin 并更新计费信息。
3. **无法访问原邮箱或登录方式（人工身份核验）**：
   - 提交 Neon Support 工单，附上带**公司抬头纸的签字说明**及另一位公司联系人信息。
   - Neon 将通知原账号邮箱并等待 **24 个工作小时（周一至周五）**，随后发送电子签署文件并安排简短**视频通话核验政府签发身份证件**（Neon 不会存储或复制证件）。
