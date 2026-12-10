---
title: "S3 兼容性、桶日志与故障排查"
category: "Reference"
lang: zh-CN
canonical: "./s3-compatibility-logs-and-troubleshooting.md"
fetched_at: "2026-12-09"
sources:
  - title: "S3 compatibility"
    url: "https://neon.com/docs/storage/s3-compatibility"
    last_updated: "2026-11-30"
  - title: "Object storage logs"
    url: "https://neon.com/docs/storage/logs"
    last_updated: "2026-11-06"
  - title: "Object storage troubleshooting"
    url: "https://neon.com/docs/storage/troubleshooting"
    last_updated: "2026-10-23"
---

# S3 兼容性、桶日志与故障排查

> 语言：[English](./s3-compatibility-logs-and-troubleshooting.md) | **简体中文**

---

## 1. 支持的 S3 操作

> 来源：[S3 compatibility](https://neon.com/docs/storage/s3-compatibility)（更新于 2026-11-30）

Neon 实现了核心 S3 API，兼容 `@aws-sdk/client-s3`、boto3、AWS CLI 及其他 S3 工具。**仅支持路径风格寻址。**

| 类别 | 操作 | 说明 |
| --- | --- | --- |
| **桶** | `ListBuckets`、`CreateBucket`、`HeadBucket`、`DeleteBucket` | 作用于当前分支；删除要求桶为空 |
| | `ListObjectsV2` | `prefix`、`delimiter`、`max-keys`、`continuation-token` |
| | `GetBucketLocation` | 返回配置的区域 |
| | `Get/Put/DeleteBucketCors` | 完整 CORS 管理 |
| | `GetBucketAcl`、`GetBucketPolicy` | 只读（返回存储的值） |
| | `Get/Put/DeleteBucketTagging` | 支持 |
| | `GetBucketVersioning` | 存储配置；**不生效** |
| | `Get/Put/DeleteBucketLifecycle` | 存储配置；**规则不执行** |
| | `Get/PutObjectLockConfiguration` | 存储配置；执行有限 |
| | `Get/Put/DeletePublicAccessBlock` | 支持 |
| **对象** | `GetObject` | `Range`；签名/预签名请求支持 `response-*` 覆盖 |
| | `HeadObject` | 签名请求支持 `response-*` |
| | `CopyObject` | 服务端复制；`x-amz-copy-source` 可完整 URL 编码；需要 `storage:read` + `storage:write` |
| | `PutObject` | `Content-Type`、`Content-Disposition`、`Cache-Control`、`x-amz-meta-*` |
| | `DeleteObject` | **在当前分支上软删除** |
| | `DeleteObjects` | ≤ 1,000 个键 |
| | `GetObjectAcl` | 只读 |
| | `Get/Put/DeleteObjectTagging`、`GetObjectAttributes` | `GetObjectAttributes` 返回 ETag、大小、校验和 |
| **分片上传** | `CreateMultipartUpload`、`UploadPart`、`UploadPartCopy`、`CompleteMultipartUpload`、`AbortMultipartUpload`、`ListMultipartUploads`、`ListParts` | 全部支持 |
| **预签名** | 预签名 GET / PUT（`X-Amz-Algorithm=AWS4-HMAC-SHA256`）、浏览器表单 `POST`、`X-Amz-Expires` | 支持 |

**返回 `501 Not Implemented`**：`PutBucketAcl`、`PutBucketPolicy`、`PutObjectAcl`（改用 Console/API 设置访问级别）；桶通知配置（SNS/SQS）；桶日志；桶加密配置；复制；静态网站；传输加速；`SelectObjectContent`；`RestoreObject`；`GetObjectTorrent`。

---

## 2. CORS 与已知限制

> 来源：[S3 compatibility](https://neon.com/docs/storage/s3-compatibility)（更新于 2026-11-30）

**默认 CORS**：Neon 创建的桶（`neon.ts` 或 CLI）带有一条规则，允许来源 `*`、任意请求头以及 `GET`/`PUT`/`POST`/`HEAD`/`DELETE`；`GetBucketCors` 会返回它。用 S3 `CreateBucket` 创建的桶**没有** CORS 规则。`PutBucketCors` 会替换规则（之后其他来源的预检请求返回 `403`）。`OPTIONS` 预检自动处理。`DeleteBucketCors` 会彻底移除 CORS（**不会**恢复默认规则），浏览器访问随即失效。

已知限制：

- **仅路径风格**；不支持虚拟主机风格（`bucket.host/key`）。
- **仅 SigV4**；SigV2 被拒绝。
- **匿名请求忽略 `response-*` 覆盖**（针对 `public_read` 对象返回存储的头；AWS 会返回 `400 InvalidRequest`）。需改用预签名 URL。
- **生命周期**与**版本控制**配置被存储并回显，但不生效；对象始终返回 `x-amz-version-id: null`。
- **无桶通知**（改用函数触发器）。
- **按分支而非按区域**：桶作用于分支，只存储在项目所在区域；`GetBucketLocation` 返回区域字符串，但桶的选择始终基于分支。

---

## 3. 桶日志

> 来源：[Object storage logs](https://neon.com/docs/storage/logs)（更新于 2026-11-06）

每个 S3 请求，以及通过 Console 或 Neon API 对桶/对象做出的每次**变更**，都会向分支的 **Monitoring → Storage** 标签页（或桶菜单 → **View logs**）输出一行日志：

```text
service_name:  neon-storage/my-bucket
scope_name:    neon.storage.s3.put
severity_text: INFO
body: { "operation": "PUT", "object_key": "path/to/object.parquet", "http_status": 200,
        "bytes": 4096, "duration_ms": 9.5, "request_id": "req-777", "remote_ip": "203.0.113.9" }
```

| `scope_name` | 含义 |
| --- | --- |
| `neon.storage.s3.<method>`（`get`、`put`、`delete`、`head`、`post`） | S3 请求，按 **HTTP 方法**命名而非 S3 操作名（分片上传调用也归入其 HTTP 方法） |
| `neon.storage.api.<op>`（`create_bucket`、`delete_bucket`、`delete_object`、`delete_prefix`） | 通过 Console / Neon API 做出的变更 |

| 级别 | 由 HTTP 状态码决定 |
| --- | --- |
| `INFO` | 其余（成功请求） |
| `WARN` | 4xx |
| `ERROR` | 5xx，包括不支持操作的 `501` |

**不记录**：在到达分支前即被拒绝的 S3 请求（签名错误、凭据无权访问该分支或缺少所需 scope）；通过 Console/API 的读取；无桶请求（`ListBuckets`、桶列表根路径）。日志不显示 Access Key ID。`503 SlowDown` 与 `501` 被记为 `ERROR` 纯粹因为状态码——它们分别是限流和不支持的调用，而非服务故障。CLI：`neon logs query --source storage --since 1h`。

---

## 4. 故障排查：认证与 SDK 配置

> 来源：[Object storage troubleshooting](https://neon.com/docs/storage/troubleshooting)（更新于 2026-10-23）

| 现象 | 原因 | 修复 |
| --- | --- | --- |
| `403 InvalidAccessKeyId` | Key ID 错误、缺失或已吊销 | 使用 `token_id`，而非 `token_id_short` |
| `403 SignatureDoesNotMatch` | 密钥错误 | 使用完整的 `s3_secret_access_key`（`nsk_live_` + 64 位十六进制），而非 `api_token` |
| `403 AccessDenied`（scope） | `storage:read` 只覆盖 `GetObject`、`HeadObject`、`ListBuckets`、`ListObjectsV2` | 新建带 `storage:write` 的凭据（无法追加 scope） |
| `403 AccessDenied`（分支） | 凭据签发于非祖先分支 | 使用目标分支或其祖先分支上的凭据 |
| 请求发到了 AWS | 未设置自定义端点 | 设置 `endpoint` / `endpoint_url` |
| 所有请求 `NoSuchBucket` | 使用了虚拟主机风格寻址 | `forcePathStyle: true` |
| `AWS2` / `AWSAccessKeyId` 错误 | 客户端使用 SigV2 | 改用 SigV4 |
| 匿名 GET → `403` | 桶为 `private` | 使用 `public_read` 桶（创建时通过 Console/API 设置；`PutBucketAcl` → `501`） |

---

## 5. 故障排查：操作与性能

> 来源：[Object storage troubleshooting](https://neon.com/docs/storage/troubleshooting)（更新于 2026-10-23）

- **`501 Not Implemented`**：调用了不支持的操作（ACL/策略写入、通知、服务端日志等）。
- **生命周期规则不执行**：尚未支持执行；接受并回显配置只是为了让读取它的工具继续工作。
- **`EntityTooLarge`**：单请求 `PutObject` 超过 5 GiB 立即失败；分片上传在合并后的对象超过 10 GiB 时于 `CompleteMultipartUpload` 失败。5–10 GiB 用分片上传，更大的数据拆分存储或联系支持。
- **`503 SlowDown`**：按 IP 或按租户的限流，并非服务故障。使用指数退避；遵循 `Retry-After`；AWS SDK 的重试会自动处理。可申请提高限额。
- **大文件下载中途超时**：按 Range 分块下载（如每块 10 MiB），从 `Content-Range`（`bytes start-end/total`）读取总大小，而不是 `ContentLength`（那是分块大小）。
