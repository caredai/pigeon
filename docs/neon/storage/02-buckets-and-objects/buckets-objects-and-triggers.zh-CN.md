---
title: "桶、对象、分支语义与上传触发器"
category: "Buckets & Objects"
lang: zh-CN
canonical: "./buckets-objects-and-triggers.md"
fetched_at: "2026-12-09"
sources:
  - title: "Buckets"
    url: "https://neon.com/docs/storage/buckets"
    last_updated: "2026-11-25"
  - title: "Objects"
    url: "https://neon.com/docs/storage/objects"
    last_updated: "2026-11-25"
  - title: "Trigger on an object upload"
    url: "https://neon.com/docs/compute/functions/triggers/object-storage"
    last_updated: "2026-11-30"
---

# 桶、对象、分支语义与上传触发器

> 语言：[English](./buckets-objects-and-triggers.md) | **简体中文**

---

## 1. 桶管理

> 来源：[Buckets](https://neon.com/docs/storage/buckets)（更新于 2026-11-25）

**桶（bucket）**是对象的命名容器，**作用域为分支**。可通过四种途径管理：

| 操作 | Console | CLI | Neon API | S3 API |
| --- | --- | --- | --- | --- |
| 创建 | 分支 → **Object storage** 标签页 → **New bucket** | `neon buckets create <name> [--access-level public_read]` | `POST .../branches/{branch_id}/buckets` `{"name", "access_level"}` | `CreateBucket`（始终为 `private`） |
| 列出 | 桶列表 | `neon buckets list` | — | `ListBuckets` |
| 删除 | 桶菜单 | `neon buckets delete <name>` | — | `DeleteBucket` |

- 删除前桶**必须为空**。
- 在启用按项目权限的组织中，创建 `public_read` 桶需要项目 **Admin** 角色（Editor 可创建私有桶；组织 API Key 不受此检查约束）。

---

## 2. 访问级别

> 来源：[Buckets](https://neon.com/docs/storage/buckets)（更新于 2026-11-25）

| 访问级别 | 读 | 写 |
| --- | --- | --- |
| `private`（默认） | 需要有效凭据 | 需要有效凭据 |
| `public_read` | 匿名可读 | 需要有效凭据 |

- 访问级别**仅能在创建时**通过 Console、CLI 或 Neon API 设置，**之后不可修改**（只能新建桶再复制对象）。
- 通过 S3 协议调用 `PutBucketAcl`、`PutBucketPolicy`、`PutObjectAcl`，或在 `CreateBucket` / `PutObject` 上使用公开的 canned ACL，均返回 `501 Not Implemented`。
- 公开对象 URL：`https://<branch-id>.storage.c-<N>.<region>.aws.neon.tech/<bucket>/<key>`，只从项目所在区域提供（无 CDN）。如需自建 CDN，以**生产分支的端点**为源站，并在上传时设置 `Cache-Control`。预签名 URL 无法缓存（每个都唯一）。

---

## 3. 对象操作

> 来源：[Objects](https://neon.com/docs/storage/objects)（更新于 2026-11-25）

**对象（object）**包含键（桶内路径）、内容、内容类型及可选元数据（`x-amz-meta-*`）。

| 操作 | Files SDK | CLI（`neon buckets object …`） | S3 API |
| --- | --- | --- | --- |
| 上传 | `files.upload(key, body, { contentType, metadata })` | `put <bucket>/<key> --file <path> [--content-type]`（≤ 100 MiB，经预签名 URL） | `PutObject` |
| 下载 | `files.download(key)` | `get <bucket>/<key> [--file]` | `GetObject`（支持 `Range`） |
| 列出 | `files.list({ prefix })`（扁平） | `list <bucket>[/prefix] [--recursive]`（默认按目录折叠） | `ListObjectsV2`，支持 `Prefix` / `Delimiter`；超过 1,000 个键用 `ContinuationToken` 分页 |
| 删除单个 | `files.delete(key)` | `delete <bucket>/<key>` | `DeleteObject` |
| 批量删除 | `files.delete([keys])` | — | `DeleteObjects`（≤ 1,000 个键） |
| 按前缀删除 | — | `delete <bucket>/<prefix>/ --recursive` | Neon API：`DELETE .../buckets/{bucket}/objects-by-prefix?prefix=…` |

**分片上传**：单请求上传上限 **5 GiB**；分片上传上限 **10 GiB**（AWS 建议 100 MB 以上使用分片）。更高限额已在计划中：付费套餐将遵循标准 S3 限额（对象最大 5 TB）。`@aws-sdk/lib-storage` 的 `Upload` 与 boto3 的 `upload_file` 会在超过阈值时自动转为分片上传，每个分片独立重试。

**下载权限**：启用按项目权限时，读取对象*内容*需要 **Editor**。Console/CLI/API 在每次下载或生成预签名下载 URL 时检查角色；S3 SDK 用凭据签名，而只有 Editor 与 Admin 能创建或显示凭据。Viewer 可以列出桶和对象，但不能读取内容。

---

## 4. 预签名 URL

> 来源：[Objects](https://neon.com/docs/storage/objects)（更新于 2026-11-25）

- 有时效的 GET（下载）或 PUT（浏览器上传）URL，无需暴露凭据；最长有效期 **7 天**。
- SDK 用自身凭据在**本地**签名，因此签名时**没有角色检查**；URL 在过期前一直有效，**即使创建者已失去项目访问权限**。
- 可将 `ResponseContentDisposition`（及其他 `response-*` 覆盖项）签入 GET URL 以设定下载文件名；该覆盖受签名保护。
- Files SDK 的 `signedUploadUrl(key, { contentType, expiresIn })` 返回 `{ url, method, headers }`，浏览器必须原样携带三者。
- Neon 创建的桶带有默认的**全放行 CORS 规则**，浏览器无需额外配置即可使用预签名 URL（见 [S3 兼容性 § CORS](../04-reference/s3-compatibility-logs-and-troubleshooting.zh-CN.md#2-cors-与已知限制)）。

---

## 5. 分支语义

> 来源：[Buckets](https://neon.com/docs/storage/buckets)（更新于 2026-11-25）· [Objects](https://neon.com/docs/storage/objects)（更新于 2026-11-25）

桶和对象遵循**与 Postgres 分支相同的写时复制模型**：

- 新分支继承分叉时刻的**全部桶及其中对象**；不预先复制任何数据。
- 分叉后，在子分支上创建/删除桶，以及上传、覆盖、删除对象，**只对该子分支及其后代可见**——包括对分叉时已存在对象的修改。
- 父分支永远看不到子分支的变更。
- **从父分支重置（reset from parent）**：桶与对象**随数据库一起**重置到父分支的*当前*状态，子分支上的变更被丢弃。
- **分支恢复（restore，时间点恢复）**行为不同：只回滚 Postgres，**桶与对象保持不变**。

---

## 6. 对象创建函数触发器

> 来源：[Trigger on an object upload](https://neon.com/docs/compute/functions/triggers/object-storage)（更新于 2026-11-30）

`storage_object_created` 触发器在桶中创建对象时调用已部署的 **Neon Function**，可选按**区分大小写的键前缀**过滤。无需外部事件编排，也无需常驻计算监听桶（S3 原生的桶通知不受支持，这是其替代方案）。

**创建**（Console：*Functions → ⋮ → Manage Triggers*；CLI ≥ 4.21.0；API；或 `neon.ts`）：

```bash
neon triggers create --function-slug onupload --name record-uploads --bucket my-bucket --prefix 'uploads/'
```

```bash
curl -X POST "$API/projects/$PROJECT_ID/branches/$BRANCH_ID/triggers" \
  -H "Authorization: Bearer $NEON_API_KEY" -H "Content-Type: application/json" \
  -d '{"type": "storage_object_created", "function_slug": "onupload", "name": "record-uploads",
       "storage_object_created": {"bucket_name": "my-bucket", "prefix": "uploads/"},
       "function_path": "/", "enabled": true}'
```

```ts
// neon.ts — the bucket must also be declared under `buckets`
triggers: {
  "record-uploads": { type: "storage_object_created", function: "onupload", bucket: "my-bucket", prefix: "uploads/" },
},
```

API 返回 `201`，含 `trigger_id`、`version`、`inherited`。与定时触发器不同，没有 `schedule` / `next_run_at`。新触发器需几秒才生效。触发器名称在分支内唯一，**包括继承来的触发器**。

**调用信封**——向函数公开 URL 发送的 `POST`：

```json
{
  "version": 1,
  "invocation_id": "abc123…",
  "trigger": { "type": "storage_object_created", "id": "trigger-…", "name": "record-uploads" },
  "data": { "bucket_name": "my-bucket", "object_key": "uploads/report.csv" },
  "previous_attempts": [],
  "previous_attempts_omitted": 0
}
```

- 路由无需认证；通过 `X-Neon-Trigger-Invocation-Id` 头确认来源（Neon 会剥离客户端设置的 `X-Neon-*` 头）。
- 投递可能重试，处理函数必须**幂等**（如 `INSERT … ON CONFLICT DO NOTHING`）。
- 管理：`neon triggers list|get|update|enable|disable|delete`，或 `PATCH`（必须带 `type` 判别字段）。
- 可观测性：平台日志在 `neon.function.request` 下只有通用的 `invoke begin/end` 行；应在处理函数中打印对象键（`neon.function.app` scope）以追踪单次运行。传入的 `traceparent` 头可接入已有链路追踪。

| 错误 | 状态码 |
| --- | --- |
| 分支上触发器名称重复 | `409` |
| 缺少 `storage_object_created` 或 `bucket_name` | `400` |
| `function_path` 含查询串 | `400` |
| 分支上不存在该函数 slug | `404` |

请求体 schema 严格：未知字段会被拒绝。
