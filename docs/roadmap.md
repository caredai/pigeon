# Pigeon Roadmap & Feature Parity

> **English** | [简体中文](roadmap.zh-CN.md)

> Related docs: [Architecture Blueprint](architecture.md) · [PostgreSQL Fork & Modification Workflow](postgres-fork.md) · [PG 19 Development Plan](pg19-dev-plan.md) · [Neon Postgres Reference](neon/postgres/README.md) · [Neon Platform Manage & Operate Reference](neon/manage/README.md)

This document maps the gaps between open-source `neon` + `neon-autoscaling` and the feature set documented in [docs/neon/postgres](neon/postgres/README.md) and [docs/neon/manage](neon/manage/README.md), and breaks Pigeon's implementation into phased milestones.

---

## 1. Gap Summary vs. Neon Cloud Docs

| Category | Status in `neon` + `neon-autoscaling` | Pigeon Responsibility |
| :--- | :--- | :--- |
| **Core Storage & WAL** (`pageserver`, `safekeeper`, `storage_controller`, `storage_broker`) | Built-in | Integrate via `libs/neon` without modifying core logic. |
| **Wire Proxy & PgBouncer** (`proxy`, PgBouncer inside the compute) | Built-in (requires the control plane to implement the `cplane-v1` HTTP protocol; the proxy has no PgBouncer routing logic) | Implement `get_endpoint_access_control`, `wake_compute`, `endpoints/{id}/jwks`, and the standard error body (the `reason` drives proxy retries) in `apps/server/internal/hook`; return `6432` for `-pooler` endpoints; actively invalidate proxy caches via the Valkey channel `neondb-proxy-ws-updates` (architecture §5.1). |
| **Control-Plane Operations & Concurrency** | Missing (cloud control plane only) | Every asynchronous mutation becomes an `Operation`; conflicting writes on the same project/branch return `423 Locked`; Operations double as the system audit log (architecture §4.3). |
| **Live Vertical Autoscaling** (`neon-autoscaling` / NeonVM) | Built-in (requires CRD orchestration with specific labels/annotations) | Manage `VirtualMachine` CRDs in `libs/runtime/neonvm`: autoscaling labels, `bounds` and `billing-endpoint-id` annotations, `autoscale-scheduler`, `extraNetIP` routing, `targetRevision` acknowledgement; align the CU definition with autoscaler-agent `scaling.computeUnit`; > 16 CU fixed-size. |
| **Scale-to-Zero Lifecycle** | Partial (`compute_ctl` exposes `last_active` with built-in walsender/subscription/autovacuum exemptions; the proxy triggers wake-ups; neither autoscaling nor `compute_ctl` ever suspends) | Poll `/status.last_active` to enforce `suspend_timeout_seconds` (`0`/`-1`/60–604800) semantics, suspend via `/terminate?mode=fast` + NeonVM deletion, with generation/`compute_id` race protection and active-compute admission control. |
| **Dynamic CU Parameter Formulas** | Missing (neither `compute_ctl` nor the image computes `max_connections` etc.; only vm-monitor sizes the LFC from memory) | Implement pure formulas in `libs/computeplan` and write them into the ComputeSpec (`cluster.settings`, `pgbouncer_settings`, `neon.max_file_cache_size`, temp disk), classifying `/configure`-reloadable vs. restart-required parameters (architecture §4.2). |
| **Compute Image Updates & Maintenance Windows** | Missing (cloud control plane only) | Track image versions and uptime; rolling-restart computes not restarted for 28 days inside `maintenance_window`, notify in advance, and prewarm caches after restart. |
| **Advanced Branching & PITR** (Instant Restore, Reset from Parent, TTL, Archiving, Protected Branches, Schema-only, Time Travel) | Timeline primitives only (Branch/Bootstrap timeline creation, `archival_config`, `detach_ancestor`, `get_lsn_by_timestamp` + LSN leases); **no restore/swap API, no schema-only support** | Decouple Branch from Timeline, provide a unified Restore primitive (new timeline + pointer swap), build atomic orchestration state machines in `libs/control` and periodic workers in `libs/jobs`; push `pitr_interval` explicitly (pageserver default is 7 days). |
| **Project Deletion Recovery** | Missing | 7-day soft-delete window + deferred purge job (the purge and the `RecoverProject` API landed 2026-12-08). |
| **Read Replicas & Logical Replication Guardrails** | Primitives only | Sync primary params on replica start and rolling-restart replicas when the primary's `max_cu` changes; one-way `wal_level=logical` enablement; 40h inactive slot cleanup; strip inherited `pg_subscription` on child branches. |
| **Usage Metering & Outbound Delivery** | pageserver (storage/history), proxy (traffic), and autoscaler-agent (`effective_compute_seconds`) all push `{"events":[...]}` and drop failed batches; no aggregation or outbound delivery | Idempotently ingest all three pushes (return `2xx` on duplicates), convert vCPU-seconds to CU-seconds, attribute proxy events to projects via `endpoint_id`, split root/child storage and history, enable each component's object-storage backup for reconciliation, and deliver via River + `libs/webhooks`. |
| **Tenant Observability** | Computes ship `sql_exporter`, `postgres_exporter`, `pgbouncer_exporter` (no node_exporter); logs can go to rsyslog via `logs_export_host`; no per-tenant routing | A dedicated tenant telemetry pipeline exporting metrics and logs per project, filling in a host-metrics source, physically separated from control-plane metrics (architecture §4.6). |
| **PG 19 Core & Managed Extensions** | `neon/vendor` has only PG 14.18 / 15.13 / 16.9 / 17.5 with **no PG 18/19 adaptation**; `neon-postgres` tops out at `REL_18_STABLE_neon` (18.2); upstream Neon's PG 18/19 code is not public | Pigeon **supports only PG 19**: create `REL_19_STABLE_neon` in `neon-postgres`, add v19 to `neon` and drop v14–v17; reuse the upstream Dockerfile in `images/` to build the PG 19 image and remote extension bundles (`{base}/{BUILD_TAG}/{arch}/19/extensions/{ext}.tar.zst`); most extensions already support PG 19 upstream (`anon` 3.4.0, `pg_session_jwt` `main`, `pg_repack` `master`) and only need version bumps; `pg_graphql` and `pg_jsonschema` need our forks to carry their PG 19 PRs (see [postgres-fork §2.4](postgres-fork.md)). |
| **Upstream Platform & BaaS** (Accounts, Billing, Console, SQL Editor, Managed Auth, AI Gateway, Realtime Live SQL, Lakebase Search) | Out of scope for core engine | Accounts/Billing/Console belong to upstream cloud platforms; Data API (PostgREST) is planned for Phase 3. |

