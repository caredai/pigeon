---
title: "基于 Uppy 的可恢复上传（签名端点、Companion、浏览器签名、tus）"
category: "Uploads"
lang: zh-CN
canonical: "./resumable-uploads.md"
fetched_at: "2026-12-09"
sources:
  - title: "Resumable uploads"
    url: "https://neon.com/docs/storage/uploads/resumable-uploads"
    last_updated: "2026-11-26"
  - title: "Resumable uploads with Uppy and a signing endpoint"
    url: "https://neon.com/docs/storage/uploads/uppy-s3-multipart"
    last_updated: "2026-11-26"
  - title: "Resumable uploads with Uppy Companion"
    url: "https://neon.com/docs/storage/uploads/uppy-companion"
    last_updated: "2026-11-26"
  - title: "Import files from URLs and cloud services with Uppy Companion"
    url: "https://neon.com/docs/storage/uploads/uppy-remote-sources"
    last_updated: "2026-11-26"
  - title: "Sign Uppy uploads in the browser with short-lived credentials"
    url: "https://neon.com/docs/storage/uploads/uppy-browser-signing"
    last_updated: "2026-11-26"
  - title: "Resumable uploads with Uppy and tus"
    url: "https://neon.com/docs/storage/uploads/uppy-tus"
    last_updated: "2026-11-26"
  - title: "Recover Uppy uploads after a reload or crash"
    url: "https://neon.com/docs/storage/uploads/uppy-golden-retriever"
    last_updated: "2026-11-26"
---

# 基于 Uppy 的可恢复上传（签名端点、Companion、浏览器签名、tus）

> 语言：[English](./resumable-uploads.md) | **简体中文**

---

## 1. 恢复机制与方案对比

