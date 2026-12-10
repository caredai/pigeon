---
title: "Neon Object Storage Documentation"
category: "Overview"
lang: en
canonical: "./README.md"
fetched_at: "2026-12-09"
sources:
  - title: "Neon Object Storage"
    url: "https://neon.com/docs/storage/overview"
    last_updated: "2026-12-08"
---

# Neon Object Storage Documentation

> Languages: **English** | [简体中文](./README.zh-CN.md)

> Source: [Neon Object Storage](https://neon.com/docs/storage/overview) (updated 2026-12-08)

This directory contains a structured, provenance-tracked engineering summary of the **Neon Object Storage** product documentation: all **15** pages under `Object Storage` in the docs navigation starting from [`https://neon.com/docs/storage/overview`](https://neon.com/docs/storage/overview), plus the **object-upload Function Trigger** page that the overview lists under *Explore features* (16 pages in total).

- **Canonical version**: English (`*.md`)
- **Chinese companion**: Simplified Chinese (`*.zh-CN.md`)
- **Full provenance ledger**: [SOURCES.md](./SOURCES.md) (tracks all 16 official pages, their URLs, upstream `last_updated` dates, and local document mappings)

---

## Product Overview

**Neon Object Storage** is S3-style object storage built into a Neon project. Its defining property is that **files branch with the database**: each branch has its own copy-on-write view of buckets and objects, reached at a per-branch S3 endpoint and authenticated with a Neon scoped credential.

| Capability | Summary | Deep-Dive Doc |
| --- | --- | --- |
| **Branches with the database** | Each branch has its own view of storage; reset-from-parent resets storage too (PITR restore does not). | [Buckets & Objects § 5](./02-buckets-and-objects/buckets-objects-and-triggers.md#5-branching-semantics) |
| **Copy-on-write forking** | Children inherit the parent's objects at fork time with no data copied. | [Buckets & Objects](./02-buckets-and-objects/buckets-objects-and-triggers.md) |
| **S3-style access** | AWS SDKs, boto3, AWS CLI, or the Files SDK against the branch endpoint; a subset of the S3 API, path-style + SigV4 only. | [S3 Compatibility](./04-reference/s3-compatibility-logs-and-troubleshooting.md) |
| **One credential system** | Same branch-scoped credentials as AI Gateway and Functions (`storage:read` / `storage:write`). | [Quickstart & Authentication](./01-get-started/quickstart-and-authentication.md) |
| **Separate from compute** | Storage requests bypass the Postgres compute: they work while it is suspended and do not wake it. | — |
| **Event-driven** | `storage_object_created` triggers invoke a Neon Function on upload. | [Buckets & Objects § 6](./02-buckets-and-objects/buckets-objects-and-triggers.md#6-object-created-function-triggers) |
| **Resumable uploads** | Browser uploads via Uppy over S3 multipart, with state kept in Neon. | [Resumable Uploads](./03-uploads/resumable-uploads.md) |
| **Logs** | Per-bucket request logs in the Console and `neon logs`. | [Reference § 3](./04-reference/s3-compatibility-logs-and-troubleshooting.md#3-bucket-logs) |

**Starter templates** (`neondatabase/examples`, provisioned with `neon deploy`, which declares buckets in `neon.ts` and injects S3 credentials): `files-sdk` (standalone upload to a `public_read` bucket, prints presigned URLs) and `ai-sdk` (a Neon Function that stores generated images in a private bucket, records metadata in Postgres, and serves them via presigned URLs). Start one with `neon bootstrap --template <name>`.

---

## Limits

| Limit | Value |
| --- | --- |
| Object size, single-request upload | 5 GiB |
| Object size, multipart upload | 10 GiB (paid plans are planned to follow S3: up to 5 TB) |
| `neon buckets object put` (CLI) per file | 100 MiB |
| Free plan storage | 5 GB per project |
| Paid plans | No fixed limit on total storage or object count; metered per GB |
| Presigned URL lifetime | Up to 7 days |
| Batch delete | 1,000 keys per request |

Behavioral limits:

- **Regions**: `aws-us-east-2`, `aws-us-east-1`, `aws-eu-central-1`, `aws-ap-southeast-1` (expanding toward all regions).
- **Single region, no CDN**: objects live only in the project's region and every request (including `public_read` and presigned reads) is served from there. Put your own CDN in front of a `public_read` bucket for global delivery.
- **Rate limiting**: heavy use may return `503 SlowDown`; back off and retry.
- **Network controls**: IP Allow and Private Networking **do not** protect Object Storage; access is controlled only by credentials.
- **Usage**: the **Object storage** row in the branch Overview's **Project** panel shows usage across all branches of the project.

---

## Documentation Map

| Section | Document (EN) | Companion (ZH-CN) | Source Pages | Scope |
| --- | --- | --- | ---: | --- |
| **00. Overview** | [README.md](./README.md) | [README.zh-CN.md](./README.zh-CN.md) | 1 | Product overview, limits & navigation map |
| **01. Get Started** | [quickstart-and-authentication.md](./01-get-started/quickstart-and-authentication.md) | [quickstart-and-authentication.zh-CN.md](./01-get-started/quickstart-and-authentication.zh-CN.md) | 2 | `neon.ts` vs. manual provisioning, branch storage endpoint, client setup, scoped credentials, S3 mapping, branch binding, credential lifecycle |
| **02. Buckets & Objects** | [buckets-objects-and-triggers.md](./02-buckets-and-objects/buckets-objects-and-triggers.md) | [buckets-objects-and-triggers.zh-CN.md](./02-buckets-and-objects/buckets-objects-and-triggers.zh-CN.md) | 3 | Bucket CRUD, access levels, object operations, multipart, presigned URLs, branching semantics, object-created Function Triggers |
| **03. Uploads** | [resumable-uploads.md](./03-uploads/resumable-uploads.md) | [resumable-uploads.zh-CN.md](./03-uploads/resumable-uploads.zh-CN.md) | 7 | Multipart resumption, CORS, abandoned-upload cleanup, Uppy signing endpoint, Companion & remote imports, browser signing, tus, Golden Retriever |
| **04. Reference** | [s3-compatibility-logs-and-troubleshooting.md](./04-reference/s3-compatibility-logs-and-troubleshooting.md) | [s3-compatibility-logs-and-troubleshooting.zh-CN.md](./04-reference/s3-compatibility-logs-and-troubleshooting.zh-CN.md) | 3 | Supported / unsupported S3 operations, CORS, known limitations, bucket logs, troubleshooting |
| **Provenance** | [SOURCES.md](./SOURCES.md) | — | 16 / 16 | Complete source inventory and sync tracking ledger |