---

## 2. Implementation Phases

### Phase 0 — Repository & Toolchain Foundation

- Initialize `go.work`, `mise.toml`, `nx.json`, `package.json`, `pnpm-workspace.yaml`, `tools/nx-go/`, and `.golangci.yml` (with `depguard` layering rules).
- Scaffold `libs/proto` (`edition = "2023"`, Opaque API, `buf lint`, `protovalidate`) and verify `pnpm nx affected -t build test lint tidy-check buf-lint`.
- Verify and pin the Connect-Go major version and module path; weigh "multi-module + Nx" against "single module + `internal` packages" and decide.
- Status 2026-12-07: the three items above are done. Multi-module + Nx was chosen; Connect-Go is pinned at `connectrpc.com/connect` v1.21.1; `libs/computeplan`, `libs/pgident` and the `Operation` status machine in `libs/core` landed early, and `apps/server` serves `/healthz` and `/readyz`. Every target passes under `pnpm nx run-many`.
- Set up `libs/dockertest` and `deploy/compose/` for local end-to-end development against `neon` (`pageserver`, `safekeeper`, `storage_controller`, `proxy`, Valkey, MinIO).
  - Status 2026-12-08: `libs/dockertest` (standard library only, Docker Engine API) gives the gated integration tests PostgreSQL and Valkey from `PIGEON_TEST_*_URL` or, with `PIGEON_TEST_DOCKER=1`, from containers of local images; it never pulls. `apps/server/Dockerfile` builds a static (`CGO_ENABLED=0`) `pigeon` on `scratch` as UID 65532. `deploy/compose/compose.yaml` wires Pigeon (Docker compute runtime), the metadata PostgreSQL, Valkey, MinIO, Atlas migrations, `storage_broker`, `storage_controller` (`--dev`), one pageserver, one safekeeper and the proxy (self-signed TLS for `*.localtest.me`). It was checked with `docker compose config`, and its PostgreSQL, Valkey, MinIO and Pigeon services were started from local images; the Neon services need a `neon` and a compute image built from `../neon`, which are not published, so the end-to-end loop has not run yet. Every image is chosen by a variable (`NEON_IMAGE`, per-service `*_IMAGE`, `COMPUTE_IMAGE` / `COMPUTE_TAG`, `PIGEON_IMAGE`), the header of `compose.yaml` gives the `docker build` commands for the `neon` and the v19 compute image from `../neon`, and the stack starts with `--pull never`. `apps/server/e2e` (gated by `PIGEON_TEST_E2E=1`; it skips when the images are missing locally, checked with `dockertest.MissingImages`) runs the Phase 1a loop against a running stack: create a project, connect through the proxy and run SQL, create a branch and query it, measure the branch-creation p95, wait for scale to zero, and wake again. Its package comment has the commands; it compiles, is linted and skips, but has not run.
