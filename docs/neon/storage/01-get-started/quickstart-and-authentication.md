---
title: "Quickstart, Branch Endpoints & Scoped Credentials"
category: "Get Started"
lang: en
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

# Quickstart, Branch Endpoints & Scoped Credentials

> Languages: **English** | [简体中文](./quickstart-and-authentication.zh-CN.md)

---

## 1. Provisioning Flows

> Source: [Get started with Object Storage](https://neon.com/docs/storage/get-started) (updated 2026-11-30)

**Prerequisite**: the project must be in a supported region: `aws-us-east-2`, `aws-us-east-1`, `aws-eu-central-1`, or `aws-ap-southeast-1`.

Neon offers two ways to enable storage and obtain credentials:

| Flow | Steps | Result |
| --- | --- | --- |
| **`neon.ts` (recommended)** | `npm install @neon/config` → `neon link` (pick project/branch) → declare buckets under the top-level `buckets` key → `neon deploy` | Buckets provisioned on the linked branch; `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_ENDPOINT_URL_S3`, `AWS_REGION` written to `.env` (or `.env.local`). `neon env pull` re-pulls them. |
| **Manual (API / CLI, for CI & production)** | `GET .../branches/{branch_id}/storage` → `POST .../branches/{branch_id}/credentials` → create bucket | You set the four `AWS_*` variables yourself. |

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

`neon config add bucket my-bucket [--access public_read]` edits `neon.ts` for you.

- **AWS variable collision**: the injected names are the AWS standard ones, so *every* AWS SDK client in the app picks them up. If the app also calls real AWS (SES, its own S3), store the Neon values under custom names and pass them to the storage client explicitly.
- **Branch readiness**: branch creation is asynchronous; wait until a new branch is ready before calling storage APIs.
- **Vercel**: `neon deploy` / `neon env pull` only write the local env file, and the Vercel integrations do not set storage variables; add them manually.
- **Neon Functions**: `AWS_*` credentials are injected automatically when a bucket is declared in `neon.ts`.

---

## 2. Branch Storage Endpoint

> Source: [Get started with Object Storage](https://neon.com/docs/storage/get-started) (updated 2026-11-30)

Each branch has its own S3 endpoint. Query it from the Neon API:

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

- Hostname pattern: `https://<branch-id>.storage.c-<N>.<region>.aws.neon.tech` — the **branch ID is the host**, the bucket goes in the path.
- A `404` means storage is unavailable for that branch. There is **no separate "enable storage" API call**: storage is on by default in supported regions (or via the `neon.ts` flow).

---

## 3. Client Configuration

> Source: [Get started with Object Storage](https://neon.com/docs/storage/get-started) (updated 2026-11-30)

| Client | Packages | Neon-specific settings |
| --- | --- | --- |
| **Files SDK** | `files-sdk` + `@aws-sdk/*` peer deps | `new Files({ adapter: neon({ bucket }) })`; the `files-sdk/neon` adapter reads `AWS_*` env vars (or takes `endpoint`, `region`, `accessKeyId`, `secretAccessKey`) |
| **AWS SDK for JS v3** | `@aws-sdk/client-s3`, `@aws-sdk/s3-request-presigner` | `endpoint`, `forcePathStyle: true`, and `requestChecksumCalculation: 'WHEN_REQUIRED'` |
| **boto3** | `boto3` | `endpoint_url` |
| **AWS CLI** | — | Pass `--endpoint-url "$AWS_ENDPOINT_URL_S3"` per command; do **not** `aws configure set endpoint_url` (it would redirect the default profile) |

**Checksum pitfall**: recent AWS SDK versions embed a checksum computed from an *empty body* into presigned PUT URLs, which rejects any real upload. `requestChecksumCalculation: 'WHEN_REQUIRED'` restores the expected behavior.

Smoke test: `neon buckets create my-bucket`, then `PutObject` / `GetObject` on `hello.txt`.

---

## 4. Scoped Credentials

> Source: [Object storage authentication](https://neon.com/docs/storage/authentication) (updated 2026-11-10)

Object Storage reuses the **same scoped-credential system as AI Gateway** (and Functions): one credential API mints branch-scoped tokens that differ only by scope. No AWS account or IAM is involved.

| Scope | Allows |
| --- | --- |
| `storage:read` | `GetObject`, `HeadObject`, `ListObjects(V2)`, `ListBuckets` |
| `storage:write` | All reads plus `PutObject`, `DeleteObject`, `CreateBucket`, `DeleteBucket` |

A server-side `CopyObject` needs **both** scopes. A credential without any storage scope gets `403 AccessDenied` on every S3 call. Scopes cannot be added to an existing credential.

**Create**:

- CLI: `neon credentials create --scope storage:read --scope storage:write --name my-app-credential` (in a linked directory, or with `--project-id` / `--branch`).
- Console: **Connect → Storage** tab (snippets for S3 client / Files SDK / Python / raw `.env`; *Reveal*, *Copy*, *Rotate*), or **Settings → Credentials → Create credential** for a narrower credential.
- API:

```bash
curl -X POST "https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/credentials" \
  -H "Authorization: Bearer $NEON_API_KEY" -H "Content-Type: application/json" \
  -d '{"scopes": ["storage:read", "storage:write"], "principal_type": "user", "name": "my-app-credential"}'
```

Response fields: `token_id` (`nak_live_…`), `token_id_short`, `name`, `api_token` (`nt_live_…`), `s3_secret_access_key` (`nsk_live_` + 64 hex), `scopes`, `branch_id`, `created_at`, `expires_at`.

**Expiry**: optional `expires_at` (RFC 3339, between 1 minute and 365 days ahead; otherwise `400`). Omitted → never expires. An expired credential returns `403 InvalidAccessKeyId`, cannot be revealed or rotated (`404`), but can still be revoked. Rotation keeps the expiry.

---

## 5. Mapping to S3 and Branch Binding

> Source: [Object storage authentication](https://neon.com/docs/storage/authentication) (updated 2026-11-10)

| Neon credential field | S3 parameter |
| --- | --- |
| `token_id` (not `token_id_short`) | Access Key ID |
| `s3_secret_access_key` (not `api_token`) | Secret Access Key |
| Branch region, e.g. `us-east-2` | Region |

`forcePathStyle: true` is required in the AWS SDK for JavaScript with a custom endpoint.

**Branch binding**: a credential is valid on its **anchor branch and every descendant** (preview, feature, CI branches), but not on branches outside that lineage:

```
main  ──── credential valid here
  └── preview/feature-x  ──── and here
        └── preview/sub-branch  ──── and here
staging  ──── NOT valid (different lineage)
```

**Scope hygiene**: server code that uploads → `storage:write`; client/CDN code that only fetches → `storage:read`; presigned URLs are signed server-side from a `storage:write` credential.

**Neon Functions**: `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_ENDPOINT_URL_S3`, `AWS_REGION` are injected automatically, bound to the function's serving branch. They are defaults, not reserved names: user-defined env vars with the same name override them.

---

## 6. Credential Lifecycle & Errors

> Source: [Object storage authentication](https://neon.com/docs/storage/authentication) (updated 2026-11-10)

| Action | CLI | API |
| --- | --- | --- |
| Pull to `.env` (local dev) | `neon env pull --file .env.local`; status via `neon config status` | — |
| List (metadata only: name, key ID, created, last used) | `neon credentials list` | `GET .../branches/{branch_id}/credentials` |
| Reveal secrets again | `neon credentials reveal <token_id>` | reveal API (credentials created before reveal existed → `409`; rotate instead) |
| Rotate in place (new secret, same `token_id`) | `neon credentials rotate <token_id>` | rotate API |
| Revoke | `neon credentials revoke <token_id>` | `DELETE .../credentials/{token_id}` |

| Error | Cause | Fix |
| --- | --- | --- |
| `403 InvalidAccessKeyId` | `token_id` wrong, revoked, or expired | Fix `AWS_ACCESS_KEY_ID`; create a new credential if expired |
| `403 SignatureDoesNotMatch` | Wrong secret | Use `s3_secret_access_key`; reveal again if lost |
| `403 AccessDenied` | Missing scope | Recreate with `storage:write` |
| `403 AccessDenied` | Branch outside the credential's lineage | Use a credential from this branch or an ancestor |
