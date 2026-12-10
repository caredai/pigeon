---
title: "Resumable Uploads with Uppy (Signing Endpoint, Companion, Browser Signing, tus)"
category: "Uploads"
lang: en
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

# Resumable Uploads with Uppy (Signing Endpoint, Companion, Browser Signing, tus)

> Languages: **English** | [简体中文](./resumable-uploads.zh-CN.md)

---

## 1. Resumption Mechanism & Method Matrix

> Source: [Resumable uploads](https://neon.com/docs/storage/uploads/resumable-uploads) (updated 2026-11-26)

Resumable uploads are **S3 multipart uploads whose state lives in Neon**, not in the browser or the app server. An upload can therefore resume in a new tab, after a server restart, or from another server instance. Every method makes the same S3 calls:

1. `CreateMultipartUpload` → returns an `UploadId`.
2. `UploadPart` → Neon stores each part as soon as its request finishes.
3. Resume: `ListParts` with the `UploadId`; the client re-sends only missing parts.
4. `CompleteMultipartUpload` joins the parts. **Until then the object does not exist** (`NoSuchKey`).
5. `AbortMultipartUpload` discards the parts; a canceled upload leaves no object.

| Method | Byte path | Use when |
| --- | --- | --- |
| Uppy + signing endpoint (**recommended**) | Browser → Neon | Simplest secure setup |
| Uppy Companion | Browser → Neon | You already run Companion, or want remote sources |
| Import from URLs / cloud services | Remote source → Companion → Neon | Users pick files from a URL, Google Drive, Dropbox, … |
| Browser-side signing | Browser → Neon | Trusted users (internal tools); no signing round-trips |
| Uppy + tus | Browser → your server → Neon | tus protocol (mobile, `tus-js-client`) |
| Golden Retriever | Add-on to any of the above | Survive a closed tab or browser crash |

**Prerequisites**: a bucket; a credential with `storage:write` (used by your server); and, for methods where the browser talks to Neon directly, a **CORS rule that exposes `ETag`** (Uppy reads each part's `ETag` to call `CompleteMultipartUpload`; without it parts upload but completion fails). tus needs no bucket CORS.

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

## 2. Abandoned Uploads & Gotchas

> Source: [Resumable uploads](https://neon.com/docs/storage/uploads/resumable-uploads) (updated 2026-11-26)

- **Abandoned uploads are never cleaned up automatically.** On AWS a lifecycle rule would abort them; Neon **stores lifecycle rules but does not run them**. Run your own job: page through `ListMultipartUploads` (`KeyMarker` / `UploadIdMarker`) and `AbortMultipartUpload` anything whose `Initiated` is older than a cutoff (e.g. 7 days, longer than your longest paused upload). Deploy it as a Neon Function with a schedule trigger.
- **`Location` is a path**: a completed multipart upload returns `Location` like `/my-bucket/uploads/video.mp4`, not a full URL.
- **Checksums**: sign upload URLs with a client created with `requestChecksumCalculation: 'WHEN_REQUIRED'` (and `responseChecksumValidation: 'WHEN_REQUIRED'`).

---

## 3. Signing Endpoint (Recommended)

> Source: [Resumable uploads with Uppy and a signing endpoint](https://neon.com/docs/storage/uploads/uppy-s3-multipart) (updated 2026-11-26)

The browser uploads parts straight to Neon; the backend exposes **one route** that presigns each S3 request Uppy asks for, so the credential stays server-side and the backend decides which keys a user may write. Uses `@uppy/aws-s3` 6's `signRequest` (earlier versions used separate callbacks such as `createMultipartUpload` / `signPart`).

| Uppy request | S3 command signed |
| --- | --- |
| `POST`, no `uploadId` | `CreateMultipartUpload` |
| `PUT` + `uploadId` | `UploadPart` |
| `GET` + `uploadId` | `ListParts` (resume) |
| `POST` + `uploadId` | `CompleteMultipartUpload` |
| `DELETE` + `uploadId` | `AbortMultipartUpload` (cancel) |
| `PUT`, no `uploadId` | `PutObject` (small files; return the signed `Content-Type` in `headers`) |
| `DELETE`, no `uploadId` | `DeleteObject` |

- **Authorize before signing**: the route signs whatever key the browser sends; e.g. require keys to start with the user's ID, or anyone can overwrite any object.
- Client: `shouldUseMultipart` (default: files > 100 MiB), `getChunkSize` (every part but the last ≥ **5 MiB**), `limit` (concurrent files; each file sends parts sequentially), `generateObjectKey` (default `{randomId}-{filename}`).
- `pauseResume` / `pauseAll` / `resumeAll` / `retryAll` / `cancelAll` need no extra server code. Resume → `ListParts`; network drop → `retryAll()` re-sends only the in-flight part; cancel → `AbortMultipartUpload`. Upload state sits in `uppy.getFile(id).s3Multipart` and is lost on reload without Golden Retriever.
- **POST policies** for small single-request uploads: return `createPresignedPost` `{ url, fields }` with `content-length-range` and `Content-Type` conditions; Neon enforces them at upload time (oversize → `400`). Not resumable; set `shouldUseMultipart: false`.

---

## 4. Uppy Companion & Remote Imports

> Source: [Resumable uploads with Uppy Companion](https://neon.com/docs/storage/uploads/uppy-companion) (updated 2026-11-26) · [Import files from URLs and cloud services with Uppy Companion](https://neon.com/docs/storage/uploads/uppy-remote-sources) (updated 2026-11-26)

**Companion** (Uppy's server, Node.js ≥ 22 for Companion 7) presigns every `@uppy/aws-s3` request; the browser still sends parts directly to Neon. Point its `s3` options at the branch: `endpoint`, `region`, `forcePathStyle: true`, `bucket`, `key`, `secret`, `awsClientOptions` with the `WHEN_REQUIRED` checksum settings, and `getKey` to choose object keys. Standalone env vars: `COMPANION_AWS_ENDPOINT`, `COMPANION_AWS_REGION`, `COMPANION_AWS_FORCE_PATH_STYLE=true`, `COMPANION_AWS_BUCKET`, `COMPANION_AWS_KEY`, `COMPANION_AWS_SECRET`. On resume Uppy calls `GET /s3/multipart/:uploadId` → Companion calls `ListParts`.

Limitations:

- Companion's **`/s3/sts` route is unsupported**: Neon has **no STS**.
- Companion signs every request it receives: put it behind app auth and use `getKey` to confine each user to a key prefix.
- Incomplete uploads still need the cleanup job.

**Remote imports** (`@uppy/url`, Google Drive, Dropbox, OneDrive, Box): Companion downloads from the source and uploads to Neon (source → Companion → Neon, bypassing the user's connection). Requires `companion.socket(server, options)` for progress, `enableUrlEndpoint: true` for URLs, and provider OAuth in `providerOptions`. On `upload-success`, remote files expose the key as `response.body.Key` (forwarded S3 response) vs. lowercase `key` for local files. Security: keep `allowLocalUrls: false` (SSRF), put Companion behind auth, and use `maxFileSize` (Companion's `s3.conditions` do not apply to server-side imports).

---

## 5. Browser-Side Signing with Short-Lived Credentials

> Source: [Sign Uppy uploads in the browser with short-lived credentials](https://neon.com/docs/storage/uploads/uppy-browser-signing) (updated 2026-11-26)

With `getCredentials`, `@uppy/aws-s3` signs in the browser; the backend makes one call per session to mint a credential. Neon has no STS, so the substitute is a **Neon credential with `expires_at`**, returned as `{ accessKeyId: token_id, secretAccessKey: s3_secret_access_key, sessionToken: '', expiration }` (no session token). Uppy's `s3Endpoint` is `<branch endpoint>/<bucket>` (path-style).

- **Security**: a Neon credential **cannot be limited to one bucket or key prefix**. `storage:write` can read, overwrite, and delete every object in every bucket on the branch *and its child branches*, and anyone with devtools can copy it. Use only for fully trusted users.
- **Expiry**: Uppy fetches credentials once per plugin instance and does not refresh when `expiration` passes; an expired credential fails the upload with `403 InvalidAccessKeyId`. Set `expires_at` beyond the longest session (1 minute – 365 days) and create a new Uppy instance per session.
- **Revocation**: each call creates a credential on the branch; revoke it after `upload-success` / `complete` (`DELETE .../credentials/{token_id}`).

---

## 6. tus Server & Golden Retriever Recovery

> Source: [Resumable uploads with Uppy and tus](https://neon.com/docs/storage/uploads/uppy-tus) (updated 2026-11-26) · [Recover Uppy uploads after a reload or crash](https://neon.com/docs/storage/uploads/uppy-golden-retriever) (updated 2026-11-26)

**tus** (`@tus/server` + `@tus/s3-store`, Node.js ≥ 22): browser → tus server → Neon multipart. One endpoint for web and mobile clients, no bucket CORS, and the server can inspect uploads in flight. `S3Store` takes `partSize` (≥ 5 MiB) and an `s3ClientConfig` with the same Neon settings. For upload `<id>` the store writes:

| Object | Content |
| --- | --- |
| `<id>` | The file, via multipart, completed on the last byte |
| `<id>.info` | JSON: ID, total size, tus metadata (filename, type), creation date |
| `<id>.part` | Leftover bytes smaller than `partSize` while in progress |

Resume offset = `<id>.info` + sizes from `ListParts` + size of `<id>.part`, which lets tus resume at an exact byte even though S3 parts are ≥ 5 MiB. Resume flow: `HEAD` → offset → `PATCH`. The server keeps no in-memory state, so any instance can resume any upload. `@uppy/tus` stores upload URLs in `localStorage` keyed by file fingerprint. Proxies must forward `Upload-Offset`, `Upload-Length`, `Tus-Resumable`, `Location` and stream bodies unbuffered; size the server for full upload bandwidth.

**Golden Retriever** persists Uppy state in the browser so uploads survive reload or crash. With `@uppy/aws-s3` it saves each file's `uploadId` and `key` (restore → `ListParts`); with `@uppy/tus` it saves the tus URL. Give each uploader a distinct Uppy `id`. On start it emits `restored`; uploads resume only after `restore-confirmed` (or the Dashboard prompt). Bytes are kept in IndexedDB only for files ≤ **10 MiB** (300 MiB total); larger files return as **ghosts** the user must re-select (matched by name, type, size, mtime; add them only after `restored`). Saved state expires after **24 h** (`expires` option); afterwards parts remain in the bucket until a cleanup job with a longer cutoff aborts them.