- Pin the Neon compatibility baseline (`neon` @ `fa504217c`, `neon-autoscaling` @ `a4bce09e`; see architecture §5.1) and record request/response samples for `cplane-v1`, storcon callbacks, ComputeSpec pull, and the three metering pushes as contract-test fixtures. The three items previously marked "to be verified" (proxy cache invalidation, metering payloads, LSN-by-timestamp) have been verified against source.
- Set up the PostgreSQL fork workflow ([fork doc](postgres-fork.md) §3): add an `upstream-pg` remote to `neon-postgres` and start the patch ledger; development and CI use v17 as a temporary baseline (never offered to users) while the PG 19 port runs as a parallel workstream (see below).

### Phase 1a — Local Loop & Data Model Lock-in

**Goal**: On the Docker runtime, run the full loop—create a project, connect via `neon proxy` (waking a compute), run SQL, branch in seconds, and suspend on idle—while locking in the data model that is hard to change later.

- **Data model** (`libs/core` & `libs/store`, Atlas + `sqlc`):
  - `projects` (with `pg_version`, `deleted_at`), separate `branches` and `timelines` tables (`branches.current_timeline_id`), `endpoints` (with `generation`, image version, last start time), `roles` (branch-scoped, SCRAM verifiers only), `databases`, `ip_allow_rules`, `idempotency_keys`, `operations`.
  - Three configuration layers: `ProjectLimits` / `ProjectDefaults` / `EndpointSettings`.
  - A compute event log (start, suspend, CU allocation changes) so Phase 2 metering can replay history instead of being impossible to backfill.
