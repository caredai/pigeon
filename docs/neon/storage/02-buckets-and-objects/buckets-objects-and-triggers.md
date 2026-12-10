---
title: "Buckets, Objects, Branching Semantics & Upload Triggers"
category: "Buckets & Objects"
lang: en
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

# Buckets, Objects, Branching Semantics & Upload Triggers

> Languages: **English** | [简体中文](./buckets-objects-and-triggers.zh-CN.md)

---

## 1. Bucket Management

> Source: [Buckets](https://neon.com/docs/storage/buckets) (updated 2026-11-25)

A **bucket** is a named container for objects, **scoped to a branch**. Buckets can be managed from four surfaces:

| Action | Console | CLI | Neon API | S3 API |
| --- | --- | --- | --- | --- |
| Create | Branch → **Object storage** tab → **New bucket** | `neon buckets create <name> [--access-level public_read]` | `POST .../branches/{branch_id}/buckets` `{"name", "access_level"}` | `CreateBucket` (always `private`) |
| List | Bucket list | `neon buckets list` | — | `ListBuckets` |
| Delete | Bucket menu | `neon buckets delete <name>` | — | `DeleteBucket` |

- A bucket **must be empty** before deletion.
- In organizations with per-project permissions, creating a `public_read` bucket needs the project **Admin** role (Editors may create private buckets; organization API keys bypass this check).

---

## 2. Access Levels

> Source: [Buckets](https://neon.com/docs/storage/buckets) (updated 2026-11-25)

| Access level | Reads | Writes |
| --- | --- | --- |
| `private` (default) | Require a valid credential | Require a valid credential |
| `public_read` | Anonymous | Require a valid credential |

- The access level is set **only at creation** through the Console, CLI, or Neon API, and **cannot be changed later** (create a new bucket and copy objects instead).
- Through the S3 wire, `PutBucketAcl`, `PutBucketPolicy`, `PutObjectAcl`, and public canned ACLs on `CreateBucket` / `PutObject` return `501 Not Implemented`.
- Public object URL: `https://<branch-id>.storage.c-<N>.<region>.aws.neon.tech/<bucket>/<key>`, served from the project's region only (no CDN). To front it with your own CDN, use the **production branch's endpoint** as origin and set `Cache-Control` on upload. Presigned URLs are not cacheable (each is unique).

---

## 3. Object Operations

> Source: [Objects](https://neon.com/docs/storage/objects) (updated 2026-11-25)

An **object** has a key (path in the bucket), a body, a content type, and optional metadata (`x-amz-meta-*`).

| Operation | Files SDK | CLI (`neon buckets object …`) | S3 API |
| --- | --- | --- | --- |
| Upload | `files.upload(key, body, { contentType, metadata })` | `put <bucket>/<key> --file <path> [--content-type]` (≤ 100 MiB, via presigned URL) | `PutObject` |
| Download | `files.download(key)` | `get <bucket>/<key> [--file]` | `GetObject` (supports `Range`) |
| List | `files.list({ prefix })` (flat) | `list <bucket>[/prefix] [--recursive]` (folder-collapsed by default) | `ListObjectsV2` with `Prefix` / `Delimiter`; paginate past 1,000 keys with `ContinuationToken` |
| Delete one | `files.delete(key)` | `delete <bucket>/<key>` | `DeleteObject` |
| Delete batch | `files.delete([keys])` | — | `DeleteObjects` (≤ 1,000 keys) |
| Delete prefix | — | `delete <bucket>/<prefix>/ --recursive` | Neon API: `DELETE .../buckets/{bucket}/objects-by-prefix?prefix=…` |

**Multipart upload**: single-request uploads go up to **5 GiB**; multipart up to **10 GiB** (AWS recommends multipart above 100 MB). Higher limits are planned: paid plans are to follow standard S3 limits (objects up to 5 TB). `@aws-sdk/lib-storage` `Upload` and boto3 `upload_file` switch to multipart automatically above a threshold; each part retries independently.

**Download permission**: with per-project permissions, reading object *contents* requires **Editor**. The Console/CLI/API check the role on each download or presigned-download request; S3 SDKs sign with a credential, which only Editors and Admins can create or reveal. Viewers may list buckets and objects but not read contents.

---

## 4. Presigned URLs

> Source: [Objects](https://neon.com/docs/storage/objects) (updated 2026-11-25)

- Time-limited URLs for GET (download) or PUT (browser upload) without exposing credentials; maximum lifetime **7 days**.
- SDKs sign **locally** with their credential, so there is **no role check** at signing time, and a URL keeps working until it expires **even if its creator loses project access**.
- `ResponseContentDisposition` (and other `response-*` overrides) can be signed into a GET URL to set the download filename; the override is covered by the signature.
- Files SDK `signedUploadUrl(key, { contentType, expiresIn })` returns `{ url, method, headers }`, all of which the browser must send.
- Buckets created by Neon carry a default **allow-all CORS rule**, so browsers can use presigned URLs with no setup (see [S3 compatibility § CORS](../04-reference/s3-compatibility-logs-and-troubleshooting.md#2-cors-and-known-limitations)).

---

## 5. Branching Semantics

> Source: [Buckets](https://neon.com/docs/storage/buckets) (updated 2026-11-25) · [Objects](https://neon.com/docs/storage/objects) (updated 2026-11-25)

Buckets and objects follow the **same copy-on-write model as Postgres branching**:

- A new branch inherits **all buckets and the objects in them at fork time**; nothing is copied up front.
- After the fork, creating/deleting buckets and uploading, overwriting, or deleting objects on the child are visible **only on that child and its descendants** — including changes to objects that existed at fork time.
- The parent never sees child changes.
- **Reset from parent**: buckets and objects reset **together with the database** to the parent's *current* state; child changes are discarded.
- **Branch restore** (point-in-time) behaves differently: it rolls back Postgres but **leaves buckets and objects unchanged**.

---

## 6. Object-Created Function Triggers

> Source: [Trigger on an object upload](https://neon.com/docs/compute/functions/triggers/object-storage) (updated 2026-11-30)

A `storage_object_created` trigger invokes a deployed **Neon Function** when an object is created in a bucket, optionally filtered by a **case-sensitive key prefix**. No external event wiring and no compute kept running to watch the bucket (S3 bucket notifications themselves are not supported; this is the replacement).

**Create** (Console: *Functions → ⋮ → Manage Triggers*; CLI ≥ 4.21.0; API; or `neon.ts`):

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

The API returns `201` with `trigger_id`, `version`, and `inherited`. Unlike schedule triggers there is no `schedule` / `next_run_at`. A new trigger takes a few seconds to become active. Trigger names are unique per branch, **including inherited triggers**.

**Invocation envelope** — a `POST` to the function's public URL:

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

- The route is unauthenticated; verify origin via the `X-Neon-Trigger-Invocation-Id` header (Neon strips client-set `X-Neon-*` headers).
- Delivery may retry, so handlers must be **idempotent** (e.g. `INSERT … ON CONFLICT DO NOTHING`).
- Manage with `neon triggers list|get|update|enable|disable|delete`, or `PATCH` (must include the `type` discriminator).
- Observability: platform logs show generic `invoke begin/end` lines under `neon.function.request`; log the object key from the handler (`neon.function.app` scope) to trace a run. The incoming `traceparent` header links into existing traces.

| Error | Status |
| --- | --- |
| Duplicate trigger name on branch | `409` |
| Missing `storage_object_created` or `bucket_name` | `400` |
| Query string in `function_path` | `400` |
| Unknown function slug on branch | `404` |

The request body schema is strict: unknown fields are rejected.
