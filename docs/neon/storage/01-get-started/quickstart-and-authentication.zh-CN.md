---
title: "快速入门、分支端点与作用域凭据"
category: "Get Started"
lang: zh-CN
canonical: "./quickstart-and-authentication.md"
fetched_at: "2026-12-09"
sources:
  - title: "Get started with Object Storage"
    url: "https://neon.com/docs/storage/get-started"
    last_updated: "2026-11-30"
  - title: "Object storage authentication"
    url: "https://neon.com/docs/storage/authentication"
    last_updated: "2026-11-10"
---

# 快速入门、分支端点与作用域凭据

> 语言：[English](./quickstart-and-authentication.md) | **简体中文**

---

## 1. 开通流程

> 来源：[Get started with Object Storage](https://neon.com/docs/storage/get-started)（更新于 2026-11-30）

**前提**：项目必须位于受支持的区域：`aws-us-east-2`、`aws-us-east-1`、`aws-eu-central-1` 或 `aws-ap-southeast-1`。

Neon 提供两种开通存储并获取凭据的方式：

| 流程 | 步骤 | 结果 |
| --- | --- | --- |
| **`neon.ts`（推荐）** | `npm install @neon/config` → `neon link`（选择项目/分支）→ 在顶层 `buckets` 键下声明桶 → `neon deploy` | 在所链接的分支上创建桶；`AWS_ACCESS_KEY_ID`、`AWS_SECRET_ACCESS_KEY`、`AWS_ENDPOINT_URL_S3`、`AWS_REGION` 写入 `.env`（或 `.env.local`）。`neon env pull` 可重新拉取。 |
| **手动（API / CLI，适用于 CI 与生产）** | `GET .../branches/{branch_id}/storage` → `POST .../branches/{branch_id}/credentials` → 创建桶 | 自行设置四个 `AWS_*` 变量。 |

```typescript
// neon.ts
import { defineConfig } from '@neon/config/v1';
export default defineConfig({
  buckets: {
    'my-bucket': {},                             // private (default)
    'public-assets': { access: 'public_read' },
  },
});
```

`neon config add bucket my-bucket [--access public_read]` 可代为修改 `neon.ts`。

- **AWS 变量冲突**：注入的是 AWS 标准变量名，应用内*所有* AWS SDK 客户端都会读取它们。若应用同时调用真实 AWS（SES、自有 S3），应将 Neon 的值存为自定义变量名，并显式传给存储客户端。
- **分支就绪**：分支创建是异步的，新分支就绪后再调用存储 API。
- **Vercel**：`neon deploy` / `neon env pull` 只写本地 env 文件，Vercel 集成也不会设置存储变量，需手动添加。
- **Neon Functions**：只要在 `neon.ts` 中声明了桶，`AWS_*` 凭据会自动注入。

---

## 2. 分支存储端点

> 来源：[Get started with Object Storage](https://neon.com/docs/storage/get-started)（更新于 2026-11-30）

每个分支都有自己的 S3 端点，可通过 Neon API 查询：

```bash
curl "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/storage" \
  -H "Authorization: Bearer $NEON_API_KEY"
```

```json
{
  "enabled": true,
  "s3_endpoint": "https://br-winter-pond-aptw82ef.storage.c-2.us-east-2.aws.neon.tech",
  "region": "us-east-2",
  "force_path_style": true
}
```

- 主机名模式：`https://<branch-id>.storage.c-<N>.<region>.aws.neon.tech`——**分支 ID 即主机名**，桶名放在路径中。
- 返回 `404` 表示该分支不可用存储。**不存在单独的"启用存储" API**：受支持区域默认开启（或通过 `neon.ts` 流程）。

---

## 3. 客户端配置

> 来源：[Get started with Object Storage](https://neon.com/docs/storage/get-started)（更新于 2026-11-30）

| 客户端 | 依赖包 | Neon 特有设置 |
| --- | --- | --- |
| **Files SDK** | `files-sdk` + `@aws-sdk/*` peer 依赖 | `new Files({ adapter: neon({ bucket }) })`；`files-sdk/neon` 适配器读取 `AWS_*` 环境变量（或接受 `endpoint`、`region`、`accessKeyId`、`secretAccessKey`） |
| **AWS SDK for JS v3** | `@aws-sdk/client-s3`、`@aws-sdk/s3-request-presigner` | `endpoint`、`forcePathStyle: true`、`requestChecksumCalculation: 'WHEN_REQUIRED'` |
| **boto3** | `boto3` | `endpoint_url` |
| **AWS CLI** | — | 每条命令传 `--endpoint-url "$AWS_ENDPOINT_URL_S3"`；**不要** `aws configure set endpoint_url`（会改写默认 profile） |

**校验和陷阱**：新版 AWS SDK 会在预签名 PUT URL 中嵌入基于*空 body* 计算的校验和，导致任何真实上传被拒。设置 `requestChecksumCalculation: 'WHEN_REQUIRED'` 可恢复预期行为。

冒烟测试：`neon buckets create my-bucket`，然后对 `hello.txt` 执行 `PutObject` / `GetObject`。

---

## 4. 作用域凭据

> 来源：[Object storage authentication](https://neon.com/docs/storage/authentication)（更新于 2026-11-10）

对象存储复用与 **AI Gateway**（及 Functions）**相同的作用域凭据体系**：同一个凭据 API 签发分支作用域令牌，仅以 scope 区分。不涉及 AWS 账号或 IAM。

| Scope | 允许的操作 |
| --- | --- |
| `storage:read` | `GetObject`、`HeadObject`、`ListObjects(V2)`、`ListBuckets` |
| `storage:write` | 全部读操作，外加 `PutObject`、`DeleteObject`、`CreateBucket`、`DeleteBucket` |

服务端 `CopyObject` 需要**同时**具备两个 scope。不含任何存储 scope 的凭据，所有 S3 调用都返回 `403 AccessDenied`。已有凭据不能追加 scope。

**创建**：

- CLI：`neon credentials create --scope storage:read --scope storage:write --name my-app-credential`（在已 link 的目录中执行，或传 `--project-id` / `--branch`）。
- Console：**Connect → Storage** 标签页（提供 S3 client / Files SDK / Python / 原始 `.env` 代码片段；*Reveal*、*Copy*、*Rotate*），或 **Settings → Credentials → Create credential** 创建更窄权限的凭据。
- API：

```bash
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/credentials" \
  -H "Authorization: Bearer $NEON_API_KEY" -H "Content-Type: application/json" \
  -d '{"scopes": ["storage:read", "storage:write"], "principal_type": "user", "name": "my-app-credential"}'
```

响应字段：`token_id`（`nak_live_…`）、`token_id_short`、`name`、`api_token`（`nt_live_…`）、`s3_secret_access_key`（`nsk_live_` + 64 位十六进制）、`scopes`、`branch_id`、`created_at`、`expires_at`。

**过期**：可选 `expires_at`（RFC 3339，须在 1 分钟到 365 天之后，否则 `400`）。不设则永不过期。过期凭据返回 `403 InvalidAccessKeyId`，无法 reveal 或 rotate（`404`），但仍可 revoke。轮换会保留原过期时间。

---

## 5. S3 映射与分支绑定

> 来源：[Object storage authentication](https://neon.com/docs/storage/authentication)（更新于 2026-11-10）

| Neon 凭据字段 | S3 参数 |
| --- | --- |
| `token_id`（不是 `token_id_short`） | Access Key ID |
| `s3_secret_access_key`（不是 `api_token`） | Secret Access Key |
| 分支所在区域，如 `us-east-2` | Region |

使用自定义端点时，AWS SDK for JavaScript 必须设置 `forcePathStyle: true`。

**分支绑定**：凭据在其**锚定分支及所有后代分支**（预览、特性、CI 分支）上有效，对谱系之外的分支无效：

```
main  ──── credential valid here
  └── preview/feature-x  ──── and here
        └── preview/sub-branch  ──── and here
staging  ──── NOT valid (different lineage)
```

**Scope 最小化**：负责上传的服务端代码 → `storage:write`；只读取的客户端/CDN 代码 → `storage:read`；预签名 URL 在服务端用 `storage:write` 凭据签发。

**Neon Functions**：自动注入 `AWS_ACCESS_KEY_ID`、`AWS_SECRET_ACCESS_KEY`、`AWS_ENDPOINT_URL_S3`、`AWS_REGION`，绑定到函数的服务分支。它们只是默认值而非保留名：同名的用户自定义环境变量会覆盖它们。

---

## 6. 凭据生命周期与错误

> 来源：[Object storage authentication](https://neon.com/docs/storage/authentication)（更新于 2026-11-10）

| 操作 | CLI | API |
| --- | --- | --- |
| 拉取到 `.env`（本地开发） | `neon env pull --file .env.local`；用 `neon config status` 查看状态 | — |
| 列出（仅元数据：名称、Key ID、创建时间、最近使用时间） | `neon credentials list` | `GET .../branches/{branch_id}/credentials` |
| 再次显示密钥 | `neon credentials reveal <token_id>` | reveal API（reveal 功能上线前创建的凭据返回 `409`，改用 rotate） |
| 原地轮换（新密钥，`token_id` 不变） | `neon credentials rotate <token_id>` | rotate API |
| 吊销 | `neon credentials revoke <token_id>` | `DELETE .../credentials/{token_id}` |

| 错误 | 原因 | 修复 |
| --- | --- | --- |
| `403 InvalidAccessKeyId` | `token_id` 错误、已吊销或已过期 | 修正 `AWS_ACCESS_KEY_ID`；过期则新建凭据 |
| `403 SignatureDoesNotMatch` | 密钥错误 | 使用 `s3_secret_access_key`；丢失则重新 reveal |
| `403 AccessDenied` | 缺少 scope | 用 `storage:write` 重新创建 |
| `403 AccessDenied` | 分支不在凭据谱系内 | 使用本分支或祖先分支上创建的凭据 |