- `libs/computeplan` & `libs/pgident`: CU bounds/span/fixed-size validation, `suspend_timeout_seconds` rules, PG parameter formulas and restart-required classification, LSN and connection string / endpoint hostname builders.
- `libs/neon`: Clients for `storage_controller` (EdDSA JWT), pageserver passthrough, and `compute_ctl`, plus the ComputeSpec builder (including `pgbouncer_settings` overrides and SCRAM verifier pass-through).
- `libs/runtime/docker`: `ComputeRuntime` implementation.
- `libs/control`, `libs/jobs` (River), `libs/cache`, `libs/crypto`:
  - Operation model, resource locks, and conflict matrix; Project/Branch/Endpoint CRUD with `Idempotency-Key` support.
  - Proxy `cplane-v1` hooks: `get_endpoint_access_control` (SCRAM verifier, IP allowlist, suspension expressed as an error body), synchronous `wake_compute` + singleflight (`-pooler` → `6432`), `endpoints/{id}/jwks`; publish proxy invalidations to Valkey and reuse it for cross-replica cache invalidation.
  - `compute_ctl` spec pull endpoint `/compute/api/v2/computes/{compute_id}/spec` and `/configure` push.
  - `storage_controller` hooks (`notify-attach`, `notify-safekeepers`, returning `423` on conflicts).
    - Status 2026-12-08: `notify-attach` is served with `--topology storcon` (architecture §5.1 item 2). The placement is stored per shard in `tenant_shards`, with the pageserver address looked up in storcon's node registry; compute specs take their pageservers from it, and a move schedules `apply_config` for every running compute of the tenant, replicas included, in the same transaction. Repeats are no-ops, and the hook answers `200` once committed instead of `423` on conflicts. The bearer token is a static shared secret (`PIGEON_STORCON_HOOK_TOKEN`). `--topology static` remains the default for the single-pageserver compose stack, which has not run storcon-driven placement end to end. `notify-safekeepers` is served the same way: the set and its generation are stored per timeline in `timeline_safekeepers`, a newer generation schedules `apply_config` for the running computes of that timeline, and compute specs take `safekeeper_connstrings` and `safekeepers_generation` from it; repeats and older generations are no-ops. Recording the first safekeepers from storcon's timeline-creation response (needed for `--timelines-onto-safekeepers`) is open. `import_complete` stays open: it reports imports Pigeon never starts (architecture §5.1 item 2).
  - Scale-to-Zero periodic worker (polling `/status.last_active`, `/terminate?mode=fast`, generation/`compute_id` race protection).
  - Status 2026-12-08: project deletion runs end to end. `DeleteProject` suspends the computes at once; after the 7-day window the `project_purge` periodic task schedules `suspend_project` then `delete_tenant`, which deletes the tenant (storcon `404` on a retry counts as done) and leaves tombstones (architecture §4.1). The `stuck_operations` periodic task fails Operations unchanged for 30 minutes whose River job is gone or finished, so they release their locks (architecture §4.3). `RecoverProject` undeletes a project inside the 7 days and before the purge, without resuming its computes, and `RestartEndpoint` schedules `restart_compute` on request; `UpdateEndpoint` already schedules it when a restart-required parameter changes (architecture §4.1, §4.2, §4.4). The `branch_expiry` periodic task deletes expired branches through the `DeleteBranch` path and skips deleted projects (architecture §4.1).
- `apps/server`: Single binary (`all`/`api`/`worker`), Connect-Go + Vanguard REST, API-key auth, OpenTelemetry wiring.
  - Status 2026-12-08: the single binary with its three roles, Connect-Go (Connect, gRPC, gRPC-Web), Vanguard REST at the `google.api.http` paths and the static API key are done (architecture §5.2). OpenTelemetry traces and metrics are wired, the data-plane hooks included (architecture §4.6); the OpenAPI document is generated and checked for drift (`buf-gen-check`); logs go to stderr as JSON with `trace_id`/`span_id` inside spans and are exported through `otelslog` when `OTEL_LOGS_EXPORTER` or an endpoint asks for it.

**Exit criteria**: End-to-end tests pass on compose; branch creation p95 < 1 s (excluding compute start); concurrent wake-up load tests show no duplicate starts; suspend/wake races covered with `testing/synctest`.

Status 2026-12-08: two of the four exit criteria are covered by tests (architecture §4.4). No duplicate starts: `TestConcurrentWakeAcrossReplicas` sends bursts of 60 concurrent `wake_compute` calls to three `api` replicas sharing one database and cache bus, and the runtime creates one compute per burst; this is a correctness test against a fake runtime, not a load test on compose. Suspend/wake races: `testing/synctest` tests in `libs/control` cover scale-to-zero against a replaced compute, wake-ups during a suspend, restart against wake-up, and a terminate `compute_id` mismatch. They found that a wake-up during `restart_compute` started the new compute before the old one was terminated, now fixed. End-to-end tests on compose and the branch-creation p95 are open: `apps/server/e2e` covers both (the p95 over `PIGEON_E2E_BRANCH_RUNS` branches without an endpoint, from `CreateBranch` until its operations finish), and waits for the v19 compute image.

### Phase 1b — Production Runtime & Deployment

**Goal**: A production-ready single-region control plane on Kubernetes + NeonVM.

