# Pigeon Architecture Blueprint

> **English** | [简体中文](architecture.zh-CN.md)

> Related docs: [Roadmap](roadmap.md) · [PostgreSQL Fork & Modification Workflow](postgres-fork.md) · [PG 19 Development Plan](pg19-dev-plan.md) · [Neon Postgres Reference](neon/postgres/README.md) · [Neon Platform Manage & Operate Reference](neon/manage/README.md)

Pigeon is an open-source, **single-region autonomous control plane** for serverless PostgreSQL built on top of [Neon](https://github.com/neondatabase/neon) and [NeonVM / neon-autoscaling](https://github.com/neondatabase/autoscaling). It orchestrates multi-tenant projects, branches, endpoints, NeonVM compute lifecycles, scale-to-zero, PITR/restore workflows, compute image maintenance, and usage metering within a region, and can be operated standalone or integrated as a regional cell behind any upstream cloud platform.

---

## 1. Scope & Engineering Principles

### 1.1 Goals

- **Single-region autonomy**: Each Pigeon instance manages one region (`region_id`) with its own Kubernetes cluster, Neon data plane, metadata database, and object storage bucket. Data-plane hot paths (proxy authentication, IP allowlisting, compute wake-up) execute strictly inside the region with zero runtime dependency on external platforms.
- **Clean separation from Neon**: No multi-tenant control logic goes into `neon`; the `neon` and `neon-postgres` forks carry only the PG 19 adaptation and necessary defect fixes (see the [fork doc](postgres-fork.md)). All multi-tenant control logic, branch state machines, compute orchestration, and metering live in Pigeon.
- **Platform-agnostic open contract**: Pigeon has no built-in user, organization, or billing-plan model. Any upstream cloud platform integrates via strongly typed Connect/gRPC/REST APIs, numeric resource limits, and Standard Webhooks metering pushes.
- **Single binary, multiple roles**: One `CGO_ENABLED=0` Go binary (`cmd/pigeon`) runs as `all`, `api`, or `worker` depending on deployment flags.
- **Ports & adapters**: Domain logic and orchestration (`libs/core`, `libs/control`) have zero infrastructure imports; `apps/server` is the sole composition root.

### 1.2 Non-Goals

- Global user accounts, organizations, RBAC, invoicing, or payment processing (owned by upstream cloud platforms).
- Re-implementing Neon's storage engine (`pageserver`, `safekeeper`, `storage_controller`) or wire-protocol proxy (`proxy`).
- Cross-region shared storage for a single project (cross-region replication uses standard PostgreSQL logical replication between independent regional projects).
- In-place PG major version upgrades (as in Neon, a project's PG major version is fixed at creation; upgrading means creating a new project and migrating data).

### 1.3 Engineering Rules

1. **No CGO**: All Go binaries compile with `CGO_ENABLED=0`.
2. **Independent Go modules**: Every directory under `apps/*` and `libs/*` is an independent Go module joined by `go.work`, with relative `replace` directives so `GOWORK=off go mod tidy` and `go test ./...` work standalone. Nx is strictly a task orchestrator and cache layer (`tools/nx-go`), with no application TypeScript code. (Decided 2026-12-07: multi-module + Nx, scaffolded in Phase 0. `depguard` in `.golangci.yml` enforces the layering inside and across modules.)
3. **Contract-first**: `libs/proto` is the single source of truth for external control APIs and metering payloads.
4. **Enforced dependency direction**: `.golangci.yml` (`depguard`) enforces strict layering at lint time.
5. **Explicit SQL, no ORM**: Declarative SQL schema in `libs/store/schema/` managed by Atlas and compiled to type-safe Go via `sqlc` + `pgx/v5`.
6. **Transactional job enqueue**: Multi-step state mutations and their follow-up background jobs or metering pushes commit atomically in PostgreSQL via River.
7. **Every mutation is an Operation**: Each write that changes data-plane state is persisted as an `Operation` record and executed by River; conflicting mutations on the same project/branch are serialized (see §4.3). The hot path (proxy auth and wake-up) is the exception and must complete synchronously.

---

## 2. Technology Stack

| Layer | Selection | Rationale |
| :--- | :--- | :--- |
| **Language & Toolchain** | **Go 1.27+ (`CGO_ENABLED=0`)**, `go.work`, `mise.toml`, **Nx** (`tools/nx-go`) | Static binaries; modern stdlib (`log/slog`, `iter.Seq`, `testing/synctest`, `net/http` routing patterns); `mise` pins tool versions; Nx provides `affected` builds and caching across Go modules. |
| **Contract & RPC** | **Protobuf `edition = "2023"` (Opaque API)**, **Buf**, **Connect-Go** (`connectrpc.com/connect` v1.21.1, the current major version v1, checked and pinned 2026-12-07), **`protovalidate`** | Strong schema evolution (`buf breaking`) for rolling regional upgrades; HTTP/1.1 & HTTP/2 friendly across WAN/LBs; declarative request validation in interceptors. Long-running work follows the AIP-151 `Operation` pattern. |
| **REST & OpenAPI** | **`connectrpc.com/vanguard`**, `protoc-gen-connect-openapi` | Serves Connect, gRPC, gRPC-Web, and AIP-style REST/JSON from one `http.Handler` using `google.api.http` annotations. |
| **Data-Plane Hooks** | Stdlib **`net/http`** | Native implementations of the HTTP interfaces the Neon data plane expects: the proxy `cplane-v1` protocol (`get_endpoint_access_control`, `wake_compute`, `endpoints/{id}/jwks`), `compute_ctl` spec pull, `storage_controller` callbacks (`notify-attach`, `notify-safekeepers`, `import_complete`), pageserver/proxy/autoscaler-agent metering ingestion, plus `/healthz`, `/readyz`, and `/metrics`. Payloads and error semantics are in §5.1. |
| **Metadata Store** | **PostgreSQL 17/18**, **`pgx/v5`**, **`sqlc`**, **Atlas**, **UUIDv7** | Zero-reflection typed queries; declarative schema-to-migration workflow; time-ordered primary keys. |
| **Background Jobs & Scheduler** | **`riverqueue/river`** (PostgreSQL) | Transactional enqueue with business writes, unique jobs, periodic schedules (scale-to-zero, TTL, archiver, slot GC, maintenance restarts, deferred purge), and leader election—without operating Redis/RabbitMQ. Stable throughput (5k–10k+ jobs/s) exceeds single-region control-plane needs by >100×. |
| **Hot-Path Cache** | In-process LRU + **Valkey** (`valkey-go`) behind `libs/cache` | Sub-millisecond proxy credential and IP allowlist lookups. **Valkey is required in production**: `neon proxy` only accepts cache invalidation over the Redis pub/sub channel `neondb-proxy-ws-updates`, and query cancellation keys also live in Redis; Pigeon replicas reuse the same Valkey for their own LRU invalidation. Local Docker development may fall back to PG `LISTEN/NOTIFY` plus the proxy's default 4-minute TTL. |
| **Compute Runtime** | **`k8s.io/client-go`** (SharedInformer + Watch) targeting **NeonVM CRD** (`libs/runtime/neonvm`); local **Docker** (`libs/runtime/docker`) | NeonVM enables live CPU/RAM vertical scaling and live migration without restarting Postgres (migration changes the pod IP, so routing must use `status.extraNetIP`); Docker runtime enables fast local dev and CI without a K8s cluster. |
| **Security & Crypto** | **mTLS** / external **JWKS** (Ed25519/RS256) / API keys, SCRAM-SHA-256 verifiers, **AES-256-GCM** envelope encryption, internal **EdDSA** signing key | Zero user-account coupling; PG roles **store SCRAM verifiers only** (both proxy auth and the ComputeSpec need only the verifier), and plaintext passwords are returned once at create/reset time; envelope encryption is reserved for secrets that must be reversible (webhook signing keys, external credentials). Pigeon holds an EdDSA key to sign JWTs for `storage_controller` (`pageserverapi`/`admin` scopes) and `compute_ctl` (bound to `compute_id`), and hands the matching JWKS to `compute_ctl`. |
| **Outbound Delivery** | **Standard Webhooks** (HMAC-SHA256, `webhook-id`/`webhook-timestamp`/`webhook-signature`) | Vendor-neutral, idempotent delivery of metering batches, Operation status, and lifecycle events to any upstream platform. |
| **CLI & Config** | **Cobra** + **koanf** | Unified config via `pigeon.toml`, `PIGEON_*` env vars, and CLI flags. |
| **Observability** | **OpenTelemetry** (`otelhttp`, `otelpgx`, `otelriver`, `otelslog`) + Prometheus; tenant telemetry uses a separate pipeline (§4.6) | Libraries depend only on OTel API; only `apps/server` wires SDK & exporters. Control-plane metrics never carry high-cardinality labels such as `project_id`/`branch_id` (spans and logs only). |
| **Quality & Testing** | **`golangci-lint`** (`gofumpt`, `depguard`), `libs/dockertest`, `testing/synctest` | Deterministic concurrency/timeout tests (ideal for scale-to-zero and wake-up race state machines) and lightweight Docker-backed integration tests. |

---

## 3. Repository Layout

```text
pigeon/
├── go.work                               # Workspace aggregating all Go modules
├── mise.toml                             # Pinned toolchain: go, node, pnpm, buf, sqlc, atlas, golangci-lint, helm
├── nx.json                               # Nx task graph and cache config (registers tools/nx-go)
├── package.json                          # Minimal devDependencies: nx (no application TS code)
├── pnpm-workspace.yaml                   # Includes tools/nx-go only
├── .golangci.yml                         # gofumpt + goimports + depguard layering rules
├── AGENTS.md  AGENTS.zh-CN.md
│
├── apps/
│   └── server/                           # [Go] Sole composition root (cmd/pigeon: all | api | worker)
│       ├── Dockerfile
│       ├── go.mod
│       ├── cmd/pigeon/main.go            # Cobra entrypoint (serve / migrate / inspect)
│       └── internal/
│           ├── app/                      # Dependency wiring and graceful shutdown
│           ├── cli/                      # Cobra subcommands
│           ├── config/                   # koanf config loader
│           ├── rpc/                      # Connect-Go + Vanguard handlers & interceptors
│           ├── hook/                     # Native net/http handlers (contracts in §5.1):
│           │                             #   - proxy cplane-v1: get_endpoint_access_control / wake_compute / endpoints/{id}/jwks
│           │                             #   - compute_ctl spec pull: /compute/api/v2/computes/{id}/spec
│           │                             #   - storage_controller callbacks: notify-attach / notify-safekeepers / import_complete
│           │                             #   - metering ingestion: pageserver / proxy / autoscaler-agent ({"events":[...]})
│           │                             #   - /healthz /readyz /metrics
│           ├── rpctest/                  # End-to-end RPC test helpers
│           └── telemetry/                # Sole OTel SDK & exporter initialization
│
├── libs/
│   ├── proto/                            # [Go] Open contracts (Apache-2.0): single source of truth
│   │   ├── buf.yaml  buf.gen.yaml
│   │   ├── pigeon/
│   │   │   ├── project/v1/               # Project (↔ Tenant), Limits / Defaults, Suspended, delete & recover, logical replication flag
│   │   │   ├── branch/v1/                # Branch (stable ID → current Timeline), unified Restore (incl. Reset from Parent),
│   │   │   │                             #   TTL, Archive, Protected, Schema-only
│   │   │   ├── endpoint/v1/              # Compute (read_write / read_only), CU bounds, Scale-to-Zero, Restart, maintenance window
│   │   │   ├── access/v1/                # PG Roles, passwords, Databases, IP Allow
│   │   │   ├── operation/v1/             # Long-running operation resource (AIP-151): status, error, linked resources
│   │   │   ├── metering/v1/              # Standard UsageEvent / UsageBatch schemas
│   │   │   └── dataapi/v1/               # Phase 3: managed PostgREST Data API settings
│   │   ├── gen/                          # Generated Go Opaque API + connect-go
│   │   └── descriptor/pigeon.binpb
│   │
│   ├── computeplan/                      # [Go pure] CU bounds/span/fixed-size validation, scale-to-zero value rules,
│   │                                     #   PG parameter formulas (connections, pool, LFC, temp disk), restart-required classification
│   ├── pgident/                          # [Go pure] Neon LSN, TenantID/TimelineID, connection string & endpoint hostname builders
│   │
│   ├── core/                             # [Go] Domain entities, state machines, and port interfaces (zero infra deps)
│   │                                     #   Ports: Store, NeonClient, ComputeRuntime, Cache, Jobs, UsageSink, EventSink
│   │
│   ├── control/                          # [Go] Orchestration services (depends only on core/computeplan/pgident)
│   │                                     #   - Project/Branch/Endpoint lifecycles, Operations & resource locks
│   │                                     #   - Restore, Reset from Parent, Schema-only, Time Travel
│   │                                     #   - Read-replica param sync, proxy auth & wake-up logic (singleflight + generation)
│   │                                     #   - Compute image rollout & maintenance-window scheduling
│   │
│   ├── neon/                             # [Go] Neon data-plane clients (storage_controller, pageserver passthrough, compute_ctl) & ComputeSpec builder
│   │
│   ├── runtime/                          # [Go] Compute runtime backends (implement core.ComputeRuntime)
│   │   ├── neonvm/                       # Required production runtime: client-go NeonVM CRD controller & Informer
│   │   │                                 #   (autoscaling labels/annotations, extraNetIP, targetRevision)
│   │   └── docker/                       # Local development & fast CI Docker runtime
│   │
│   ├── store/                            # [Go] PostgreSQL metadata store (Atlas schema + sqlc + pgx/v5)
│   ├── jobs/                             # [Go] River workers & periodic jobs (Operation execution, scale-to-zero, TTL, archiver,
│   │                                     #   slot GC, maintenance restarts, deferred project purge, metering push)
│   ├── metering/                         # [Go] Ingests pageserver/proxy/autoscaler-agent pushes, dedupes and aggregates into UsageEvents
│   ├── webhooks/                         # [Go] Generic outbound pusher (Standard Webhooks HMAC-SHA256 + retries)
│   ├── cache/                            # [Go] Cache port implementations (in-process LRU + optional Valkey + invalidation broadcast)
│   ├── crypto/                           # [Go] SCRAM-SHA-256 verifiers, AES-256-GCM envelope encryption, JWKS/mTLS/API key verification
│   └── dockertest/                       # [Go leaf] Docker Engine API test container helper
│
├── images/                               # Compute & extension image builds (keeps neon fork clean)
│   ├── compute-node/                     # Reuses neon compute/compute-node.Dockerfile (EXTENSIONS build arg trims the set)
│   └── extension-repo/                   # Remote extensions: {base}/{BUILD_TAG}/{arch}/{pg_major}/extensions/{ext}.tar.zst
│
├── deploy/                               # Single-region deployment manifests
│   ├── compose/                          # Local all-in-one dev stack (pigeon + neon + MinIO)
│   └── helm/
│       ├── pigeon/                       # Pigeon control plane Helm chart (control + worker + CNPG MetaDB)
│       └── neon/                         # Regional Neon data plane Helm chart (pageserver/safekeeper/broker/sc/proxy/
│                                         #   endpoint_storage/neon-autoscaling)
│
├── tools/
│   └── nx-go/                            # Local Nx plugin inferring Go projects & targets from go.mod
│
└── docs/                                 # Architecture, roadmap, and Neon reference docs
```

### 3.1 Dependency Direction

Enforced by `depguard` in `.golangci.yml`:

```text
apps/server ──▶ control ──▶ computeplan / pgident / core
     │             │
     │             └──▶ core ──▶ computeplan / pgident
     ├──▶ neon / runtime/{neonvm,docker} / store / jobs / metering / webhooks / cache / crypto ──▶ core
     └──▶ proto
```

- `computeplan` and `pgident` are pure libraries with zero I/O.
- `core` defines domain models and port interfaces; it never imports infrastructure packages.
- Infrastructure modules (`neon`, `runtime/*`, `store`, `jobs`, `metering`, `webhooks`, `cache`, `crypto`) implement `core` ports and do not import each other.
- Only `apps/server` wires concrete implementations into `control`.

---

## 4. Core Domain Model

The constraints in this section come from the [Neon documentation summaries](neon/postgres/README.md). Once they land in the schema and proto they are hard to change, so they must be settled in Phase 1.

### 4.1 Resource Hierarchy: Project / Branch / Timeline / Endpoint

```text
Project (1:1 Neon Tenant, pg_version immutable after creation and currently 19 only, region immutable)
 ├── Branch (stable branch_id / name / connection string)  ──current_timeline_id──▶ Timeline (immutable storage object)
 │    ├── Endpoint read_write (≤1)  ─┐
 │    ├── Endpoint read_only  (≤N)  ─┴─ materialized as NeonVM by ComputeRuntime
 │    ├── Role (branch-scoped, inherited by children)
 │    └── Database (branch-scoped)
 └── Operation (all asynchronous mutations)
```

- **Branch ≠ Timeline**: Neon's Instant Restore and Reset from Parent keep the branch ID, name, compute, and connection string **unchanged** while replacing the data with another point in time. Storage timelines are immutable and Neon storage has **no restore/swap API** (verified in source), so Pigeon orchestrates restore entirely: create a Branch-mode timeline at the target LSN of the source timeline (`POST /v1/tenant/:id/timeline` with `ancestor_timeline_id` + `ancestor_start_lsn`) → atomically swap `branches.current_timeline_id` → restart the compute so it loads the new timeline's ComputeSpec → attach the old timeline to a new backup branch (`{name}_old_{head_timestamp}`). `branches` and `timelines` must be separate tables.
- **Unified Restore primitive**: Neon's API expresses "restore to own history", "restore from another branch", and "Reset from Parent (source = parent HEAD)" with a single `restore` call (`source_branch_id` + optional `source_timestamp`/`source_lsn` + `preserve_under_name`). Pigeon's proto exposes one `RestoreBranch` RPC, with Reset from Parent as a convenience wrapper.
- **Restore rules** (encoded in the state machine):
  - `preserve_under_name` is required when restoring to own history or when the branch has children; children move to the backup branch, which has no compute by default.
  - A root branch restored from another branch becomes a child (losing snapshot/backup-schedule eligibility); the backup branch becomes the new root.
  - Restore drops all replication slots on the branch and does not recreate them; child computes drop inherited `pg_subscription` entries before starting (on create, reset, and restore).
  - Branches created by a snapshot restore cannot use PITR until that restore completes; their children cannot Reset from Parent for up to 24 hours.
  - Timestamp → LSN: call the pageserver through the `storage_controller` passthrough, `GET /v1/tenant/:id/timeline/:tl/get_lsn_by_timestamp?timestamp=<RFC3339>&with_lease=true` (shard 0 only), which returns `{lsn, kind: present|future|past|nodata}`; `kind=past`/`nodata` maps to an "outside history window" error, and `with_lease` leases the LSN so GC cannot remove it before the timeline is created.
  - When a root branch restored from another branch must become an independent root timeline, call `PUT .../detach_ancestor` (expensive, may time out and need retries; v1 behavior requires a root ancestor), so it runs as a separate re-entrant Operation step.
- **Branch types & constraints**: root, default, protected, schema-only (independent root timeline, no parent, cannot reset; storage has no native support, so Pigeon orchestrates a Bootstrap-mode timeline + `pg_dump --schema-only` / restore), backup, and expiring. TTL cannot be set on protected, default, or parent branches; expiring branches cannot become parents; `expires_at` is at most 30 days out and stores a read-only `ttl_interval_seconds` used to recompute expiry after a reset.
  - Status 2026-12-08 (expiry): the `branch_expiry` periodic task (`control.Sweeper.ExpireBranches`, `--branch-expiry-interval`, default 1 min, 0 turns it off) reads up to 10 000 live branches whose `expires_at` has passed (`ListExpiredBranches`, partial index `branches_expiry_idx`), earliest first. The query skips branches of deleted projects, default and protected branches, and branches with live children: `UpdateBranch`/`CreateBranch` already refuse a TTL on those, and the schema refuses it on default and protected branches, but the sweep never deletes one even if a row breaks the rule. Each branch is deleted through the same code as `DeleteBranch`, in one transaction under the project lock: `suspend_compute` for each of its endpoints, then `delete_timeline`, and the endpoints and the branch get `deleted_at`; then `ProjectChanged` is published. Inside that transaction the sweep reads the branch again and skips it if it is gone, its expiry was cleared or moved, or it may no longer be deleted, and a conflicting unfinished Operation (`ABORTED`) leaves it for the next run. A deleted branch no longer matches the query, so a repeated sweep does nothing, and two overlapping runs (River enqueues a periodic task at most once per interval, but a slow run can outlast it) serialize on the project lock, where the second finds the branch gone.
- **History window**: `history_retention_seconds` must be pushed explicitly as `pitr_interval` via `PATCH /v1/tenant/config` at tenant creation and on every change—the pageserver default is **7 days**, and leaving it unset over-retains WAL and skews storage billing.
- **Archiving**: `PUT .../archival_config {"state":"Archived"|"Unarchived"}`; the pageserver automatically offloads archived timelines without children to object storage, so Pigeon only tracks archive state and unarchive-latency semantics.
- **Soft deletion**: Deleted projects stay recoverable for 7 days (`deleted_at` + deferred purge job); branches whose expiry passed in the meantime are not restored.
  - Status 2026-12-08: `DeleteProject` sets `deleted_at` and schedules `suspend_project`, which stops the project's computes at once. The `project_purge` periodic task (`control.Sweeper.Purge`, `--purge-interval`, default 1 h) picks projects deleted more than 7 days ago whose `purged_at` is still empty and schedules, in one transaction, `suspend_project` followed by `delete_tenant`; both take the project's X lock, so the job runner runs them in ID order, and a project with an unfinished Operation waits for the next run. `delete_tenant` refuses a live project, retries while any endpoint is not `idle`/`init`, and accepts storcon's `404` for a tenant an earlier attempt already deleted (`storage_controller/src/http.rs` `handle_tenant_delete`, checked at `neon` @ `d7905b12f` on 2026-12-08). It then purges the metadata in one transaction (`Tx.PurgeProject`): `projects.purged_at` is set, every timeline, branch and endpoint gets `deleted_at` and stays as a tombstone, and the roles (SCRAM verifiers), databases and IP allowlist are deleted, so no credential outlives the tenant. Operations and `compute_events` stay as the audit log and metering history. A purged project is skipped by a repeated `delete_tenant` and by the purge sweep, and is no longer recoverable. A failed `delete_tenant` is scheduled again by the next sweep.
  - Status 2026-12-08 (recovery): `RecoverProject` (`POST /v1/projects/{project_id}/recover`) clears `deleted_at` under the project row lock, inside the 7 days and only while `purged_at` is empty. Deletion never touched the child rows, so branches, endpoints, roles, databases and the IP allowlist come back exactly as they were; a branch deleted on its own before the project stays deleted. Recovery schedules no Operation and resumes no compute: `suspend_project` left the endpoints `idle`, and the next proxy wake-up brings them back. Recovering a live project returns it unchanged, so the call is idempotent (an `Idempotency-Key` replay returns the stored response). While any Operation of the project is unfinished (typically the `suspend_project` of the deletion) it returns `ABORTED`, so that suspension cannot stop a compute woken after recovery. Interaction with the purge: `project_purge` schedules `delete_tenant` only after the 7 days, when the project is no longer recoverable; recovery also returns `NOT_FOUND` if a `delete_tenant` is unfinished; and both paths take the project row lock, while `schedulePurge` skips and `delete_tenant` refuses a live project, so a purge never overtakes a recovery. After the commit Pigeon publishes `ProjectChanged`, because proxies cache the deleted project's endpoints as disabled. The branch-expiry sweep skips deleted projects, so their branches stay as they were; after a recovery its next run deletes the branches that expired during the window, which is the rule above, and a purge removes them with the project.

### 4.2 Three Configuration Layers: Limits / Defaults / Endpoint Settings

| Layer | Owner | Purpose |
| :--- | :--- | :--- |
| **`ProjectLimits`** | Pushed by the upstream platform (translated from plans) | Hard caps enforced by Pigeon on every write path (see §5.2). |
| **`ProjectDefaults`** (Neon `default_endpoint_settings`) | Project owner | Applies only to **newly created** computes; never rewrites existing ones. |
| **`EndpointSettings`** | Each compute | Effective values: `min_cu`, `max_cu`, `suspend_timeout_seconds`, allowlisted `pg_settings`, etc. |

`libs/computeplan` implements the following rules and formulas as pure functions (values taken from Neon docs as defaults, overridable by operator config):

| Item | Rule |
| :--- | :--- |
| CU range | Autoscaling 0.25–16 CU; `max_cu - min_cu ≤ 8`; 1 CU = 1 vCPU + 4 GiB RAM (must match the autoscaler-agent `scaling.computeUnit` setting). > 16 CU are fixed-size (no autoscaling). |
| `suspend_timeout_seconds` | `0` = use default (300); `-1` = disabled; valid range 60–604800; computes > 16 CU must use `-1`. |
| `max_connections` | Neon's formula: `compute_size = min(max_cu, 8 × min_cu)`, `max_connections = clamp(floor(compute_size × 450.61), 100, 4000)`, with 7 reserved for system roles (`superuser_reserved_connections`). Neon's formulas also give `max_worker_processes = 13 + 2 × floor(max_cu)`, `shared_buffers = max(128 MB, (1023 + (1 + max_connections + max_worker_processes) × 256) / 1024 MB)`, and `maintenance_work_mem` (from `min_cu` RAM). Neither `compute_ctl` nor the image computes these (the image default is `max_connections=100`), so `computeplan` must write them into ComputeSpec `cluster.settings`. All are **restart-required**: computed statically from the CU bounds, never from live autoscaling. |
| PgBouncer | Built into the image, listening on `6432`; `pool_mode=transaction`, `max_client_conn=10000`, `default_pool_size = 0.9 × max_connections`, `max_prepared_statements=1000`, `query_wait_timeout=120`. The image defaults (`default_pool_size=64`, `max_prepared_statements=0`) must be overridden via ComputeSpec `pgbouncer_settings`. |
| Caching | ≤ 16 CU: the LFC cap comes from `neon.max_file_cache_size` in the ComputeSpec, and vm-monitor sets the actual size during scaling to `min(0.75 × RAM, (RAM − 256 MiB) / 1.1)`; ≥ 18 CU fixed-size: LFC disabled (`disable_lfc_resizing`), `shared_buffers` = 75% of RAM with huge pages. |
| Temp disk | `max(20 GiB, 15 GiB × max_cu)`, used to size NeonVM disks. |
| Read replicas | `max_connections`, `max_prepared_transactions`, `max_locks_per_transaction`, `max_wal_senders`, `max_worker_processes` must not be lower than the primary; synced from the primary when a replica starts. |
| Logical replication | `max_wal_senders=10`, `max_replication_slots=10`, `wal_sender_timeout=10s`, `wal_receiver_timeout=1m` (operator-tunable). |

`computeplan` must explicitly classify parameters as `SIGHUP`-reloadable vs. restart-required. Changing the latter makes `control` emit a rolling-restart Operation (a change to the primary's `max_cu` also restarts its read replicas).

Status 2026-12-08: `UpdateEndpoint` compares the CU-derived settings before and after the change. If a `computeplan.RequiresRestart` parameter differs (for example `shared_buffers` when the CU bounds move it, or `max_connections`), it schedules `restart_compute` in the same transaction; otherwise it schedules `apply_config`. A primary whose replica-floor parameters change also gets `restart_compute` for every read replica of its branch. The update is therefore applied without a separate call, and there is no "pending restart" state on the endpoint. We chose this over a pending flag because a restart-required parameter cannot reach a running compute any other way (`/configure` does not change postmaster parameters), and a flag would need its own state, API field and later trigger while the compute kept running with settings that no longer match the endpoint. A client that wants to choose the moment can call `RestartEndpoint` later; the restart drops sessions (§4.4).

### 4.3 Operations & Concurrency Control

- Every asynchronous mutation (create branch, start/suspend compute, restore, archive/unarchive, apply config, delete tenant, etc.) creates an `Operation` with at least `id`, `project_id`, `branch_id`, `endpoint_id`, `action`, `status`, `error`, `created_at`, `updated_at`. Terminal states: success `finished`/`skipped`; failure `failed`/`cancelled`. `error` means an attempt failed and the job runner will retry it (`error → running`) or give up (`error → failed`); like `scheduling`, `running` and `cancelling`, it is unfinished and holds the Operation's locks.
- Write RPCs synchronously return the current resource view plus the Operations they triggered (matching Neon's `operations` field); upstream platforms poll or subscribe to Operation webhooks.
- **Resource locks**: While a conflicting Operation on the same project/branch is unfinished, new conflicting writes return `ABORTED` (mapped to `423 Locked` in REST) and clients retry with exponential backoff. Lock granularity and the conflict matrix are defined centrally in `control`.
- `Idempotency-Key` deduplicates requests; Operations track execution state. Both are written in the same PG transaction, and River jobs use the Operation ID as their unique key.
- Operations double as the system audit log (Neon Console's System operations), with configurable retention.
- **Stuck Operations**: an unfinished Operation holds its locks until it reaches a terminal state, so one whose River job is gone would block its project forever. Status 2026-12-08: the `stuck_operations` periodic task (`jobs.Client.FailStuckOperations`, `--stuck-operation-interval`, default 5 min) reads unfinished Operations (`scheduling`, `running`, `error`, `cancelling`) unchanged for `--stuck-operation-after` (default 30 min; partial index `operations_stale_idx`) and looks up each one's newest River job by `args @> {"operation_id"}` (River's GIN index on `args`). If River has no job for it or the job is `completed`, `cancelled` or `discarded`, the Operation moves to `failed` with an error naming its former status and the job state; a job that is `available`, `scheduled`, `retryable`, `pending` or `running` leaves it alone, however long it runs. The lookup and the compare-and-set on the status share one transaction, so a job that settles the Operation meanwhile wins. Like the compute sweeps, it is a River periodic job enqueued by the elected leader, unique per task and interval, with one attempt.

### 4.4 Compute Lifecycle

- **States**: `init → starting → active → suspending → idle`, plus `restarting` and `failed`. Every transition bumps a `generation`; ComputeSpec delivery, suspension, and wake-up all carry it to prevent races (e.g., a suspend interleaving with a proxy wake-up). Every start gets a fresh `compute_id`; spec requests and callbacks for a stale `compute_id` are rejected. A `failed` endpoint keeps its `compute_id` because its NeonVM may still exist: a background worker reaps it (`failed → suspending → idle`) instead of waiting for the next wake-up, scanning the partial index `endpoints_failed_idx`.
- **Spec delivery**: `compute_ctl` inside the NeonVM starts with `--control-plane-uri` + `--compute-id` and pulls `GET /compute/api/v2/computes/{compute_id}/spec` (bearer token); Pigeon returns `{spec, status: "attached", compute_ctl_config: {jwks, tls}}`. The bearer is an EdDSA JWT `{compute_id, aud: ["pigeon-compute-spec"], exp}` minted per start and placed in the compute's environment (`NEON_CONTROL_PLANE_TOKEN`); its audience differs from the `compute` audience of Pigeon → `compute_ctl` calls, so neither token can be replayed in the other direction. `compute_ctl` retries only `502`/`503` (3 attempts, 100 ms apart; `compute_tools/src/spec.rs`, checked at `neon` @ `9df141174` on 2026-12-07), so Pigeon answers a bad token with `401`, a compute that is not the endpoint's current one with `404` (it exits), and transient failures with `503`. Live changes are pushed via `POST /configure {spec}`. `/configure` **only reloads**, so any restart-required parameter must go through a Pigeon restart Operation.
  - Status 2026-12-08 (verified against `neon` @ `9df141174`: `compute_tools/src/http/routes/configure.rs`, `compute_tools/src/compute.rs` `reconfigure`): the `apply_config` Operation (`libs/control/operations.go`) reads the endpoint's current configuration when it runs and pushes it with `POST /configure {spec, compute_ctl_config: {jwks}}` (`apps/server/internal/app` `ComputeCtlConfigurer`), so an older job never undoes a newer change. `compute_ctl` accepts `/configure` only while it is `Empty` or `Running` (`412` otherwise) and applies roles and databases only on a primary, so the Operation is scheduled only for a branch's `read_write` endpoint while it is `starting`, `active` or `restarting`; replicas get roles through WAL. A `starting`/`restarting` endpoint is retried until `active` (its compute may have pulled the spec before the change committed); an endpoint in any other state, or whose runtime compute is missing, replaced or not running, is skipped, because the next compute pulls the current spec. A failed reconfiguration (`500`, or `412` with `/status` reporting `failed`) leaves the compute failed, which `compute_ctl` hands to the control plane: Pigeon marks the endpoint `failed` and the reaper replaces the compute. The `restart_compute` Operation moves an `active` endpoint to `restarting` with a new `compute_id`, terminates the old compute (best effort), and starts and waits for the new one; an endpoint in any other state is skipped (`starting` is retried until `active`), because its next start pulls the current spec. `UpdateEndpoint` schedules it when a restart-required parameter changes, and `RestartEndpoint` (`POST /v1/projects/{project_id}/endpoints/{endpoint_id}/restart`, 2026-12-08) schedules it on request, for example after a compute image update. Both Operations take the endpoint's X lock, so a conflicting unfinished Operation returns `ABORTED`. The `worker` therefore needs the storage topology (`--topology` and `--pageserver-url`, `--safekeepers`) too. A pageserver move reported by `storage_controller` also schedules `apply_config`, for replicas too (§5.1 item 2).
- **Wake-up is synchronous**: Proxy `wake_compute` bypasses the River queue; the API process calls `ComputeRuntime` directly with per-`endpoint_id` singleflight, targeting cold starts of a few hundred milliseconds. The proxy itself retries failed wake-ups up to 8 times (100 ms base, exponent 1.6); while a compute is still starting, Pigeon should block until it is ready rather than return an address early. The returned address uses NeonVM `status.extraNetIP` (`:6432` for `-pooler` endpoints, `:5432` otherwise). Woken computes start at `min_cu`.
- **Suspend decision**: `compute_ctl` refreshes `last_active` every 500 ms with exemptions built in (client backends, walsenders with `application_name != 'walproposer'`, active subscriptions, autovacuum workers), so Pigeon only polls `GET /status` and compares `last_active` with `suspend_timeout_seconds`. `compute_ctl` **never suspends itself**; Pigeon both decides and executes: `POST /terminate?mode=fast` (returns the final LSN) → delete the NeonVM → bump the generation.
  - Status 2026-12-07 (verified against `neon` @ `9df141174`: `compute_tools/src/monitor.rs` `MONITOR_CHECK_INTERVAL`, `libs/compute_api/src/responses.rs` `ComputeStatusResponse.last_active`, which stays `null` until the first activity): the `worker`/`all` roles run two River periodic jobs (`libs/jobs` `PeriodicTask`; River's elected leader enqueues them, unique per task and interval) over `control.Sweeper` (`libs/control/sweep.go`). **Scale-to-zero** (`--scale-to-zero-interval`, default 15 s) reads `last_active`, or `start_time` before any activity, from each `active` endpoint whose runtime compute is running with the same `compute_id`, and suspends it once idle for its resolved suspend timeout. The **reaper** (`--reaper-interval`, default 1 min) takes over `failed` endpoints, `active` ones whose compute is gone, replaced or exited, and `starting`/`restarting`/`suspending` ones untouched for `--compute-stale-after` (default 5 min, which must exceed `--wake-timeout` so a wake-up in flight is left alone); it also stops runtime computes whose endpoint is deleted or unknown. Both sweeps go through the conflict matrix: in one transaction they schedule a `suspend_compute` Operation and move the endpoint to `suspending` (generation compare-and-swap), so a wake-up sees it busy instead of racing the Operation; an endpoint with a conflicting unfinished Operation is skipped until the next sweep. The `suspend_compute` handler terminates, stops the compute and lands on `idle`, and the next wake-up starts a new compute. The **compute event log** (`compute_events`) is written by the store in the same transaction as every endpoint transition: `start` (at `min_cu`) when a new `compute_id` takes over, `suspend` when one is given up (idle, or replaced by a wake-up or restart). `cu_change` arrives with the autoscaler integration (Phase 1b). Each sweep reads at most 10 000 endpoints per state set, oldest `updated_at` first.
- **Live migration**: When a node is saturated, autoscale-scheduler issues a `VirtualMachineMigration`; the pod IP changes but `extraNetIP` does not, which is why wake-up addresses must use `extraNetIP`.
- **Time Travel queries**: The proxy forwards the `neon_lsn` / `neon_timestamp` connection options as `wake_compute` `options[lsn|timestamp]`; Pigeon starts an ephemeral read-only compute in `ComputeMode::Static(lsn)` (`compute_ctl` renews the LSN lease automatically), excluded from `max_active_computes` and reclaimed when idle.
- **Admission control**: When concurrently active computes (counting only non-default branches; default-branch and suspended computes do not count) exceed `max_active_computes`, new computes stay suspended and a clear error is returned.
- **Image updates & maintenance**: Compute images (PG minor releases and security patches) only take effect on restart. Pigeon tracks each compute's image version and uptime, issues rolling restarts inside the project's `maintenance_window` (weekday + UTC slot) for computes running longer than a threshold (default 28 days), and emits a `maintenance_scheduled` event in advance. Cache prewarm after restart or suspend relies on the `endpoint_storage` component: the ComputeSpec sets `endpoint_storage_addr`/`endpoint_storage_token`, `offload_lfc_interval_seconds`, and `autoprewarm`, so `compute_ctl` periodically offloads LFC state to `{tenant}/{timeline}/{endpoint}/lfc_state` and prewarms on start. Computes that never suspend (including > 16 CU fixed-size) rely on this mechanism to receive updates.
- **Session state**: Suspend/restart drops temporary tables, prepared statements, in-memory statistics, and `pg_stat_statements` data. This is product behavior and must be documented in the API.

### 4.5 Roles & Credentials

- Roles and databases are **branch-scoped**. Child branches inherit the parent's roles and passwords (protected branches may be configured to regenerate passwords). Maximum 500 roles per branch.
- API-created roles join `neon_superuser`. Reserved role names: `pg_*`, `neon_superuser`, `cloud_admin`, `zenith_admin`, `public`, `none`, `web_access`, `token_roles`. Reserved database names: `postgres`, `template0`, `template1`.
- Pigeon persists only SCRAM-SHA-256 verifiers (`SCRAM-SHA-256$<iter>:<salt>$<StoredKey>:<ServerKey>`): the proxy receives it as `get_endpoint_access_control.role_secret`, and `compute_ctl` writes ComputeSpec `cluster.roles[].encrypted_password` values starting with `SCRAM-SHA-256` as-is, so both share one record.
- Enabling logical replication is **one-way**: `wal_level=logical` cannot be reverted and triggers a rolling-restart Operation for every compute in the project.
- Status 2026-12-08: `AccessService` (`libs/proto/pigeon/access/v1`, `libs/control/access.go`) creates, lists and deletes roles, resets their passwords, creates, lists and deletes databases (each with an existing owner role), and reads and replaces the project's IP allowlist.
  - Passwords are generated by the server (`RoleSecret`, wired in `apps/server`) and returned only by the create or reset call itself; only the verifier is stored, so a replayed idempotent request returns no password. A role that owns a database cannot be deleted (`FAILED_PRECONDITION`). The 500-role limit is `ProjectLimits.max_roles_per_branch` when set.
  - Deleted roles and databases keep a tombstone row (`deleted_at`) that child branches inherit and a recreation clears. Every spec, pulled or pushed, carries the tombstones as ComputeSpec `delta_operations` (`delete_db` first, then `delete_role`), so a compute that missed the delete still drops them. Both are idempotent in `compute_ctl`: `DROP DATABASE IF EXISTS … WITH (FORCE)`, and `DROP ROLE IF EXISTS` after its objects are reassigned to each database owner (`compute_tools/src/spec_apply.rs`, `libs/compute_api/src/spec.rs` `DeltaOp`, verified against `neon` @ `9df141174` on 2026-12-08). Known limitation: a database recreated before the drop reached a running compute keeps the old database and its data.
  - Role, database and allowlist changes commit together with an `apply_config` Operation when the branch's `read_write` endpoint has a compute (§5.1). Role changes publish `/role_setting_update` and allowlist changes `/project_settings_update` after commit.
  - The IP allowlist is project-level (at most 100 entries, with the optional `protected_branches_only`). Each entry is a single IP, an `a-b` range or a CIDR, validated with `pgident.ParseIPPattern` to match the proxy's `parse_ip_pattern` (`proxy/src/auth/credentials.rs`), which skips entries it cannot parse and treats an empty list as allow-all. The proxy enforces the list it receives in `allowed_ips`; there is no per-endpoint allowlist yet.
  - `CreateProject` also creates the default branch's owner role and database, as Neon does: `neondb_owner` owning `neondb` unless the request names them (`database_name`, `role_name`; the role defaults to `<database>_owner`). The generated password comes back once in `CreateProjectResponse.password`, under the same rules as `CreateRole`. With `--proxy-domain` the response also carries `connection_uris`, a direct and a pooled `postgresql://<role>:<password>@<endpoint_id>[-pooler].<domain>/<database>?sslmode=require` (`pgident.ConnString`). The first compute pulls both with its spec, so no `apply_config` is scheduled. Status 2026-12-08.

### 4.6 Two Observability Pipelines

1. **Control-plane telemetry**: OTel traces/logs/metrics from Pigeon processes, with low-cardinality metrics.
2. **Tenant telemetry**: The compute image ships `sql_exporter` (`:9399`, plus `:9499` for autoscaling), `postgres_exporter`, and `pgbouncer_exporter`, but **no node_exporter**, so host-level metrics must come from the NeonVM/autoscaler-agent side or be added to the image; Postgres logs are exported to the rsyslog target in ComputeSpec `logs_export_host`. This data is labeled with `project_id`, `endpoint_id`, `branch_id`, `compute_role`, routed per project by a dedicated collector to OTLP/Prometheus remotes or the upstream platform. Suspended and ephemeral computes (e.g., Time Travel) emit no tenant telemetry.

The two pipelines are physically separated so that high-cardinality tenant labels never enter the control-plane metrics store.

---

## 5. Integration Contracts

### 5.1 Pigeon ↔ Neon Data Plane

**Compatibility baseline**: The contracts below were verified against source at `neon` @ `fa504217c` (2026-08-31) and `neon-autoscaling` @ `a4bce09e` (2025-09-23). Upgrading either repository requires re-checking this section, backed by contract tests (recorded request/response samples).

Pigeon interacts with the Neon data plane through six interfaces, without changing Neon's core logic:

1. **Pigeon → `storage_controller` (EdDSA JWT; `pageserverapi` scope for `/v1/...`, `admin` scope for `/control/v1/...`)**:
   - Tenant create/delete and config: `PATCH /v1/tenant/config` (`pitr_interval`, `gc_horizon`, `lsn_lease_length`, etc.; see §4.1).
   - Timelines: `POST /v1/tenant/:id/timeline` in Branch (`ancestor_timeline_id` + `ancestor_start_lsn`), Bootstrap (`pg_version`), and ImportPgdata modes; `PUT .../archival_config`; `PUT .../detach_ancestor`.
   - Read-only queries (`get_lsn_by_timestamp`, `lsn_lease`, etc.) go through storcon's passthrough to the pageserver.
   - Status 2026-12-07 (verified against `neon` @ `9df141174`): the `worker`/`all` roles run `create_timeline`, `delete_timeline`, `tenant_config` and `delete_tenant` through the `core.Storage` port (`libs/control/storage.go`), implemented over storcon by `libs/neon/storcon/storage.go`. The root branch's `create_timeline` creates the tenant (with `pitr_interval`) and a Bootstrap timeline; a child branches from its ancestor at the requested LSN or at the head. Every call is safe to repeat: tenant create is idempotent in storcon (`storage_controller/src/service.rs` `do_tenant_create`); tenant delete is synchronous and `404` means gone (`http.rs` `handle_tenant_delete`); timeline delete answers `409` while the pageserver is still deleting and `404` once done (`http.rs` `deletion_wrapper`); timeline create returns the existing timeline when the request matches its idempotency key and `409` otherwise (`pageserver/src/tenant.rs` `CreateTimelineIdempotency`). That key holds the resolved start LSN, so a retried branch-from-head create can conflict once the parent has moved on; on `409` Pigeon reads the timeline and accepts it if the ancestor (and the LSN, if one was requested) or the Bootstrap `pg_version` match. `400`/`406` (for example a branch point outside the history window, `pageserver/src/http/routes.rs` `timeline_create_handler`) and a missing tenant or ancestor fail the Operation; anything else is retried. Results are recorded on `timelines`: `state` (`creating` → `ready`), the branch point the pageserver chose in `ancestor_lsn`, and `deleted_at`. Node lookup (`GET /control/v1/node/:id`) needs the `infra` scope.
2. **`storage_controller` → Pigeon (`--control-plane-url` + `--control-plane-jwt-token`, mandatory outside dev mode)**:
   - `PUT notify-attach {tenant_id, preferred_az, stripe_size, shards:[{node_id, shard_number}]}`: Pigeon maps `node_id` to a pageserver address, updates `pageserver_connection_info` on every running compute of the tenant, and calls `/configure`.
   - `PUT notify-safekeepers {tenant_id, timeline_id, generation, safekeepers:[{id, hostname}]}`: updates `safekeepers_generation` and `safekeeper_connstrings`.
   - `PUT import_complete {tenant_id, timeline_id, error}`: ImportPgdata completion callback that advances the corresponding Operation.
   - Response semantics: `2xx` applied, and storcon does not send the same request again; `423` means "recorded but not yet applied": the reconcile fails and storcon resends later; `429` makes storcon back off 5 s; `502/503/504` are retried; `400/401/403` are fatal; any other status fails the reconcile like `423`.
   - Status 2026-12-08 (verified against `neon` @ `d7905b12f`: `storage_controller/src/compute_hook.rs` `NotifyAttachRequest`, `ComputeHookTenant::maybe_send`, `do_notify_iteration`, `ComputeHook::new`; `storage_controller/src/main.rs` `Secrets`): `notify-attach` is implemented; `notify-safekeepers` and `import_complete` are not.
     - Wire contract: storcon sends `PUT {control_plane_url}/notify-attach` with `Authorization: Bearer <control_plane_jwt_token>` and a 10 s timeout, at most 32 requests at once. An unsharded tenant has `stripe_size: null` and the single shard `0`; a sharded tenant is sent only once every shard is attached, with `stripe_size` set. The request names pageservers by `node_id` only. Storcon keeps the last request it delivered with a `2xx` and skips an identical one, but it resends after any failure, and a restarted storcon remembers nothing it sent, so the hook must be idempotent.
     - Serving: with `--topology storcon` the `api`/`all` roles serve `PUT /storcon/notify-attach` (start storcon with `--control-plane-url http://<pigeon>/storcon`). Pigeon resolves each `node_id` through `GET /control/v1/node/:id` (`infra` scope, so the `api` role also needs `--storcon-url`) into `postgres://no_user@<listen_pg_addr>:<listen_pg_port>`, the form storcon's own `neon_local` notifier uses, and `control.Service.NotifyAttach` stores the placement in `tenant_shards` (one row per shard: count, stripe size, node, pageserver URL, preferred AZ). Compute specs then take `pageserver_connection_info` from it (`hook.StoredTopology`); `--pageserver-url`, if set, is the fallback for a tenant storcon has not reported yet, and without it the spec pull answers `503` and `apply_config` retries. Safekeepers still come from `--safekeepers`, so storcon must run without `--timelines-onto-safekeepers`. `--topology static` (the default, for the local single-pageserver stack) keeps the static topology and does not serve the hook.
     - Pushing a change: when the placement differs from the stored one (pageservers, shard count or stripe size), the same transaction schedules `apply_config` (`compute_ctl` `/configure`, as in §4.4) for every endpoint of the tenant's project in `starting`, `active` or `restarting`, read-only replicas included, and Pigeon answers `200` after the commit. Delivery to the computes is therefore asynchronous but durable: the Operations are retried by River, whereas Neon's control plane is asked to apply before answering. These `apply_config` Operations skip the conflict check, so the hook never returns `423` for a running Operation: an earlier Operation on the same branch or on the whole project still runs first (the job runner holds an Operation while an earlier one of its branch, or one without a branch, is unfinished: `core.Tx.HasEarlierUnfinishedOperation`), and `apply_config` reads the endpoint when it runs. The project row lock orders the hook against a compute start: either the start commits first and the endpoint is `starting`, or the new compute pulls the new placement. A repeated request finds the same placement and schedules nothing; a new preferred AZ alone is stored without a push. A tenant without a project, or of a deleted project, is stored and otherwise ignored; the purge (§4.1) deletes the tenant's rows. Status codes: `200` committed; `400` malformed or incomplete (fatal for storcon); `401` bad token; `503` for a failed node lookup or a store error (storcon retries).
     - Auth gap: storcon sends `--control-plane-jwt-token` (or `CONTROL_PLANE_JWT_TOKEN`) as an opaque static bearer; it neither mints nor refreshes it. Pigeon compares it in constant time with `PIGEON_STORCON_HOOK_TOKEN`, a shared secret like the proxy's token. It has no expiry or scope, and rotating it means restarting storcon and Pigeon with the new value; Pigeon accepts one token at a time.
3. **`proxy` → Pigeon (`cplane-v1` protocol, `--auth-backend control-plane --auth-endpoint <base>`, bearer `NEON_PROXY_TO_CONTROLPLANE_TOKEN`)**: Pigeon serves it under `<base>` = `http://<pigeon>/proxy/api/v1`, without a trailing slash because the proxy appends one path segment.
   - The endpoint ID comes from the first SNI label, `options=endpoint=<id>`, or the password prefix `endpoint=<id>;<pw>`. The proxy has **no** PgBouncer logic: when `endpointish` ends in `-pooler`, Pigeon returns port `6432` from `wake_compute`.
   - `GET get_endpoint_access_control?endpointish&role&...` → `{role_secret, project_id, allowed_ips, allowed_vpc_endpoint_ids, block_public_connections, block_vpc_connections, rate_limits}`. The response has **no "suspended" field**; suspension can only be expressed as an error.
   - `GET wake_compute?endpointish&options[...]` → `{address: "host:port", aux: {endpoint_id, project_id, branch_id, compute_id, cold_start_info}}`.
   - `GET endpoints/{id}/jwks` → the JWKS list for JWT auth (pg_session_jwt / Data API).
   - Error body: `{error, status: {code, message, details: {error_info: {reason}, retry_info: {retry_delay_ms}, user_facing_message: {message}}}}`. The `reason` drives proxy behavior: `ENDPOINT_NOT_FOUND`/`ENDPOINT_DISABLED`/`WRONG_LSN_OR_TIMESTAMP` etc. are not retryable; `RUNNING_OPERATIONS`/`LOCK_ALREADY_TAKEN`/`ENDPOINT_IDLE`/`PROJECT_UNDER_MAINTENANCE`, or anything carrying `retry_info`, are retryable; `*_QUOTA_EXCEEDED`/`ACTIVE_ENDPOINTS_LIMIT_EXCEEDED` are quota errors. The proxy caches errors for 30 s (or `retry_delay_ms`). Pigeon maps its errors as follows: unknown endpoint `404 ENDPOINT_NOT_FOUND`; suspended or deleted project `406 ENDPOINT_DISABLED`; `max_active_computes` reached `423 ACTIVE_ENDPOINTS_LIMIT_EXCEEDED`; compute suspending `409 RUNNING_OPERATIONS` + `retry_info`; compute not ready in time, or any transient failure, `503` + `retry_info`.
   - **Caching & invalidation**: The proxy caches access-control info for 4 minutes (keyed by the endpoint with `-pooler` stripped) and wake results with a 4-minute idle TTL, evicted only when connecting to the compute fails. Password, allowlist, and suspension changes must be published by Pigeon to the Valkey channel `neondb-proxy-ws-updates` as `{"topic": "/endpoint_settings_update" | "/project_settings_update" | "/role_setting_update" | "/account_settings_update", "data": "<json>"}`; the proxy invalidates again after 20 s to cover races.
     - Status 2026-12-07 (verified against `neon` @ `9df141174`: `proxy/src/redis/notifications.rs`, `proxy/src/util.rs` `deserialize_json_string`): `data` is a JSON object serialized into a string: `{"project_id"}` for `/project_settings_update`, `{"endpoint_id"}` for `/endpoint_settings_update`, `{"project_id", "role_name"}` for `/role_setting_update` (plural `*_ids` arrays are accepted too). The proxy subscribes only when started with `--redis-auth-type plain --redis-plain redis://…` (`proxy/src/binary/proxy.rs`). `libs/cache` publishes these messages through `core.CacheInvalidator`, which `control` calls after the transaction commits, never inside it: publishing earlier would let a proxy refill its cache from the old state. Today's triggers are `UpdateProject` (suspension, limits), `DeleteProject`, `UpdateBranch` when protection changes (it filters the allowlist), `DeleteBranch` (project), `DeleteEndpoint` (endpoint), `SetIPAllowlist` (project), and `CreateRole`, `ResetRolePassword` and `DeleteRole` (`/role_setting_update`); database changes publish nothing, because the access-control answer does not depend on them. Delivery is at most once: a publish that fails, or a crash between commit and publish, is logged and costs at most the proxy's 4-minute TTL, which is why no outbox table was added. The `api`/`all` roles also keep an in-process LRU of successful `get_endpoint_access_control` answers (`--access-cache-size`, default 10 000; `--access-cache-ttl`, default 1 min; errors are never cached). Every replica subscribes to the same channel and applies the same messages to its LRU, flushing it whenever the subscription is (re)established; a lookup that raced an invalidation is not stored. With `--valkey-url` the bus is Valkey; without it, `--cache-bus` defaults to PostgreSQL `LISTEN/NOTIFY` (channel `pigeon_cache_invalidation`, Pigeon replicas only) and `none` keeps invalidations in the process.
4. **`compute_ctl` ↔ Pigeon**:
   - `compute_ctl` → Pigeon: pulls `GET /compute/api/v2/computes/{compute_id}/spec` on start (bearer `NEON_CONTROL_PLANE_TOKEN`); see §4.4.
   - Pigeon → `compute_ctl :3080` (external port, EdDSA JWT with claims `{compute_id, scope, audience}`): `GET /status` (`status`, `last_active`, `error`), `POST /configure`, `POST /terminate?mode=fast|immediate` (returns the LSN), `/lfc/prewarm`, `/lfc/offload`, `/promote` (replica promotion), `/metrics`, `/insights`. Port `:3081` is internal and not exposed to Pigeon.
   - Key ComputeSpec fields: `cluster{roles, databases, settings}`, `pageserver_connection_info`, `safekeepers_generation`/`safekeeper_connstrings`, `mode` (Primary/Replica/Static(lsn)), `pgbouncer_settings`, `drop_subscriptions_before_start`, `suspend_timeout_seconds`, `autoprewarm`/`offload_lfc_interval_seconds`/`endpoint_storage_addr`/`endpoint_storage_token`, `remote_extensions`, `logs_export_host`, `audit_log_level`, `storage_auth_token`.
5. **Pigeon ↔ NeonVM / neon-autoscaling (Kubernetes API)**: Each VirtualMachine must carry labels `autoscaling.neon.tech/enabled="true"`, `neon/endpoint-id`, `neon/project-id` (optionally `autoscaling.neon.tech/auto-migration-enabled`), annotations `autoscaling.neon.tech/bounds` (CU bounds) and `autoscaling.neon.tech/billing-endpoint-id` (otherwise it is not billed), and `spec.schedulerName: autoscale-scheduler`. `guest.cpus`/`memorySlots` `min/max/use` map to CU; `targetRevision` → `status.currentRevision` confirms a change took effect; `status.phase` and `extraNetIP` drive the state machine and routing. The autoscaling repository has **no** scale-to-zero logic; that layer is entirely Pigeon's.
6. **Metering push → Pigeon**: All three sources POST `{"events": [...]}` (consumption_metrics format) and **drop** failed batches, so ingestion must be idempotent and return `2xx` on duplicates (the pageserver treats `4xx` as permanent), and each component's object-storage backup should be enabled for reconciliation:
   - **pageserver** (`metric_collection_endpoint`, default every 10 minutes): per-timeline `written_size`, `written_data_bytes_delta`, `written_size_since_parent`, `pitr_history_size_since_parent`, `timeline_logical_size`, and per-tenant `remote_storage_size`, `synthetic_storage_size`; carries an `idempotency_key`.
   - **proxy** (`--metric-collection-endpoint`): incremental `proxy_io_bytes_per_client` events with `endpoint_id`, `branch_id`, `direction` (egress/ingress), **without** `project_id` and **without an auth header**, so the ingestion endpoint must be isolated by network policy.
   - **autoscaler-agent** (`<url>/usage_events`): incremental `effective_compute_seconds` (allocated vCPU-seconds, using the interval minimum, i.e., biased toward under-billing) and `active_time_seconds`, attributed by `endpoint_id`. Safekeepers and storcon push no metering.

**Fork Policy**: `neon` and `neon-postgres` are both forks we maintain ourselves (the public upstream repositories are no longer updated). The `neon` fork carries the PG 19 adaptation (core-level engineering; see the [fork doc](postgres-fork.md) §4), S3-compatible storage quirks (`libs/remote_storage/src/s3_bucket.rs`), and low-level `pgxn/neon` defect fixes; `neon-postgres` maintains a single `REL_19_STABLE_neon` branch. Every core change follows that doc's §3 admission rules, patch ledger, and verification gates; multi-tenant and control logic never enters the forks.

### 5.2 Upstream Cloud Platform ↔ Pigeon

To remain reusable by any cloud platform or standalone operator, Pigeon enforces four platform-neutral contracts:

1. **Inbound Control API (`libs/proto`)**: Connect / gRPC / Vanguard REST with mandatory `Idempotency-Key` support on mutating RPCs and `protovalidate` request validation; asynchronous mutations return an `Operation` (§4.3), and conflicts return `ABORTED` / `423 Locked`.
2. **Decoupled Authentication**: No built-in user/org tables. Pigeon authenticates callers via configurable static API keys (self-hosted) or **mTLS + external JWKS short-lived JWTs** scoped to `region_id` (cloud platform mode).

   Status 2026-12-07: `ProjectService`, `BranchService`, `EndpointService`, `AccessService` (roles, databases, IP allowlist; §4.5) and `OperationService` are served over Connect, gRPC (h2c) and gRPC-Web by the `api` and `all` roles (`apps/server/internal/api`). Authentication is a single static API key, `PIGEON_API_TOKEN`, sent as `Authorization: Bearer …` and compared in constant time; idempotency keys are scoped to that principal. Errors map as follows: invalid argument and an `Idempotency-Key` reused with another request → `INVALID_ARGUMENT`; not found → `NOT_FOUND`; already exists → `ALREADY_EXISTS`; a conflicting unfinished Operation → `ABORTED`; a `ProjectLimits` cap and a failed precondition (`core.ErrFailedPrecondition`, such as deleting a role that owns a database) → `FAILED_PRECONDITION`; anything else → `INTERNAL` without details. Vanguard REST, multiple API keys, and the mTLS + JWKS mode are not implemented yet.
3. **Plan-Agnostic Numeric Limits**: Upstream platforms translate commercial plans into explicit numeric `ProjectLimits`:
   - Compute: `min_cu`, `max_cu`, `allow_fixed_size_compute`, `suspend_timeout_min_seconds`, `suspend_timeout_max_seconds`, `allow_disable_suspend`, `max_active_computes`;
   - History & storage: `history_retention_max_seconds`, `storage_quota_bytes`, `max_schema_only_branch_bytes`;
   - Counts: `max_branches`, `max_unarchived_branches`, `max_root_branches`, `max_read_replicas_per_branch`, `max_roles_per_branch`;
   - State: `suspended`.

   Billing/quota enforcement uses a **push model**. Setting `suspended: true` makes Pigeon run a suspension Operation in this order:
   1. `get_endpoint_access_control` / `wake_compute` start returning errors (`ENDPOINT_DISABLED`, or a quota `reason`) with a user-facing message;
   2. publish `/project_settings_update` to Valkey so every proxy drops its cache immediately;
   3. `/terminate` every compute in the project and delete its NeonVM; existing connections drop, and the proxy's wake cache evicts on failed reconnects.

   Status 2026-12-07 (rechecked 2026-12-08): setting `suspended` (or deleting the project, or the purge sweep before `delete_tenant`, §4.1) enqueues `suspend_project` (project-level exclusive lock); it is the Operation the limits and quota path uses. Its handler (`libs/control/operations.go`) suspends every endpoint of the project the way `suspend_compute` does and stops any runtime compute left for the project, and it is skipped if the project is no longer suspended or deleted when it runs. Step 1 is in place (`apps/server/internal/hook`) as soon as `UpdateProject` commits; step 2 is the `/project_settings_update` that `UpdateProject` publishes right after that commit (§5.1), so it reaches the proxies only when Pigeon runs with `--valkey-url`.
4. **Outbound Metering & Events (`libs/webhooks`)**: Pigeon aggregates usage on a fixed window (e.g., every 1–5 minutes) and delivers batched, idempotent payloads via **Standard Webhooks** (HMAC-SHA256, unique `event_id`) backed by River transactional enqueue and retries:
   - `compute_cu_seconds`: autoscaler-agent `effective_compute_seconds` (vCPU-seconds) ÷ vCPUs per CU, mapped by `endpoint_id` back to primary, read replica, and ephemeral computes; the Docker runtime has no autoscaler-agent, so Pigeon synthesizes it from start/stop duration × fixed CU;
   - `root_storage_bytes` and `child_storage_bytes`: from pageserver `timeline_logical_size` and `written_size_since_parent`; actual data size for root branches, min(accumulated changes, logical size) for child branches;
   - `history_bytes`: from pageserver `pitr_history_size_since_parent`;
   - `data_transfer_bytes`: from proxy `proxy_io_bytes_per_client` (`direction=egress`), with `project_id` filled in by Pigeon from `endpoint_id`;
   - Lifecycle events: Operation status changes, `maintenance_scheduled`, branch archive/expiry, project delete/recover.

---

## 6. Single-Region Deployment Topology

Each region deploys one self-contained Kubernetes cluster via `deploy/helm/neon` and `deploy/helm/pigeon`:

- **Stateless Deployments**: `neon-proxy` (behind L4 TLS SNI LoadBalancer), `pigeon` (`api` & `worker` roles), `storage_broker`, `storage_controller`, `endpoint_storage` (LFC state offload/prewarm), `neonvm-controller`, `autoscale-scheduler`, tenant telemetry collector.
- **Valkey** (required in production; primary/replica or Sentinel HA): proxy cache invalidation channel, query cancellation keys, and cache invalidation between Pigeon replicas.
- **DaemonSets**: `autoscaler-agent` (on compute worker nodes, with `scaling.computeUnit` and the billing endpoint pointing at Pigeon), `neonvm-vxlan-controller` + Multus/Whereabouts (the `extraNetIP` overlay network that survives live migration), `generic-device-plugin` (exposes `/dev/kvm` and `vhost-net` to VM pods; dev clusters can disable `enableAcceleration` and run without KVM).
- **Kubernetes version**: Follows the neon-autoscaling baseline, currently **1.31** (the version it is built and tested against, not a Pigeon minimum). `autoscale-scheduler` is a kube-scheduler plugin compiled against the `k8s.io/kubernetes` v1.31.7 scheduler framework, `client-go` is pinned to v0.31.7, and the kind/k3d test clusters run 1.31.6, so the cluster must stay within version skew of 1.31. Upgrading Kubernetes requires upgrading the autoscaling components in lockstep (per its `UPDATING-K8S.md`: `go.mod`, Makefile tooling, and the cluster-autoscaler patch); the cluster cannot be upgraded on its own. Note that 1.31 is past upstream community support; see the roadmap Phase 1b risk item.
- **Dynamic Computes**: `NeonVM` CRDs managed by `libs/runtime/neonvm`, using local NVMe `emptyDir` for LFC and temp files (sized per §4.2); NeonVM live-migrates VMs off saturated nodes.
- **StatefulSets (Headless Services)**:
  - `safekeeper` (3 replicas across AZs with PodAntiAffinity on low-latency high-IOPS SSD PVCs).
  - `pageserver` (storage-optimized nodes with local NVMe for hot layers and `O_DIRECT` I/O).
- **Durable Metadata DB**: High-availability PostgreSQL (e.g., CloudNativePG) hosting `storage_controller` metadata (critical for generation numbers) and `pigeon` metadata, Operations, and River tables.
- **Object Storage**: Region-aligned S3-compatible bucket (e.g., Cloudflare R2 with regional location hint, Hetzner Object Storage in the same network zone, or AWS S3).
- **Egress NAT IPs**: The region's outbound NAT addresses must be stable and published (external publishers must allowlist them when Neon acts as a logical replication subscriber).
- **Pigeon rollout and configuration** (as of 2026-12-07): the metadata schema is migrated with `atlas migrate apply` (`libs/store/migrations`) before a rollout; `pigeon serve` only checks the Atlas revision table and refuses to start when a migration this binary ships is missing (`--skip-migration-check` overrides it). `pigeon migrate` then brings River's tables up to date; `worker` and `all` processes also do so at startup. Every flag of `serve` can be set as a `PIGEON_<FLAG>` environment variable (flag wins); the secrets are environment-only: `PIGEON_SIGNING_KEY` (or `--signing-key-file`, the same Ed25519 key in every process), `PIGEON_PROXY_TOKEN` and `PIGEON_API_TOKEN`. Both roles need the compute runtime, because wake-up starts computes synchronously; every role needs the storage topology, because the hooks serve compute specs and the worker pushes them with `/configure`: `--safekeepers`, and `--topology static` (the default) with `--pageserver-url`, or `--topology storcon` (2026-12-08), where `--pageserver-url` is only a fallback (§5.1 item 2); only `api`/`all` serve the hooks and need the proxy token and the API token (and, with `--topology storcon`, `PIGEON_STORCON_HOOK_TOKEN` and `--storcon-url`), and only `worker`/`all` execute Operations and need `--storcon-url`. `worker`/`all` also run the compute sweeps (§4.4), tuned with `--scale-to-zero-interval`, `--reaper-interval` (0 turns either off) and `--compute-stale-after`, the project purge (§4.1, `--purge-interval`) and the stuck-operation sweep (§4.3, `--stuck-operation-interval` and `--stuck-operation-after`); an interval of 0 turns a sweep off. `api`/`all` take `--proxy-domain`, the domain of the proxy's endpoint hostnames, for the connection URIs `CreateProject` returns (§4.5), and `--valkey-url` (or `PIGEON_VALKEY_URL`), the same Valkey the proxies use for `--redis-plain`; without it they fall back to PostgreSQL `LISTEN/NOTIFY` (`--cache-bus`) and log a warning (§5.1). The storage controller must be started with the signing key's public half as `--public-key`, since the worker authenticates with short-lived tokens signed by that key. `pigeon.toml` via koanf is not implemented yet.
