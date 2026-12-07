---
title: "组织管理、项目迁移、Organizations API/CLI 与用量指标查询"
category: "Access & Collaboration"
lang: zh-CN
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

# 组织管理、项目迁移、Organizations API/CLI 与用量指标查询

> 语言：[English](./organizations.md) | **简体中文**

---

## 1. 组织模型与 Console 管理

> 来源：[Organizations](https://neon.com/docs/manage/organizations)（更新于 2026-11-25） · [Manage Neon Organizations](https://neon.com/docs/manage/orgs-manage)（更新于 2026-11-29）

Neon 中所有项目都归属于**组织（Organization）**（新账号注册时自动创建一个免费组织）。每个组织独立管理套餐、计费、成员与项目。

- **仅限 Admin 的核心操作**：邀请/修改成员、启用组织级强制 **2FA / Passkey**（Admin 自身须先开启 2FA/Passkey）、管理计费、降级至 Free 套餐（须满足 Free 配额限制）、重命名组织与删除组织（须先删除所有项目，不可逆）。
- **唯一 Admin 保护**：组织中仅剩一名 Admin 时，该成员无法退出或降级，须先提拔另一名成员为 Admin。
- **项目归属**：任何非 Collaborator 成员（Admin、Editor、Viewer）创建的项目均归**组织所有**，创建者自动成为该项目的 **Admin**；删除项目需要项目 Admin 或组织 Admin 权限。
- **已停用成员**：在 **People** 页面显示 **Deactivated** 标签便于审计。
- **当前限制**：
  - 目前所有成员不论角色均可管理 **Protected branches（受保护分支）**。
  - 项目级权限仅支持累加提升，不支持低于组织基线的扣减限制。

---

## 2. 按已验证域名自动加入成员

> 来源：[Add organization members by domain](https://neon.com/docs/manage/orgs-add-members-by-domain)（更新于 2026-11-27）

Admin 可在 **Organization → Settings → Verified domains** 验证企业邮箱域名，使匹配该域名的用户在注册或下次登录时自动加入组织（无需手动发邀请邮件）。

- **验证流程**：添加域名（如 `example.com`）→ 在该精确域名（非子域）下添加 DNS TXT 记录（`neon-domain-verification=...`）→ 等待 DNS 生效（数分钟至 48 小时）后点击 **Verify**。验证完成后可删除 TXT 记录。
- **多组织/多域名**：单组织可验证多个域名；同一域名也可绑定到多个组织（匹配用户会同时加入这些组织）。
- **默认角色**：自动加入的成员默认获得 **Editor** 角色（部分 API 中仍返回旧称 `member`），Admin 事后可在 **People** 页面调整。
- **开关与移除**：关闭 **Auto-add new users** 或移除域名仅停止未来自动加入，不影响现有成员。

---

## 3. 跨组织迁移项目（Transfer Projects）

> 来源：[Transfer projects](https://neon.com/docs/manage/orgs-project-transfer)（更新于 2026-12-01）

迁移项目**不会改变凭证或连接串**（应用无感知零停机）；计费、用量与配额限制随之切换至目标组织。

- **迁移方式**：
  - **Console**：单项目迁移（项目 **Settings → General → Transfer project**）或批量迁移（**Org Settings → Transfer projects**，单次最多 **200** 个项目）。
  - **Claim link（跨 Neon 账号移交）**：生成默认 **24 小时**有效的认领链接；校验项目设置是否符合目标套餐限制，而不强制要求目标套餐等级 ≥ 源套餐。
  - **API**（单次最多 **400** 个项目；**仅支持个人 API Key**，组织 API Key 返回 `404`）：
    ```bash
    curl -X POST "https://console.neon.tech/api/v2/organizations/$SOURCE_ORG_ID/projects/transfer" \
      -H "Authorization: Bearer $PERSONAL_API_KEY" -H "Content-Type: application/json" \
      -d '{"project_ids": ["project-id-1"], "destination_org_id": "dest-org-id"}'
    ```
- **前置条件与失败码**：
  - **权限**：源组织须为 **Admin**；目标组织须为 **Admin / Editor / Viewer**（Collaborator 不可接收迁移）。
  - **套餐等级**：自有组织间迁移要求目标套餐**同级或更高**（如 Launch → Scale 允许，Scale → Launch 返回 `406` 及 `subscription_type`）。HIPAA 项目仅可迁至启用了 HIPAA 的组织。
  - **集成清理**：迁移前须先解绑项目的所有集成（GitHub、Vercel 等），否则 API 返回 `422`。
  - **Vercel 托管组织**：整体禁止作为迁移的源或目标（如需迁出，须新建 Neon 托管项目并迁移数据）。

---

## 4. Organizations API 与密钥类型矩阵

> 来源：[Manage organizations using the Neon API](https://neon.com/docs/manage/orgs-api)（更新于 2026-12-01）

组织 API Key 会自动限定在所属组织内；个人 API Key 需显式传 `org_id`。部分敏感操作**拒绝组织 API Key**，必须使用具备 Admin 权限的个人 API Key：

| 操作 | Endpoint | 个人 API Key | 组织 API Key |
| --- | --- | :---: | :---: |
| 创建组织/项目级 API Key | `POST /organizations/{org_id}/api_keys` | 是 | 否 |
| 列举/吊销组织 API Keys | `GET / DELETE /organizations/{org_id}/api_keys[/{key_id}]` | 是 | 是 |
| 获取组织详情 | `GET /organizations/{org_id}` | 是 | 是 |
| 列举/获取成员 | `GET /organizations/{org_id}/members[/{member_id}]` | 是 | 是 |
| 更新成员角色 | `PATCH /organizations/{org_id}/members/{member_id}` | 是 | 是 |
| 移除成员 | `DELETE /organizations/{org_id}/members/{member_id}` | 是 | 否 |
| 列举邀请 | `GET /organizations/{org_id}/invitations` | 是 | 是 |
| 发送邀请 | `POST /organizations/{org_id}/invitations` | 是 | 否 |
| 迁移项目 | `POST /organizations/{org_id}/projects/transfer` | 是 | 否 |

- **成员列表分页**：`GET /organizations/{org_id}/members` 支持 `limit`（`1–500`）、`sort_by`（`email`、`role`、`joined_at`）、`sort_order`（`asc`/`desc`）、游标分页（`pagination.next`），并可返回 `has_mfa` 与 `deactivated_at` 字段。
- **角色枚举**：`admin`、`editor`、`viewer`、`collaborator`（`member` 仍作为 `editor` 的历史别名兼容）。

---

## 5. 用量指标查询 API（`/consumption_history/v2`）

> 来源：[Querying consumption metrics](https://neon.com/docs/guides/consumption-metrics)（更新于 2026-11-22）

适用于 **Launch、Scale、Agent、Enterprise** 套餐（Free 套餐返回 `403`）。调用该 API **不会唤醒已挂起的计算节点**。

| Endpoint | 粒度与最大时间窗口 | 作用域与必填参数 |
| --- | --- | --- |
| `GET /consumption_history/v2/projects` | `hourly`（最近 168 小时 / 7 天）、`daily`（最近 60 天）、`monthly`（最近 1 年）；最早 `from`：`2024-03-01T00:00:00Z` | 必填：`from`、`to`（RFC 3339 UTC）、`granularity`、`org_id`、`metrics`。可选：`project_ids`（0–100）、`limit`（1–100，默认 10）、`cursor`。支持全部 **20** 项指标。 |
| `GET /consumption_history/v2/branches` | 同上 | 必填：`project_ids`（1–100）、`from`、`to`、`granularity`、`org_id`、`metrics`。可选：`branch_ids`（最多 100）、`limit`（1–1000，默认 100）、`cursor`。支持 **17** 项指标（不含 `extra_branches_month`、`snapshot_storage_bytes_month`、`object_storage_bytes_month`）。 |

### 支持的 20 项指标

- **Postgres 计算与存储**：`compute_unit_seconds`、`root_branch_bytes_month`、`child_branch_bytes_month`、`instant_restore_bytes_month`、`snapshot_storage_bytes_month`（手动快照按全量计费；定时快照首次全量、后续按增量计费）、`extra_branches_month`。
- **网络流量**：`public_network_transfer_bytes`、`private_network_transfer_bytes`。
- **Functions**：`functions_active_capacity_microseconds`、`functions_waiting_capacity_microseconds`、`functions_invocations`、`functions_egress_bytes`。
- **AI Gateway**（跨所有模型汇总的 Token 计数，不含单模型单价拆分）：`ai_gateway_input_tokens`、`ai_gateway_output_tokens`、`ai_gateway_total_tokens`、`ai_gateway_cached_input_tokens`、`ai_gateway_cache_creation_tokens`、`ai_gateway_reasoning_tokens`。
- **Object Storage**：`object_storage_bytes_month`（仅项目端点提供）、`object_storage_network_transfer_bytes`。

### 轮询与限流

- 用量数据约每 **15 分钟**更新一次（建议最小轮询间隔 15 分钟）。
- 共享令牌桶限流：**每账号约 50 次/分钟**。
- 常见错误码：`400`（`from` 早于限制或指标不支持）、`403`（Free 套餐不可用）、`404`（非该 `org_id` 成员）、`406`（时间范围超出所选粒度窗口）、`429`（触发限流）。

---

## 6. Organizations CLI

> 来源：[Manage Organizations using the Neon CLI](https://neon.com/docs/manage/orgs-cli)（更新于 2026-11-28）

CLI OAuth 凭证保存在 `~/.config/neon/credentials.json`（绑定个人账号，覆盖所属全部组织）。可通过 `neon set-context` 持久化默认组织上下文，避免每次重复传 `--org-id`。

```bash
neon orgs list
neon orgs members list --org-id <org_id>
neon orgs invitations create --email dana@example.com --role editor --org-id <org_id>
neon projects list --org-id <org_id>

# 设置月度消费提醒阈值（美元；达 80% 与 100% 邮件通知 Admin，非硬上限；仅 Launch/Scale Admin）
neon orgs spending-limit set 500 --org-id <org_id>

# 通过 API 透传管理项目级权限
neon api /projects/{project_id}/members/{member_id}/role -X PUT -F role=editor
```