- `libs/runtime/neonvm`: NeonVM CRD + Informer, CU bounds, temp disk sizing (from `computeplan` formulas), live-migration state handling; autoscaling labels and `bounds`/`billing-endpoint-id` annotations, `schedulerName: autoscale-scheduler`, `extraNetIP` as the wake-up address, `targetRevision` change acknowledgement.
- autoscaler-agent config: `scaling.computeUnit` matches the `computeplan` CU definition, and the billing endpoint points at Pigeon (also the CU source for Phase 2 metering).
- `endpoint_storage` deployment and ComputeSpec prewarm parameters (`autoprewarm`, `offload_lfc_interval_seconds`).
- Active-compute admission control (`max_active_computes`).
- **Kubernetes version risk**: The neon-autoscaling baseline is pinned to 1.31, which is past upstream community support, so production clusters can only rely on managed-provider extended support. Decide within Phase 1b whether to wait for upstream autoscaling to upgrade or upgrade it in our fork per its `UPDATING-K8S.md` (`go.mod`, the scheduler plugin, the cluster-autoscaler patch), with kind/k3d regression tests for the upgrade.
- mTLS/JWKS auth; full `ProjectLimits` validation.
- `deploy/helm/pigeon` & `deploy/helm/neon`: Production Kubernetes Helm charts (Kubernetes version follows the neon-autoscaling baseline, currently 1.31; including HA Valkey, `neonvm-vxlan-controller` + Multus, `generic-device-plugin`, and egress NAT IP planning).

**Exit criteria**: Cold-start wake-up p99 meets a few-hundred-millisecond target (exact value set during Phase 1b); proxy auth stays available during rolling upgrades of `api` replicas; suspension rejects all proxy auth within seconds.

### Phase 2 — Production Branching, Metering & Operational Lifecycle

**Goal**: Parity with Neon's core database workflows and day-2 operations, with full readiness for upstream cloud billing integration.

- **Advanced Branching State Machines** (built on the unified `RestoreBranch` primitive):
  - **Instant Restore & Reset from Parent** (storage has no restore API: resolve the target LSN via `get_lsn_by_timestamp?with_lease=true` → create a new timeline → swap `current_timeline_id` → restart the compute; call `detach_ancestor` when it must become an independent root; preserve original Branch ID / Endpoint / connection string; `preserve_under_name` rules; move children to the backup branch; root-branch status changes; drop replication slots on restore). Status 2026-12-08: `RestoreBranch` from the branch itself or its parent at an LSN, a timestamp (`get_lsn_by_timestamp` through storcon) or the head, and `ResetBranch`, are done, with the backup branch, child moves, compute restarts that are skipped when the restore fails, TTL renewal, a lease on every shard for the branch point right before the create, and the `timeline_reaper` sweep that deletes timelines failed restores and deletions left in storage (architecture §4.1, §4.3); restore from other branches, `detach_ancestor` and slot cleanup are open.
  - **Time Travel Ephemeral Endpoints**: 0.5 CU ephemeral branch and read-only compute, destroyed after 30 s idle, hidden from branch listings, no tenant telemetry but counted in CU usage; a prerequisite for confirming the target point before a restore (moved up from Phase 3). The proxy already forwards `neon_lsn`/`neon_timestamp` as `wake_compute` `options`; Pigeon starts a `Static(lsn)` compute and returns its address, using `WRONG_LSN_OR_TIMESTAMP` for requests outside the history window.
  - **Protected Branches**: block delete/reset/expiry, exempt from archiving, optional password regeneration on child branches; IP Allow can optionally apply to protected branches only.
  - **Branch Expiration (TTL)** worker, at most 30 days, with `ttl_interval_seconds` recalculation on reset. Status 2026-12-08: the expiry sweep is done (`branch_expiry`, architecture §4.1); the recalculation waits for Reset.
  - **Branch Archiving** worker (14d/24h & unarchived-limit policies, protected-branch and running-compute exemptions, automatic ancestor unarchiving on access).
  - **Schema-only Branches** (no native storage support: automated `pg_dump --schema-only` → Bootstrap-mode root timeline → restore; per-branch storage cap).
- **Read Replicas & Logical Replication Guardrails**:
  - Sync `max_connections`, `max_prepared_transactions`, `max_locks_per_transaction`, `max_wal_senders`, `max_worker_processes` on replica start; rolling-restart replicas when the primary's `max_cu` changes.
  - One-way project-level `wal_level=logical` switch (triggering a project-wide rolling-restart Operation), 40h inactive replication slot GC, and child-branch subscription cleanup.
