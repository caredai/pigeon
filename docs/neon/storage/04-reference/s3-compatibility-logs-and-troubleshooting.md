---
title: "S3 Compatibility, Bucket Logs & Troubleshooting"
category: "Reference"
lang: en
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

# S3 Compatibility, Bucket Logs & Troubleshooting

> Languages: **English** | [简体中文](./s3-compatibility-logs-and-troubleshooting.zh-CN.md)

---

## 1. Supported S3 Operations

> Source: [S3 compatibility](https://neon.com/docs/storage/s3-compatibility) (updated 2026-11-30)

Neon implements the core S3 API and works with `@aws-sdk/client-s3`, boto3, the AWS CLI, and other S3 tools. **Path-style addressing only.**

| Category | Operations | Notes |
| --- | --- | --- |
| **Buckets** | `ListBuckets`, `CreateBucket`, `HeadBucket`, `DeleteBucket` | Scoped to the current branch; delete requires an empty bucket |
| | `ListObjectsV2` | `prefix`, `delimiter`, `max-keys`, `continuation-token` |
| | `GetBucketLocation` | Returns the configured region |
| | `Get/Put/DeleteBucketCors` | Full CORS management |
| | `GetBucketAcl`, `GetBucketPolicy` | Read-only (stored values) |
| | `Get/Put/DeleteBucketTagging` | Supported |
| | `GetBucketVersioning` | Stored config; **not enforced** |
| | `Get/Put/DeleteBucketLifecycle` | Stored; **rules do not run** |
| | `Get/PutObjectLockConfiguration` | Stored; enforcement limited |
| | `Get/Put/DeletePublicAccessBlock` | Supported |
| **Objects** | `GetObject` | `Range`; `response-*` overrides on signed/presigned requests |
| | `HeadObject` | Honors `response-*` on signed requests |
| | `CopyObject` | Server-side; `x-amz-copy-source` may be fully URL-encoded; needs `storage:read` + `storage:write` |
| | `PutObject` | `Content-Type`, `Content-Disposition`, `Cache-Control`, `x-amz-meta-*` |
| | `DeleteObject` | **Soft-deletes on the current branch** |
| | `DeleteObjects` | ≤ 1,000 keys |
| | `GetObjectAcl` | Read-only |
| | `Get/Put/DeleteObjectTagging`, `GetObjectAttributes` | `GetObjectAttributes` returns ETag, size, checksum |
| **Multipart** | `CreateMultipartUpload`, `UploadPart`, `UploadPartCopy`, `CompleteMultipartUpload`, `AbortMultipartUpload`, `ListMultipartUploads`, `ListParts` | Full set |
| **Presigned** | Presigned GET / PUT (`X-Amz-Algorithm=AWS4-HMAC-SHA256`), browser form `POST`, `X-Amz-Expires` | Supported |

**Return `501 Not Implemented`**: `PutBucketAcl`, `PutBucketPolicy`, `PutObjectAcl` (use Console/API access levels instead); bucket notification configuration (SNS/SQS); bucket logging; bucket encryption configuration; replication; static website; transfer acceleration; `SelectObjectContent`; `RestoreObject`; `GetObjectTorrent`.

---

## 2. CORS and Known Limitations

> Source: [S3 compatibility](https://neon.com/docs/storage/s3-compatibility) (updated 2026-11-30)

**Default CORS**: buckets created by Neon (`neon.ts` or CLI) get a rule allowing origin `*`, any header, and `GET`/`PUT`/`POST`/`HEAD`/`DELETE`; `GetBucketCors` returns it. Buckets created with S3 `CreateBucket` have **no** CORS rule. `PutBucketCors` replaces the rule (preflights from other origins then get `403`). `OPTIONS` preflight is handled automatically. `DeleteBucketCors` removes CORS entirely (it does **not** restore the default), so browser access stops.

Known limitations:

- **Path-style only**; virtual-hosted-style (`bucket.host/key`) is unsupported.
- **SigV4 only**; SigV2 is rejected.
- **`response-*` overrides are ignored on anonymous requests** to `public_read` objects (stored headers are returned; AWS would return `400 InvalidRequest`). Use a presigned URL instead.
- **Lifecycle** and **versioning** configs are stored and echoed but not enforced; objects always return `x-amz-version-id: null`.
- **No bucket notifications** (use function triggers instead).
- **Branches, not regions**: buckets are branch-scoped and stored only in the project's region; `GetBucketLocation` returns the region string but bucket selection is always by branch.

---

## 3. Bucket Logs

> Source: [Object storage logs](https://neon.com/docs/storage/logs) (updated 2026-11-06)

Every S3 request, and every bucket/object **change** made through the Console or Neon API, streams a log line to the branch's **Monitoring → Storage** tab (or a bucket's menu → **View logs**):

```text
service_name:  neon-storage/my-bucket
scope_name:    neon.storage.s3.put
severity_text: INFO
body: { "operation": "PUT", "object_key": "path/to/object.parquet", "http_status": 200,
        "bytes": 4096, "duration_ms": 9.5, "request_id": "req-777", "remote_ip": "203.0.113.9" }
```

| `scope_name` | Meaning |
| --- | --- |
| `neon.storage.s3.<method>` (`get`, `put`, `delete`, `head`, `post`) | S3 request, named by **HTTP method**, not S3 operation (multipart calls appear under their method) |
| `neon.storage.api.<op>` (`create_bucket`, `delete_bucket`, `delete_object`, `delete_prefix`) | Change via Console / Neon API |

| Level | Derived from HTTP status |
| --- | --- |
| `INFO` | Everything else (success) |
| `WARN` | 4xx |
| `ERROR` | 5xx, including `501` for unsupported operations |

**Not logged**: S3 requests rejected before reaching the branch (bad signature, credential without access to the branch or without the needed scope); reads via Console/API; bucketless requests (`ListBuckets`, bucket list root). The access key ID is not shown. `503 SlowDown` and `501` log as `ERROR` purely because of the status code — they are a rate limit and an unsupported call respectively, not server failures. CLI: `neon logs query --source storage --since 1h`.

---

## 4. Troubleshooting: Auth & SDK Configuration

> Source: [Object storage troubleshooting](https://neon.com/docs/storage/troubleshooting) (updated 2026-10-23)

| Symptom | Cause | Fix |
| --- | --- | --- |
| `403 InvalidAccessKeyId` | Key ID wrong, missing, or revoked | Use `token_id`, not `token_id_short` |
| `403 SignatureDoesNotMatch` | Wrong secret | Use the full `s3_secret_access_key` (`nsk_live_` + 64 hex), not `api_token` |
| `403 AccessDenied` (scope) | `storage:read` only covers `GetObject`, `HeadObject`, `ListBuckets`, `ListObjectsV2` | Create a new credential with `storage:write` (scopes cannot be added) |
| `403 AccessDenied` (branch) | Credential issued on a non-ancestor branch | Use a credential from the target branch or an ancestor |
| Requests hit AWS | No custom endpoint | Set `endpoint` / `endpoint_url` |
| `NoSuchBucket` everywhere | Virtual-hosted addressing | `forcePathStyle: true` |
| `AWS2` / `AWSAccessKeyId` errors | SigV2 client | Use SigV4 |
| Anonymous GET → `403` | Bucket is `private` | Use a `public_read` bucket (set at creation via Console/API; `PutBucketAcl` → `501`) |

---

## 5. Troubleshooting: Operations & Performance

> Source: [Object storage troubleshooting](https://neon.com/docs/storage/troubleshooting) (updated 2026-10-23)

- **`501 Not Implemented`**: an unsupported operation (ACL/policy writes, notifications, server-side logging, …).
- **Lifecycle rules not running**: enforcement is not available yet; config is accepted and echoed only so tooling that reads it keeps working.
- **`EntityTooLarge`**: single-request `PutObject` > 5 GiB fails immediately; multipart fails at `CompleteMultipartUpload` once the assembled object exceeds 10 GiB. Use multipart for 5–10 GiB, split larger data, or contact support.
- **`503 SlowDown`**: per-IP or per-tenant rate limit, not a server failure. Use exponential backoff; honor `Retry-After`; AWS SDK retries handle it. Neon can raise the limit on request.
- **Large downloads time out mid-stream**: download in ranges (e.g. 10 MiB chunks), reading the total size from `Content-Range` (`bytes start-end/total`), not `ContentLength` (which is the chunk size).