> 来源：[Resumable uploads](https://neon.com/docs/storage/uploads/resumable-uploads)（更新于 2026-11-26）

可恢复上传即**状态保存在 Neon 中的 S3 分片上传**，而不是保存在浏览器或应用服务器里。因此上传可以在新标签页、服务器重启后或另一台服务器实例上继续。所有方案都发出相同的 S3 调用：

1. `CreateMultipartUpload` → 返回 `UploadId`。
2. `UploadPart` → 每个分片请求完成后 Neon 即存储该分片。
3. 恢复：带 `UploadId` 调用 `ListParts`，客户端只重传缺失分片。
4. `CompleteMultipartUpload` 合并分片。**在此之前对象不存在**（`NoSuchKey`）。
5. `AbortMultipartUpload` 丢弃分片；取消的上传不会留下对象。

| 方案 | 字节路径 | 适用场景 |
| --- | --- | --- |
| Uppy + 签名端点（**推荐**） | 浏览器 → Neon | 最简单的安全方案 |
| Uppy Companion | 浏览器 → Neon | 已在运行 Companion，或需要远程来源 |
| 从 URL / 云服务导入 | 远程来源 → Companion → Neon | 用户从 URL、Google Drive、Dropbox 等选择文件 |
| 浏览器端签名 | 浏览器 → Neon | 可信用户（内部工具），省去签名往返 |
| Uppy + tus | 浏览器 → 自有服务器 → Neon | 需要 tus 协议（移动端、`tus-js-client`） |
| Golden Retriever | 上述任一方案的附加组件 | 关闭标签页或浏览器崩溃后仍可恢复 |

**前提**：一个桶；一个具备 `storage:write` 的凭据（供服务器使用）；对于浏览器直连 Neon 的方案，还需要**暴露 `ETag` 的 CORS 规则**（Uppy 读取每个分片的 `ETag` 来调用 `CompleteMultipartUpload`；若未暴露，分片能上传但无法完成）。tus 方案不需要桶 CORS。

```typescript
await client.send(new PutBucketCorsCommand({
  Bucket: 'my-bucket',
  CORSConfiguration: { CORSRules: [{
    AllowedOrigins: ['https://app.example.com'],
    AllowedMethods: ['GET', 'PUT', 'POST', 'DELETE', 'HEAD'],
    AllowedHeaders: ['*'],
    ExposeHeaders: ['ETag', 'Location'],
    MaxAgeSeconds: 3000,
  }] },
}));
```

---

## 2. 废弃上传与注意事项

> 来源：[Resumable uploads](https://neon.com/docs/storage/uploads/resumable-uploads)（更新于 2026-11-26）

- **废弃的上传永远不会被自动清理。** 在 AWS 上通常用生命周期规则中止它们；Neon **会存储生命周期规则但不执行**。需自行运行清理任务：用 `ListMultipartUploads`（`KeyMarker` / `UploadIdMarker`）分页遍历，对 `Initiated` 早于截止时间（如 7 天，需长于最长的暂停上传）的上传调用 `AbortMultipartUpload`。可部署为带定时触发器的 Neon Function。
- **`Location` 是路径**：分片上传完成后返回的 `Location` 形如 `/my-bucket/uploads/video.mp4`，而非完整 URL。
- **校验和**：签发上传 URL 的客户端需设置 `requestChecksumCalculation: 'WHEN_REQUIRED'`（以及 `responseChecksumValidation: 'WHEN_REQUIRED'`）。

---

## 3. 签名端点（推荐）

> 来源：[Resumable uploads with Uppy and a signing endpoint](https://neon.com/docs/storage/uploads/uppy-s3-multipart)（更新于 2026-11-26）

浏览器直接向 Neon 上传分片；后端只暴露**一个路由**，为 Uppy 请求的每个 S3 操作生成预签名 URL，从而凭据留在服务端，且由后端决定用户可以写哪些键。使用 `@uppy/aws-s3` 6 的 `signRequest`（旧版本使用 `createMultipartUpload` / `signPart` 等独立回调）。

| Uppy 请求 | 签名的 S3 命令 |
| --- | --- |
| `POST`，无 `uploadId` | `CreateMultipartUpload` |
| `PUT` + `uploadId` | `UploadPart` |
| `GET` + `uploadId` | `ListParts`（恢复） |
| `POST` + `uploadId` | `CompleteMultipartUpload` |
| `DELETE` + `uploadId` | `AbortMultipartUpload`（取消） |
| `PUT`，无 `uploadId` | `PutObject`（小文件；在 `headers` 中返回签名时的 `Content-Type`） |
| `DELETE`，无 `uploadId` | `DeleteObject` |

- **签名前先鉴权**：该路由会对浏览器发来的任意键签名；例如要求键以用户 ID 开头，否则任何访客都能覆盖任意对象。
- 客户端参数：`shouldUseMultipart`（默认文件 > 100 MiB）、`getChunkSize`（除最后一片外每片 ≥ **5 MiB**）、`limit`（并发文件数；单个文件的分片顺序发送）、`generateObjectKey`（默认 `{randomId}-{filename}`）。
- `pauseResume` / `pauseAll` / `resumeAll` / `retryAll` / `cancelAll` 无需额外服务端代码。恢复 → `ListParts`；断网 → `retryAll()` 只重传在途分片；取消 → `AbortMultipartUpload`。上传状态保存在 `uppy.getFile(id).s3Multipart`，不加 Golden Retriever 则刷新页面后丢失。
- **POST policy** 适用于小文件单请求上传：返回 `createPresignedPost` 的 `{ url, fields }`，带 `content-length-range` 与 `Content-Type` 条件；Neon 在上传时校验（超限 → `400`）。不可恢复；需设置 `shouldUseMultipart: false`。

---

## 4. Uppy Companion 与远程导入

> 来源：[Resumable uploads with Uppy Companion](https://neon.com/docs/storage/uploads/uppy-companion)（更新于 2026-11-26）· [Import files from URLs and cloud services with Uppy Companion](https://neon.com/docs/storage/uploads/uppy-remote-sources)（更新于 2026-11-26）

**Companion**（Uppy 的服务端组件，Companion 7 需 Node.js ≥ 22）为 `@uppy/aws-s3` 的每个请求预签名；浏览器仍直接向 Neon 发送分片。将其 `s3` 选项指向分支：`endpoint`、`region`、`forcePathStyle: true`、`bucket`、`key`、`secret`、带 `WHEN_REQUIRED` 校验和设置的 `awsClientOptions`，以及用于决定对象键的 `getKey`。独立运行时的环境变量：`COMPANION_AWS_ENDPOINT`、`COMPANION_AWS_REGION`、`COMPANION_AWS_FORCE_PATH_STYLE=true`、`COMPANION_AWS_BUCKET`、`COMPANION_AWS_KEY`、`COMPANION_AWS_SECRET`。恢复时 Uppy 调用 `GET /s3/multipart/:uploadId` → Companion 调用 `ListParts`。

限制：

- Companion 的 **`/s3/sts` 路由不受支持**：Neon **没有 STS**。
- Companion 会为收到的每个请求签名：须置于应用认证之后，并用 `getKey` 把每个用户限制在独立的键前缀下。
- 未完成的上传仍需清理任务。

**远程导入**（`@uppy/url`、Google Drive、Dropbox、OneDrive、Box）：Companion 从来源下载再上传到 Neon（来源 → Companion → Neon，不经过用户网络）。需要 `companion.socket(server, options)` 推送进度、`enableUrlEndpoint: true` 支持 URL，以及在 `providerOptions` 中配置各云服务的 OAuth。`upload-success` 时，远程文件的键为 `response.body.Key`（转发的 S3 响应），本地文件则为小写 `key`。安全：生产环境保持 `allowLocalUrls: false`（防 SSRF）、将 Companion 置于认证之后，并用 `maxFileSize` 限制大小（Companion 的 `s3.conditions` 对服务端导入不生效）。

---

## 5. 基于短期凭据的浏览器端签名

> 来源：[Sign Uppy uploads in the browser with short-lived credentials](https://neon.com/docs/storage/uploads/uppy-browser-signing)（更新于 2026-11-26）

通过 `getCredentials`，`@uppy/aws-s3` 直接在浏览器中签名；后端每个会话只需调用一次来签发凭据。Neon 没有 STS，替代方案是**带 `expires_at` 的 Neon 凭据**，以 `{ accessKeyId: token_id, secretAccessKey: s3_secret_access_key, sessionToken: '', expiration }` 形式返回（无 session token）。Uppy 的 `s3Endpoint` 为 `<分支端点>/<桶名>`（路径风格）。

- **安全**：Neon 凭据**无法限定到单个桶或键前缀**。`storage:write` 可以读取、覆盖、删除该分支*及其子分支*上所有桶中的所有对象，且任何人打开开发者工具都能复制它。仅用于完全可信的用户。
- **过期**：Uppy 每个插件实例只获取一次凭据，`expiration` 到期后不会刷新；凭据过期会使上传以 `403 InvalidAccessKeyId` 失败。`expires_at` 应长于最长会话（1 分钟 – 365 天），并为每个新会话创建新的 Uppy 实例。
- **吊销**：每次调用都会在分支上创建一个凭据；在 `upload-success` / `complete` 后吊销（`DELETE .../credentials/{token_id}`）。

---

## 6. tus 服务器与 Golden Retriever 恢复

> 来源：[Resumable uploads with Uppy and tus](https://neon.com/docs/storage/uploads/uppy-tus)（更新于 2026-11-26）· [Recover Uppy uploads after a reload or crash](https://neon.com/docs/storage/uploads/uppy-golden-retriever)（更新于 2026-11-26）

**tus**（`@tus/server` + `@tus/s3-store`，Node.js ≥ 22）：浏览器 → tus 服务器 → Neon 分片上传。Web 与移动端共用一个端点，桶无需 CORS，服务器可在上传过程中检查数据。`S3Store` 接受 `partSize`（≥ 5 MiB）和使用相同 Neon 设置的 `s3ClientConfig`。对于上传 `<id>`，存储层写入：

| 对象 | 内容 |
| --- | --- |
| `<id>` | 文件本体，经分片上传，最后一个字节到达时完成 |
| `<id>.info` | JSON：ID、总大小、tus 元数据（文件名、类型）、创建时间 |
| `<id>.part` | 上传进行中，不足 `partSize` 的剩余字节 |

恢复偏移 = `<id>.info` + `ListParts` 返回的分片大小 + `<id>.part` 大小，因此即使 S3 分片 ≥ 5 MiB，tus 仍可从精确字节处恢复。恢复流程：`HEAD` → 偏移 → `PATCH`。服务器不在内存中保存状态，任何实例都能恢复任何上传。`@uppy/tus` 将上传 URL 按文件指纹存于 `localStorage`。反向代理须转发 `Upload-Offset`、`Upload-Length`、`Tus-Resumable`、`Location` 头并以流式、不缓冲方式转发请求体；服务器需按全部上传带宽配置。

**Golden Retriever** 将 Uppy 状态持久化在浏览器中，使上传在刷新或崩溃后可恢复。配合 `@uppy/aws-s3` 时保存每个文件的 `uploadId` 与 `key`（恢复 → `ListParts`）；配合 `@uppy/tus` 时保存 tus URL。每个上传器需使用不同的 Uppy `id`。启动时发出 `restored` 事件；仅在 `restore-confirmed`（或 Dashboard 提示被点击）后继续上传。文件字节仅对 ≤ **10 MiB** 的文件存入 IndexedDB（总计 300 MiB）；更大的文件以 **ghost** 形式恢复，需用户重新选择（按名称、类型、大小、修改时间匹配；须在 `restored` 之后添加）。保存的状态 **24 小时**后失效（`expires` 选项）；之后分片仍留在桶中，直到截止时间更长的清理任务将其中止。