- **Usage Metering & Webhooks**:
  - `libs/metering` + `libs/webhooks`: Idempotently ingest pageserver, proxy, and autoscaler-agent pushes (the proxy sends no auth header, so isolate its endpoint by network; enable object-storage backups for reconciliation); aggregate `compute_cu_seconds` (`effective_compute_seconds` ÷ vCPUs per CU), `root_storage_bytes`, `child_storage_bytes`, `history_bytes`, `data_transfer_bytes`, plus Operation and lifecycle events per fixed window, with transactional River + Standard Webhooks delivery.
- **Operational Lifecycle**:
  - Compute image versioning, `maintenance_window` and `maintenance_scheduled_for`, 28-day-threshold rolling restarts, advance notifications, and post-restart cache prewarming.
  - 7-day project soft delete and recovery. Status 2026-12-08: soft delete and the purge after 7 days are done (Phase 1a); recovery (`RecoverProject`) is done too.
  - Tenant telemetry pipeline (scrape `sql_exporter`/`postgres_exporter`/`pgbouncer_exporter`, collect logs via `logs_export_host`, export per project, with restricted `pg_settings` such as the slow-query log threshold).
- **Extension Packaging (`images/`)**:
  - Reuse neon `compute/compute-node.Dockerfile` for automated PG 19 builds of core extensions (`pgvector`, `postgis`, `pg_cron`, `wal2json`, `pg_stat_statements`, plus `anon` 3.4.0, `pg_session_jwt`, `pg_repack`, `pg_partman`, with sources and pinned versions per [postgres-fork §2.4](postgres-fork.md)), with the API exposing the currently available set.

### Phase 3 — Extended Workflows & Data Plane Add-ons

- **Data Anonymization Workflow**: Static masking state machine (`created → initialized → anonymizing → anonymized`, plus `initialization_error` and `error`) backed by `anon` with temporary FK cascade handling; dalibo upstream `anon` 3.4.0 already supports PG 19, so the work is a version bump plus rebasing Neon's `anon_v2.patch` ([postgres-fork §2.4](postgres-fork.md)).
- **Managed Data API**: Per-branch PostgREST orchestration, external JWKS config (via `pg_session_jwt`, Ed25519), schema cache refresh, and database advisor linting; mutually exclusive with IP Allow; `pg_session_jwt` `main` already supports PG 19; pin that commit until a release tag ships ([postgres-fork §2.4](postgres-fork.md)).
- **Snapshots & Scheduled Backups**: Root-branch snapshot lifecycle and scheduled retention.

### Parallel Workstream — PG 19 Core Port

Runs in parallel with Phases 0–2; the full assessment is in the [PostgreSQL fork doc](postgres-fork.md) §4 (estimated 17–31 engineer-weeks, about 3–5 months for 2–3 engineers). Tasks, owners, and dates are in the [PG 19 development plan](pg19-dev-plan.md), which targets M1 on 2027-01-22, M2 on 2027-03-05, M3 on 2027-04-02, and M4 on 2027-04-16, with 4 weeks of buffer:

- **M1 — Core branch builds**: fetch upstream `REL_19_STABLE`, forward-port the ~100 commits of `REL_18_STABLE_neon` into `REL_19_STABLE_neon`, and pass native PG regression.
- **M2 — `neon` supports v19 (alongside v17)**: review PG 18 and 19 WAL format changes in `postgres_ffi` / `wal_decoder` / pageserver `walingest`; adapt `pgxn/neon` to the PG 18+ smgr (starting with `io_method=sync`); fix the exact-version checks in `neon_rmgr` and the compat-header clash; core `test_runner` cases and the page-by-page WAL comparison test pass.
- **M3 — Image & performance**: PG 19 compute image and extension set; AIO / prefetch performance no worse than v17.
- **M4 — v19 for users**: v19 becomes the default. v14–v16 are already dropped (N1); v17 stays in `neon` and its CI as an internal verification baseline and is never offered to users (decided on 2026-12-07). Before GA, Pigeon switches to accepting only `pg_version = 19`.

**Exit criteria**: all Pigeon Phase 1b end-to-end tests pass on v19; zero differences in the page-by-page WAL comparison; one upstream minor merge rehearsed through the workflow (fork doc §3.4) within 7 days.
