# PG 19 Data Plane Development Plan

> **English** | [简体中文](pg19-dev-plan.zh-CN.md)

> Related: [PostgreSQL Fork & Modification Workflow](postgres-fork.md) · [Implementation Roadmap](roadmap.md) · [Architecture Blueprint](architecture.md)

This document turns the PG 19 port into executable tasks. It assigns each task to a repository and gives its order, owner role, and acceptance criteria. Other documents cover the rest:

- [postgres-fork](postgres-fork.md) explains *why* and *what*: Neon's patch inventory, the modification workflow, the feasibility assessment, and extension readiness.
- [roadmap](roadmap.md) places this work relative to the Pigeon control plane: it is the "Parallel Workstream — PG 19 Core Port".

Where they overlap, those two documents win.

## 1. Scope & Repositories

State as of 2026-12-07. All repos are expected as sibling checkouts in the parent directory of `pigeon` (see [AGENTS.md](../AGENTS.md)).

| Repo | Origin / upstream | Role | Current state | Working branch |
| :--- | :--- | :--- | :--- | :--- |
| `neon-postgres` | `caredai/neon-postgres` ← `neondatabase/postgres` + postgresql.org | Neon-patched PostgreSQL core | `main` at `0061a6b2d20`. The newest pushed branch is `REL_18_STABLE_neon` (18.2). Remotes `upstream-pg` and `neon-upstream` are added, and upstream `REL_19_STABLE` plus the `REL_19_*` tags are fetched. `REL_19_STABLE_neon` exists locally, based on `REL_19_0` (`5c839a2a08b`), with ledger groups A and B merged as of 2026-12-07. It is not pushed yet | `REL_19_STABLE_neon` |
| `neon` | `caredai/neon` ← `neondatabase/neon` (frozen at `fa504217c`) | pageserver, safekeeper, proxy, `compute_ctl`, `pgxn/*`, compute image | `main` supports v14–v17. Branch `trim/v17-only` (N1, 2026-12-07, not pushed) supports only v17. Only the v17 submodule is initialized, from the sibling `../neon-postgres` | `main` (topic branches `<topic>/v19`) |
| `neon-autoscaling` | `caredai/neon-autoscaling` ← `neondatabase/autoscaling` | NeonVM, autoscaler-agent, scheduler plugin | `main` at `a4bce09e` (2025-09-23); upstream has newer commits (2025-12-16) | `main` |
| `pg_graphql` | `caredai/pg_graphql` ← `supabase/pg_graphql` | GraphQL extension | `master` = upstream v1.6.3 (PG ≤ 18). PG 19 support is in upstream PR #667, not yet merged | `pg19` |
| `pg_jsonschema` | `caredai/pg_jsonschema` ← `supabase/pg_jsonschema` | JSON Schema extension | `master` = upstream (PG ≤ 18). PG 19 support is in upstream PR #111, not yet merged | `pg19` |
| `h3-pg` | `caredai/h3-pg` ← `postgis/h3-pg` (formerly `zachasme/h3-pg`) | H3 geospatial index | `main` (`f8868e0`) already tests PG 19 in CI (commit `7b3f547`, 2026-06-30). The last release, v4.5.0, predates that | `main` (pinned commit) |
| `pigeon` | `caredai/pigeon` | Control plane and `images/` build | Docs only | `main` |

Extensions that **need no fork** are pinned by version in `neon/compute/compute-node.Dockerfile` (see [postgres-fork §2.4](postgres-fork.md)): `pg_session_jwt`, `anon`, `pg_tiktoken`, `pg_repack`, `timescaledb`, and `pg_partman`.

## 2. Working Principles

- **v17 stays as the verification baseline, also after M4.** Pigeon Phase 0–1b develops against v17, so `neon` must keep building and passing tests on v17 throughout the port. After M4, v17 stays in `neon` (build, CI, `test_runner`) as an internal reference: when v19 misbehaves, the same scenario runs on v17 to tell a v19 regression from inherited Neon behavior. v17 is never offered to users (decided on 2026-12-07).
- **Trim before adding.** Remove v14–v16 from `neon` *first* (task N1). This avoids fetching three PG trees we will never ship, and it shrinks every later diff, CI matrix, and test run.
- **Correctness before performance.** Bring up v19 with `io_method=sync` and a synchronous smgr read path. AIO and prefetch come in a separate stage (N9), behind the WAL page-comparison safety net (Q2).
- **Keep provenance.** Forward-port Neon's commits with `git cherry-pick -x`, keeping the original author. Our own changes carry the `[pigeon]` prefix and get a ledger entry (postgres-fork §3.3).
- **Small, gated merges.** Each task lands as one or more PRs into our fork, and each PR passes the gates of postgres-fork §3.5 that apply to it.
- **Upstream-friendly extension patches.** Changes in the `pg_graphql`, `pg_jsonschema`, and `h3-pg` forks stay minimal so we can drop them once upstream releases.

## 3. Workstreams & Tasks

Task IDs: **P** = `neon-postgres`, **N** = `neon` core, **X** = compute image and extensions, **A** = `neon-autoscaling`, **I** = Pigeon integration, **Q** = testing, CI, and hardening. Effort is in engineer-weeks.

### 3.1 P — `neon-postgres` Core Branch

| ID | Task | Depends on | Effort | Acceptance |
| :--- | :--- | :--- | :--- | :--- |
| P1 | Add the `upstream-pg` and `neon-upstream` remotes. Fetch `REL_19_STABLE` and the `REL_19_0` tag. Create `REL_19_STABLE_neon` from `REL_19_0` and protect it on GitHub | — | 0.5 | Branch pushed. `.gitmodules` / CI point at it |
| P2 | **Patch ledger.** Classify the 103 non-merge commits of `REL_18_STABLE_neon` (since `Stamp 18.2`) into groups: build/test infra, smgr API and AIO hooks, WAL-format changes (`t_cid`, all-zero page), startup and `neon.signal`, SLRU on-demand download, walproposer/replication hooks, LFC/prefetch hooks, and misc. Write `PATCHES.md` with each commit's group, PG 19 status, and removal path | P1 | 1 | Every commit classified. Reviewed by the core owner |
| P3 | **Forward-port group by group**, in dependency order: infra → smgr/AIO hooks → WAL-format → startup/SLRU → walproposer → the rest. Each group is a `<group>/v19` topic branch | P2 | 2–3 | Each group builds with `-Werror`. The ledger is updated |
| P4 | Native regression: `make check-world`. Record expected Neon differences (`fsync`, tablespaces, etc.) as expected output | P3 | 0.5–1 | Green, except for documented expected diffs |
| P5 | Tag `REL_19_0_neon`. Point `neon`'s `vendor/postgres-v19` at it | P4 | — | **M1** |
| P6 | **Minor-merge drill.** Merge 19.1 (expected around 2027-02-11) through the postgres-fork §3.4 flow | P5 | 0.5 | Merged and tagged within 7 days of release |

### 3.2 N — `neon` Core Adaptation

| ID | Task | Depends on | Effort | Acceptance |
| :--- | :--- | :--- | :--- | :--- |
| N1 | **Trim to v17 only.** Remove v14/v15/v16 from `Makefile` `POSTGRES_VERSIONS`, `.gitmodules`, `vendor/revisions.json`, the `postgres_ffi` version macros, `pg_constants_v1[456].rs`, the `walrecord.rs` / `decoder.rs` / `walingest.rs` arms, `compute-node.Dockerfile` cases, `compute/patches/*v1[456]*`, the `test_runner` `PgVersion` enum and skip markers, and the CI matrices. Re-point `use postgres_ffi::v14::…` imports to v17. Regenerate the v14-based pageserver fixtures (`short_v14_redo.page`, etc.) on v17 | — | 1–2 | `make` and `cargo test` pass. `test_runner` regression passes on v17 |
| N2 | **v19 scaffolding.** Add the `vendor/postgres-v19` submodule (our `REL_19_STABLE_neon`) and `POSTGRES_VERSIONS = v19 v17`. Make `walproposer-lib`, `neon-pgindent`, and `libs/walproposer/build.rs` take the version from a variable instead of hardcoding v17. Widen `PgVersionId` to accept `190000..200000` | N1, P3 (infra group) | 0.5–1 | v19 core and the Rust workspace compile (C extensions may still fail) |
| N3 | **`postgres_ffi` v19.** Add the bindgen target, `pg_constants_v19.rs`, the version-list macros, and `XLOG_PAGE_MAGIC` / control file checks | N2 | 1 | Unit tests in `postgres_ffi` pass for v19 |
| N4 | **WAL-format review 17 → 19** (note: [pg19-wal-format](pg19-wal-format.md)). Diff `src/include/access/*_xlog.h`, `xlogrecord.h`, `rmgrlist.h`, `catalog/pg_control.h`, and the `storage/` standby and lock definitions. Write a review note listing every record change. Update `walrecord.rs`, `wal_decoder/decoder.rs`, and pageserver `walingest.rs` (the `PG14..=PG17` range and the `>= PG17` branches), plus `basebackup.rs` for data-directory layout changes | N3 | 2–4 | Review note signed off by two people. Decoder unit tests cover each changed record |
| N5 | **`pgxn` compile and compat fixes.** Guard `INT64_HEX_FORMAT` in `neon_pgversioncompat.h`. Change `neon_rmgr_decode.c` from `== 16`/`== 17` to reviewed `>=` checks. Walk all 123 `PG_VERSION_NUM` conditionals | N2 | 1 | All of `pgxn/*` builds on v17 and v19 with `-Werror` |
| N6 | **smgr on PG 19, synchronous.** Adapt `pagestore_smgr.c` to the PG 18+ smgr interface, using the core hooks from P3 with `io_method=sync` and no AIO. Adapt `neon_walredo` `inmem_smgr.c`/`walredoproc.c` and `walproposer_pg.c` | N5, P3 (smgr group) | 3–5 | Compute starts on v19, reads pages from the pageserver, and `pgbench -i` plus a short run succeed |
| N7 | **`compute_tools` and spec.** Parse `"19"` in `extension_server.rs`. Have `compute_ctl` emit PG 19 GUCs (`io_method`, `pg_plan_advice` preload, etc.). Set PG 19 `max_connections` / `shared_buffers` per Neon's formulas | N2 | 0.5–1 | `compute_ctl` brings up a v19 compute from a Pigeon ComputeSpec |
| N8 | **`test_runner` v19.** Add `PgVersion.V19`, make `DEFAULT_PG_VERSION` configurable, triage the ~31 skip markers, and add v19 compatibility snapshots | N1, N6 | 1–2 | Core suites (`regress`, `test_branching`, `test_pitr`, `test_replica`, `test_logical_replication`) pass on v19 → **M2** |
| N9 | **AIO and prefetch.** Implement `smgr_startreadv` on top of the communicator/prefetch path and validate `io_method=worker`. Re-tune LFC and prefetch | N8, Q2 | 3–5 | Q4 benchmarks no worse than v17, with zero diffs in the Q2 comparison |
| N10 | **v19 as the default.** Make v19 the default in `neon` (`DEFAULT_PG_VERSION`, compute image, `compute_ctl`). Keep v17 building and tested in CI as the verification baseline; do not remove it | M3 | 0.5 | **M4** |

### 3.3 X — Compute Image & Extensions

| ID | Task | Depends on | Effort | Acceptance |
| :--- | :--- | :--- | :--- | :--- |
| X1 | **Dockerfile v19 branches.** Add v19 to the ~15 `case "${PG_VERSION}"` blocks in `compute-node.Dockerfile`. Port `contrib_pg17.patch`, `pg_stat_statements_pg17.patch`, `pg_hint_plan_v17.patch`, `pgaudit-parallel_workers-v17.patch`, and `cloud_regress_pg17.patch` to v19 | N5 | 1–1.5 | The image builds for v19 on amd64 and arm64 |
| X2 | **Tier-1 extensions.** For `pgvector`, `postgis`, `pg_cron`, `wal2json`, `pg_stat_statements`, `pgaudit`, and `pg_hint_plan`, pick versions that support PG 19 and update the per-extension patches | X1 | 1–2 | `CREATE EXTENSION` plus each extension's tests pass on v19 |
| X3 | **Phase 3 extensions.** `pg_session_jwt` pinned to `main` `137bbd39fb` (pgrx 0.19.5). `anon` 3.4.0 with `anon_v2.patch` rebased, kept in `neon.unstable_extensions`. `pg_tiktoken` `main` `99cb61d1f6`. `pg_repack` pinned to a `master` commit, with `pg_repack.patch` rebased | X1 | 1 | Same as X2. The anon grants work for `neon.privileged_role_name` |
| X4 | **`pg_graphql` / `pg_jsonschema` forks.** On a `pg19` branch, apply upstream PRs #667 and #111 (pgrx 0.20.1) and add CI against our `REL_19_STABLE_neon`. Tag `v<upstream>-caredai.N`. Port `pg_graphql.patch` (test expectations). Retire the fork once upstream releases | — (CI needs P5) | 1 | `cargo pgrx test pg19` is green. The image consumes the tag |
| X5 | **`h3` / `h3_postgis`.** Pin our `h3-pg` fork to a `main` commit that tests PG 19, and verify that PostGIS on v19 supports `h3_postgis` | X2 (PostGIS) | 0.5 | Tests pass on v19 |
| X6 | **Waiting on upstream.** Bump `timescaledb` to 2.33.0 once released. Run `pg_partman` v5.5.x regression on v19 | X1 | 0.5 | Passes, or each extension is marked unavailable in the capability set |
| X7 | **Remote extension bundles.** Publish `{base}/{BUILD_TAG}/{arch}/19/extensions/{ext}.tar.zst` and the manifest. Expose the available set through Pigeon's capability API | X2–X6, I1 | 0.5–1 | `compute_ctl` downloads extensions on demand on v19 |

### 3.4 A — `neon-autoscaling`

| ID | Task | Depends on | Effort | Acceptance |
| :--- | :--- | :--- | :--- | :--- |
| A1 | Merge `neondatabase/autoscaling` up to its latest commit (2025-12-16) into `caredai/neon-autoscaling` `main` | — | 0.5 | kind/k3d e2e passes |
| A2 | Run the v19 compute image under NeonVM through `vm-builder`. Check the PG-version assumptions in the VM spec and in `compute_ctl` / `vm-monitor` (cgroup, LFC sizing) | X1, A1 | 0.5–1 | Scale-up and scale-down under load on v19 without connection loss |
| A3 | Kubernetes version upgrade beyond 1.31 (the scheduler plugin's `k8s.io/kubernetes` and cluster-autoscaler patch). Tracked separately as a roadmap risk item and **not** on the PG 19 critical path | — | 2–3 | Out of scope for M1–M4 |

### 3.5 I — Pigeon Integration

| ID | Task | Depends on | Effort | Acceptance |
| :--- | :--- | :--- | :--- | :--- |
| I1 | `images/` pipeline. Build compute, pageserver, safekeeper, proxy, and storage-controller images from our `neon` fork, with a `BUILD_TAG`, multi-arch, and an SBOM. Produce a v17 image first (Phase 0) and add v19 at X1 | N1 | 1 | Images published to our registry |
| I2 | `pg_version` gating. During development, accept `17` only behind an internal flag; at M4, accept only `19` | M4 | 0.5 | API validation and Project hierarchy match architecture §5 |
| I3 | Run the Phase 1b end-to-end suite on v19 | M3, Phase 1b | 0.5–1 | Roadmap workstream exit criterion |

### 3.6 Q — Testing, CI & Hardening

| ID | Task | Depends on | Effort | Acceptance |
| :--- | :--- | :--- | :--- | :--- |
| Q1 | **CI rebuild.** `neon` has 43 workflows. 18 of them need Neon's self-hosted runners (`small`/`large`/`large-metal`/`large-arm64`), and 36 use Neon secrets or AWS. Keep only build, unit, regress, and image workflows, and disable the rest. **Current stage (decided 2026-12-07):** standard GitHub-hosted runners (free for our public repos) run builds and unit tests. All jobs that would need large runners are **paused**: the `neon` full regression, compute image builds, and benchmarks. Those run manually on a developer workstation, inside an arm64 Linux container, before merging core changes. Revisit at M3, when multi-arch images and trustworthy benchmarks need a self-hosted x86 server (16–32 cores, 128 GB RAM, 2 TB NVMe, ephemeral runners triggered only on `main` or org-member PRs). Do not use paid larger hosted runners. Add sccache for builds | — | 1–2 | Hosted CI for `neon-postgres` and `neon` covers build + unit tests. A documented local command runs the full regression in the container |
| Q2 | **WAL page-comparison harness.** Run a workload. Replay the same WAL on a local-storage (non-Neon `md` smgr) instance of our own `neon-postgres` build. Compare every relation page with the pageserver's reconstruction at the same LSN (`neon_test_utils.get_raw_page_at_lsn`), and the non-relation files with the existing `check_restored_datadir_content` helper. Build it on v17 first, then run it on v19 nightly | N1 | 1–2 | Zero diffs on v17 before N6 starts; zero diffs on v19 as an M2/M3 gate |
| Q3 | Full `test_runner` on v19: branching, PITR, read replicas, logical replication, walredo, and safekeeper failover | N8 | 1–2 | Green as an M3 gate |
| Q4 | Benchmarks: pgbench, bulk ingestion, and cold-start / scale-from-zero latency, v19 vs v17 on the same hardware | N8 | 1 | Regression threshold ≤ 5 % as an M3 gate |
| Q5 | Minor-merge rehearsal as a process check (the same task as P6) | P5 | — | Exit criterion |

## 4. Milestones & Schedule

The schedule assumes **3 engineers** from week W1 (Mon 2026-12-14):

- **E1** owns PG internals and core: P, N4, N6, N9.
- **E2** owns Rust, pageserver, and tests: N1–N3, N7, N8, Q2–Q4.
- **E3** owns compute, extensions, and infra: X, A, I, Q1, N5.

Week n starts on 2026-12-14 + 7(n−1). The plan does not account for holidays.

| Weeks | E1 | E2 | E3 | Milestone |
| :--- | :--- | :--- | :--- | :--- |
| W1–W2 | P1, P2 | N1 | Q1, A1, I1 (v17) | v17-only `neon` green; CI online |
| W3–W6 | P3, P4, P5 | N2, N3, Q2 (on v17) | N5, X4 | **M1 — core branch builds** (2027-01-22) |
| W7–W12 | N6 (sync smgr), P6 (19.1 ≈ 2027-02-11) | N4, N7, N8 | X1, X2, X3 | **M2 — `neon` v17 + v19, core tests green** (2027-03-05) |
| W13–W16 | N9 (AIO/prefetch) | Q3, Q4 | X5, X6, X7, A2 | **M3 — image & performance** (2027-04-02) |
| W17–W18 | Hardening | N10, I3 | I2 | **M4 — v19 for users** (2027-04-16) |

Notes on the schedule:

- **Critical path:** P2 → P3 (smgr group) → N6 → N8 → N9 → M3. Most of the risk sits in N6 and N9 (postgres-fork §4.4 risk 1).
- **Buffer:** add 4 weeks for AIO/smgr uncertainty, giving a worst case of M4 ≈ 2027-05-14. That is still inside the 3–5 month estimate in postgres-fork §4.3.
- **Fallback for M3:** if N9 slips, M3 may ship with `io_method=sync`, provided the Q4 regression stays within 15 %. AIO then continues after M3 as a performance release.
- **Second minor:** 19.2 (≈ 2027-05-13) is the first minor merged after M4 and follows the normal §3.4 flow.
- **Pigeon:** Phase 0–1b develops against v17 the whole time. The switch to v19 is I2/I3, after M3.

## 5. Milestone Definitions of Done

| Milestone | Definition of done |
| :--- | :--- |
| M1 | `REL_19_0_neon` tagged. `make world -Werror` and `check-world` pass (with documented expected diffs). `PATCHES.md` is complete. `neon` runs v17-only in CI |
| M2 | `neon` builds v17 and v19. Core `test_runner` suites are green on v19 with `io_method=sync`. Q2 shows zero diffs on v19. The N4 WAL review is signed off. 19.1 is merged |
| M3 | The v19 compute image ships the Tier-1 and Phase 3 extensions. The remote extension bundles are published. NeonVM autoscaling works on v19. Q3 is green and Q4 meets its threshold |
| M4 | v19 is the default. Pigeon accepts only `pg_version = 19`; v17 stays in `neon` and its CI as an internal verification baseline. The Phase 1b end-to-end suite passes on v19. The roadmap workstream exit criteria are met |

## 6. Risks & Contingencies

Risks specific to execution (the technical risks are in postgres-fork §4.4):

| Risk | Signal | Contingency |
| :--- | :--- | :--- |
| P3 smgr/AIO conflicts larger than estimated | The smgr group is still open at W5 | Move E2 to pair on N6 early. Take the M3 `io_method=sync` fallback |
| An undetected WAL change corrupts pages | Q2 shows a non-zero diff | Block the milestone. Bisect by record type. Add a decoder unit test for each fix |
| CI capacity or cost | PR CI > 60 min | Run the full `test_runner` nightly instead of per PR. Keep per-PR to build + unit + regress |
| An upstream extension changes pgrx (0.19 → 0.20) | A pin no longer builds | Keep a separate pgrx stage per extension. Pin the commit, never a branch |
| Not enough PG-internals expertise | Review latency on P/N4/N6 > 3 days | Bring in an external PostgreSQL contractor for review only. Never skip the two-person N4 sign-off |

## 7. Immediate Next Actions

1. **P1**: ~~fetch upstream `REL_19_STABLE`~~ done on 2026-12-07 (about 66 MB incremental). `REL_19_STABLE_neon` exists locally at `REL_19_0`. Remaining: push the branch to `caredai/neon-postgres` and protect it.
   - **P2** done on 2026-12-07: the ledger is `PATCHES.md` on `REL_19_STABLE_neon`. Of the 103 commits: 72 port, 15 squash, 15 drop, 1 defer (70 / 15 / 17 / 1 after the group C port dropped two).
   - **P3** done on 2026-12-07: groups A–G are merged into `REL_19_STABLE_neon`. The ledger has no `todo` rows left: 85 ported, 17 dropped, 1 deferred.
     - Groups A (infra) and B (smgr) are ported and merged. They build with `-Werror`, and `make check` passes 243/243 with the Neon patches inactive (no `neon` extension loaded).
     - `a6f2a366616` (nbtree/hash index-scan prefetch) is deferred until after M1. It is a performance feature, and PG 19 rewrote `nbtsearch.c`. Ported for N9 on 2026-12-08 (see below).
     - `81d4dd1ea1f` moved to group D, because it needs `am_wal_redo_postgres`.
     - The PG 18 catch-all `3750bd51f7a` was split: its smgr part is ported, and its WAL-redo part goes with group D.
     - Two Neon defects were fixed while porting: an off-by-one in `GetBufferDescriptor` in `log_newpage_range`, and `BufferUsageAdd` dropping `temp_blk_*_time`.
     - Group C (WAL format) needed design work first; checked on 2026-12-07 against `REL_19_0`.
       - In PG 19, heap INSERT, MULTI_INSERT, DELETE, UPDATE, and LOCK records register the visibility-map page as a block reference (`HEAP_*_BLKREF_VM` in `heapam_xlog.h`). DELETE also gains `XLH_DELETE_NO_LOGICAL`.
       - Neon's `t_cid` records (`554334aa3e7`, `RM_NEON_ID`) must be redesigned to mirror that layout.
       - The pageserver's `libs/wal_decoder`, which today synthesizes VM updates from the `*_ALL_VISIBLE_CLEARED` flags, must take the block reference for v19 and must not apply the change twice.
       - Design C and N4 together before porting. **Done on 2026-12-07**: [pg19-wal-format](pg19-wal-format.md) is the N4 review note and the group C design. It chooses hybrid VM routing, rewrites `554334aa3e7`, re-applies `89dd2766e15` in `log_heap_prune_and_freeze`, runs v19 with `--no-data-checksums`, and drops `beb7b53c59b`. It also lists the 64-bit multixact offsets, the 16-byte `xl_xact_stats_item`, and the renumbered XLP flags. **Signed off on 2026-12-07** by two reviewers, at pigeon `ca50b3f`, after two review rounds (pg19-wal-format §9). The `../neon` work list (pg19-wal-format §6) is open.
     - Group C ported and merged on 2026-12-07 (`wal/v19`, merge `69b0783bcd3`, ledger `29714321cbb`). It builds with `-Werror`, and `make check` passes 243/243. A smoke run with `pg_waldump` decodes `RM_NEON_ID` (134) INSERT, DELETE, UPDATE, LOCK, and MULTI_INSERT records, and the all-zero-page FPIs, without errors. Recovery of that WAL needs `neon_rmgr`, as on v17, so it is tested with N5.
       - 9 commits ported. `554334aa3e7` was reworked for the PG 19 VM block references, and `89dd2766e15` was re-applied in `log_heap_prune_and_freeze()` and its redo.
       - Dropped: `78d4f7bde7b`, a backport of upstream `85e0ff62b68`, which is already in `REL_19_0`; and `beb7b53c59b`.
       - Moved: the `xlogreader.c` null-page hole check of `85c677f72e2` (group D) now goes with `e43d163e3a4`, because the stock reader rejects the all-zero-page FPIs without it.
       - Design correction: MULTI_INSERT with `XLH_INSERT_ALL_FROZEN_SET` (COPY FREEZE) uses the VM block reference to set bits, not to clear them, so it goes through generic walredo ([pg19-wal-format](pg19-wal-format.md) §4.3).
     - Group D (startup/redo) ported and merged on 2026-12-07 (`startup/v19`, merge `f8b97ac0ab7`, ledger `756e56dc88f`). It builds with `-Werror`, and `make check` passes 243/243. `initdb --sysid` sets the system identifier, and `postgres --wal-redo` dispatches to `neon_walredo`; the wal-redo process itself is tested with N5/N6.
       - 12 commits ported and 4 fixups squashed. `81d4dd1ea1f` was re-applied by intent: every local-buffer decision on the PG 19 read path also takes `am_wal_redo_postgres`. The WAL-redo half of `3750bd51f7a` is ported, so that commit is complete.
       - The VM guards that `3750bd51f7a` added to heap redo are not carried. PG 19 reads the VM page through block references, which `redo_read_buffer_filter` already skips, and the guards would stop wal-redo from setting VM bits for PRUNE and COPY FREEZE records. Only the FSM updates are guarded. The init-fork guard moves to `XLogFlushBufferForRedoIfInit()`, which PG 19 uses for hash and sequence redo.
       - Moved: the `pg_waldump.c` part of `85c677f72e2` (`--ignore`, single-file mode, `-o`) goes to group G with `cf7506a0a89`, because PG 19 rewrote `pg_waldump` for tar archives. `a6533834676` is a fixup of `33aa70825be`, not of `85c677f72e2`.
       - Open for P4: `tablespace_1.out` follows PG 18 and must be regenerated against PG 19.
     - Group E (replication) ported and merged on 2026-12-07 (`repl/v19`, merge `123fac5c5da`, ledger `84cfe29e4bd`). It builds with `-Werror`, and `make check` passes 243/243. The walsender and walreceiver paths are exercised with safekeepers in N5/N6.
       - 15 ledger rows in 9 commits. The lag-tracker and backpressure GUCs moved to `guc_parameters.dat`, and the commit fits PG 19's rewritten `ProcessStandbyReplyMessage()`. `fc06a1b1349` and `da2327f3bec` are squashed into `f65daf0c359` (background worker as WAL sender).
       - The walreceiver password chain (`500b89213e1`, `cc08987e6ef`, `6b9dc831e96`, `32149dda85e`, `5b3a00f93d2`) is ported in one commit as its REL_18_STABLE_neon end state, `GetWalRcvPassword_hook`. The intermediate environment variable and `neon_storage_token` GUC were removed again upstream; the GUC now lives in the neon extension.
       - `336121278e0` keeps Neon's write-LSN comparison in `WalSndWaitForWal()`, where PG 19 uses flush-or-write.
     - Group F (extensions/roles) ported and merged on 2026-12-07 (`ext/v19`, merge `27cb62dc40e`, ledger `09986c08869`). It builds with `-Werror`, and `make check` passes 243/243. A smoke run shows that `pg_dump --no-event-triggers` leaves out event triggers and their functions. The pg_dump TAP tests need a build with `--enable-tap-tests`, so they run with P4.
       - 11 ledger rows in 10 commits; `f911638a094` is squashed into `902cc694fa2`. Every file except `publicationcmds.c` now matches the REL_18_STABLE_neon end state.
       - `422cc0d090a`: PG 19 checks FOR ALL TABLES and the new FOR ALL SEQUENCES together in `CreatePublication()`, and the privileged role passes the combined check. ALTER PUBLICATION stays superuser-only, as on REL_18_STABLE_neon.
       - `2faae8ab330`: the `pg_signal_backend_hook` type is declared `(void)`, because PG 19 builds with `-Wstrict-prototypes`.
     - Group G (tools) ported and merged on 2026-12-07 (`tools/v19`, merge `590ee6c6ac9`, ledger `8958851759c`). It builds with `-Werror`, and `make check` passes 243/243.
       - `d436a03bd95`, `2902d8873fc`, `cf7506a0a89`, and the `pg_waldump.c` part of `85c677f72e2` are ported as one commit (`5058ed423d6`) at their REL_18_STABLE_neon end state. These commits interleave in the same hunks, and PG 19 rewrote `pg_waldump` for tar archives: the segment size moved into `XLogDumpPrivate.segsize`, and `XLogFindNextRecord()` reports an error message. Single-file mode (`-N`) cannot be combined with a tar archive. A smoke run covers normal mode, `-N --ignore -o`, `--save-records` for one block, and `--load-records`, which decodes `RM_NEON_ID` records as `neon`.
       - pgbench: PG 19 took long-option id 18 for `--continue-on-error`, so `--percentile`, `--debug-latency-multiplier`, and `--init-batch-size` use 19, 20, and 21. Both warning fixups are squashed into `2a95a1a3784`. A smoke run covers `--init-batch-size`, `--percentile`, and `--continue-on-error`.
     - **P4** done on 2026-12-07 (`REL_19_STABLE_neon` at `5e8ee5bea6e`). `make check-world` runs in the build container with `--enable-tap-tests` and `IPC::Run` (AGENTS.md).
       - The core heap code logs `RM_NEON_ID` (134) records unconditionally, as on REL_17_STABLE_neon, so stock tests that replay or decode WAL fail without `neon_rmgr`. The suite therefore runs with `TEMP_CONFIG` setting `shared_preload_libraries = 'neon_rmgr'`, and `neon_rmgr.so` from the v19 `neon` build is copied into `tmp_install`. The upstream tests are not changed.
       - Defects found and fixed (`bringup/v19`, merges `000bff8938c` and `e069a4fa489`): a shutdown restartpoint skipped `CheckPointBuffers()` and the replication state, so a standby lost redone pages on restart (`a13bc51142d`; inherited from Neon `85c677f72e2`, also on v17); the `pg_dump` test's `no_event_triggers` run lacked `--statistics` (`3d45b4c1dc6`); `smgrregister()` returned the old ID when the contents differed (`89ee13e4f5b`); and the WAL redo process scanned `pg_notify` (`8c8730ae63c`).
       - Expected differences, 10 tests in 7 suites:
         - Tests that set `shared_preload_libraries` themselves, so `neon_rmgr` is not loaded: recovery `013_crash_restart` and `027_stream_regress`, and `test_custom_rmgrs` (it also reads `pg_walinspect` output across neon records).
         - Neon heap records instead of `Heap`: `pg_walinspect` (`pg_walinspect.out`).
         - Sequences log every value (`SEQ_LOG_VALS = 0`): recovery `001_stream_rep` tests 4–5.
         - Slot and snapshot files written as `neon-file:` logical messages: `pg_upgrade` `003_logical_slots` (slots never "caught up") and recovery `038_save_logical_slots_shutdown`.
         - Neon log lines and GUCs: `initdb` test 29 (`Continue writing WAL at` on stderr) and `test_misc` `003_check_guc` (`max_replication_*_lag`, `neon_test_evict` missing from `postgresql.conf.sample`).
         - `test_decoding` `oldest_xmin`: after `VACUUM pg_attribute`, decoding sees the wrong row version. REL_17_STABLE_neon fails it too (wrong tuple instead of an error). **Fixed on 2026-12-08** in `../neon` `6df839de5`: `neon_rm_decode()` returned early in fast-forward mode, so for `RM_NEON_ID` heap records `pg_replication_slot_advance()` never built the base snapshot whose xmin bounds the slot's candidate `catalog_xmin` (upstream fixed `heap_decode()` in `aaf9e95e876`). The slot's `catalog_xmin` moved past rows a running transaction still needed, and VACUUM removed them. With the fix, `test_decoding` passes on v19 with `neon_rmgr` loaded (21/21 regress, 16/16 isolation).
       - `tablespace` passes in `make check`; `tablespace_1.out` (Neon's variant) is checked when N8 runs `pg_regress` against a Neon compute.
2. **N1** done on 2026-12-07 on the `trim/v17-only` branch of `neon` (7 commits on `fa504217c`, head `7c57ffd25`; not merged or pushed). Verified in the local build container (AGENTS.md):
   - The Rust workspace, build, images, CI matrices, and `test_runner` support PG 17 only.
   - `make` builds. `cargo nextest` passes 863/863, excluding `test_real_gcs`, which needs a real GCS bucket.
   - The `test_runner/regress` failures on v17 were triaged one by one. All failures not caused by the workstation pass on rerun. The one left is environmental and was not rerun: when the disk holding the pageserver is more than 80% full, the pageserver's disk-usage eviction logs a warning, which the tests treat as an error.
   - Fixtures regenerated on PG 17: the walredo short records and page, the walingest pgbench WAL segment with its `initdb.tar.zst`, and the serialized `pg_version` in metadata and `index_part.json` test data.
   - Two tests changed beyond the version bump. `test_historic_storage_formats` is skipped: its datasets are in Neon's S3 bucket, which returns 403, and Pigeon has no pre-fork data to stay compatible with. `test_stderr` used to rely on PG 16 crashing on PG 14 records; it now corrupts `xl_rmid` to force the failure.
   - Kept on purpose: the `#if PG_MAJORVERSION_NUM` guards in the `pgxn/` C code, which mark where the v19 port must look, and the benchmark workflows that target Neon's cloud (still v16; Q1 disables them).
   - Regression runs need the release binaries built with `--features testing`. CI also enables `rest_broker`, which does not build from the public repo (it needs the closed-source `subzero_core`).
   - **N2** done on 2026-12-07 (`scaffold/v19`, `8a22e7296`, on `trim/v17-only`; not merged or pushed). The `vendor/postgres-v19` submodule tracks `REL_19_STABLE_neon` at `35eb5ff259f`, and `make` builds v19 and v17. The `.gitmodules` URLs point to `../neon-postgres.git`, our fork's name. walproposer-lib still builds against v17 (`WALPROPOSER_PG_VERSION`), until it is checked on v19.
   - **N3** done on 2026-12-07 (`scaffold/v19`, `4dedda7c0`). `postgres_ffi` generates v19 bindings and constants, including the 64-bit multixact offsets and the renumbered XLP flags (pg19-wal-format §3). The pageserver and `wal_decoder` compile for v19, with v19 heap records going to generic walredo until the N4 hybrid VM routing lands; the decoder does not synthesize `ClearVmBits` for v19, because PG 19 carries the VM page as a block reference. `cargo nextest` passes for the workspace, and the three v19 `wal_craft` tests pass since N5.
   - **N5** done on 2026-12-07 (`compat/v19`, `3e256af30`, on `scaffold/v19`). All of `pgxn/*` builds on v17 and v19 with `-Werror`, with no unresolved symbols in the v19 libraries. A v19 cluster with `shared_preload_libraries = 'neon,neon_rmgr'` and no pageserver starts, and `CREATE EXTENSION neon` works.
     - The v19 core carries Neon's PG 18 smgr API: `smgrregister()` with `smgr_owns`, hooks for unlogged builds and SLRU download, no block-level lwlsn hooks, and no `LastWrittenLsnLock` in core. The public `pgxn` never implemented that API, so N5 adapted the neon and walredo smgrs to it, and the SLRU download hook now writes the segment file itself.
     - `neon_rmgr_decode.c` had no v19 branch, so `neon_rmgr` could not have loaded. The v17 decoder now covers v19 too, with the PG 19 `decode.c` changes (`XLH_DELETE_NO_LOGICAL`, updates without a new tuple).
     - Left for N6 at the time: the PG 19 buffer manager reads through AIO (`smgr_startreadv`), and the walredo shared-memory setup needed a core change (skip the `pg_notify` scan in `AsyncShmemInit()` for wal-redo). Both are done; see N6.
   - **N6** done on 2026-12-07 (`../neon` `c718cf8f2` and `35baf740c`; `../neon-postgres` `b95e25eb10f`, merged at `7d4b881c3f1`; nothing pushed). Acceptance met: under `neon_local`, a v19 tenant and endpoint start, `pgbench -i -s 10` and a 30-second run with 4 clients finish with no failed transactions, and after an endpoint restart with the LFC off the totals are consistent, read back from the pageserver. The pageserver log has no errors. The same run on v17 still passes.
     - Reads: the new core function `pgaio_io_complete_readv()` completes an AIO handle whose data the smgr has already filled in (fd -1, synchronous). `neon_startreadv()` and `inmem_startreadv()` read through `neon_readv()` (LFC, prefetch ring, pageserver), then complete the handle and register md's READV callback, which turns bytes into blocks. Limitation: the core holds interrupts during `smgrstartreadv()`, so a cancel does not interrupt a wait on the pageserver. Real asynchronous prefetch comes later.
     - Walredo on v19: reset the inmem smgr without `smgrinit()` (which registers an `on_proc_exit` callback per call), and call `pgaio_init_backend()` and `InitLockManagerAccess()`.
     - Also fixed: `compute_ctl` recognizes PostgreSQL 19; `initdb` runs with `--no-data-checksums` for v19 (pg19-wal-format §6); the walproposer wrote the Databricks corruption counter through a null pointer outside lakebase mode (inherited, also on v17).
     - N4 progress made on the way (`455eb7927`): `postgres_ffi::PgControl` decodes `pg_control` by `pg_control_version`, and the pageserver import paths, `pagectl`, and the layer dump use it, so v19 timeline creation no longer decodes with the v17 layout. The rest of the pg19-wal-format §6 list (hybrid VM routing, 64-bit multixact offsets in `walingest`) is open.
   - **N4** done on `../neon` `wal/v19` (`42da8f53a` … `d57f76d93`, 2026-12-07, nothing pushed). The review note [pg19-wal-format](pg19-wal-format.md) was signed off by two reviewers on 2026-12-07 (§9, `4a02e6d`), and the §6 work list is implemented:
     - 64-bit multixact offsets end to end. The decoder reads the v19 create and truncate records. `walingest` writes new `NeonWalRecord` variants (`MultixactOffsetCreateV2`, `MultixactMembersCreateV2`) with 8-byte offsets, one record per offsets page. Truncation drops members segments below `oldestOffset` and offsets segments below `oldestMulti`. Basebackup names members segments with 15 hex digits.
     - `XlXactParsedRecord::decode` takes `pg_version`, because `xl_xact_stats_item` is 16 bytes on v19. With 12 bytes, a commit that drops stats made the safekeeper's WAL sender panic: with the interpreted protocol, the safekeeper decodes WAL for the pageserver, so a decoder bug stops ingest for the whole timeline.
     - Verified under `neon_local` on v19: `pgbench` with `SELECT ... FOR SHARE` (24 clients) created 55k multixacts across offsets and members segment boundaries; `VACUUM FREEZE` (template0 included) truncated segment 0, and the pageserver's basebackup then carried only the remaining segments; data read back after each endpoint restart. The same run on v17 passes.
     - `--no-data-checksums` for v19 in `wal_craft` and the Python fixtures (`VanillaPostgres`, `ProposerPostgres`; `96cb26b81`).
     - `XLOG_LOGICAL_DECODING_STATUS_CHANGE` and the v19 checkpoint's `logicalDecodingEnabled` flow into the pageserver's `pg_control`, and `PARAMETER_CHANGE` / `END_OF_RECOVERY` update `wal_level` on every version (`65a308800`). Before this, a v19 compute started from a basebackup with logical decoding off, although Neon runs `wal_level=logical`.
     - `neon_rmgr` v19 redo (`86103e8f7`). The v19 port of `neon_rmgr.c` still cleared the VM the v17 way and ignored the VM block references (pg19-wal-format §5.1): a COPY FREEZE lost its VM bits, and later inserts did not clear them. The main timeline hid the bug, because the compute writes VM page images on eviction and shutdown; endpoints on branches taken at intermediate LSNs showed it. The fix copies PG 19's `heap_xlog_vm_clear` order, the UPDATE `VM_NEW` / `VM_OLD` handling, `pd_prune_xid` maintenance, and the COPY FREEZE VM set.
     - Hybrid VM routing (pg19-wal-format §4.3; `fc1f2da75`), with the new `ClearVisibilityMapFlagsV2` record and its LSN rule. v19 `xl_heap_prune` needs no decoder change (pg19-wal-format §4.3).
     - Verified under `neon_local` on v19 and v17: a script captures the VM digest and LSN after each of seven steps (initial freeze, UPDATE, DELETE, `FOR UPDATE`, COPY FREEZE, INSERT after a checkpoint, cross-page UPDATE), branches at each LSN, and compares the branch's VM and `pg_check_visible()`. All seven match on both versions; without the `neon_rmgr` fix, COPY FREEZE and the insert after a checkpoint mismatch on v19. Neon's `test_vm_bits.py` passes on v17.
     - v19 fixtures (`7c3e6ae0f`, `d57f76d93`): `short_v19_redo` (walredo of two heap inserts matches the page PG 19 wrote, `pd_prune_xid` included) and `sk_wal_segment_from_pgbench_v19` (a pgbench WAL segment decoded and ingested).
     - The Q2 page comparison and `test_runner` on v19 (N8) are done; see below.
   - **N8** done on `../neon` `wal/v19` (`ded33d1ea` … `24397ffa6`, 2026-12-07, nothing pushed). `PgVersion.V19` is in the Python fixtures, and `DEFAULT_PG_VERSION=19` runs the suites on v19. The N8 core suites (`regress`, `test_branching`, `test_pitr`, `test_replica`, `test_logical_replication`) ran on v19 in the build container; 124 passed and 3 were skipped. The `test_pg_regress` group (`pg_regress`, isolation, `sql_regress` against a Neon compute) passes; the same group passes on v17. Defects found and fixed:
     - Zero-LSN PANIC in `pg_regress` (`box.sql`): with Neon's PG 18 smgr API, `FlushBuffer()` opened a permanent buffer as `RELPERSISTENCE_PERMANENT`, so another backend that evicted a page of an index being built without WAL (GiST, SP-GiST, GIN unlogged builds) took the pageserver path and found no LSN. `FlushBuffer()` passes persistence 0 again, as on v17, and `neon_writev()` checks for a local file (`../neon-postgres` `2ac419f48ab`, merged at `7f85bd79afc`; neon pin `daefa090f`).
     - `tablespace_1.out`, Neon's variant of the `tablespace` output, regenerated for PG 19 (`c054382467b`, merged at `73d7db5a794`; pin `bd066e4d9`).
     - With `rel_size_v2`, `drop_dbdir` deleted only the v1 relation directory, so a database created again with the same OIDs warned `relation ... already exists`. It now writes `RelDirExists::Removed` tombstones for the v2 entries (`e150b414e`). The bug is inherited from Neon.
     - VM bits the pageserver never cleared (`ea90ba87f`): PG 19 registers the VM page only when the compute's copy changed, and the compute's copy can differ from the pageserver's, so about one `test_pg_regress` run in four warned `page is not marked all-visible but visibility map bit is set`. The decoder now clears flagged bits that no VM block reference covers ([pg19-wal-format](pg19-wal-format.md) §4.3 item 4, amended). After the fix, three loops of the four `test_pg_regress` variants passed 12/12 with no such warning.
     - Two tests adjusted for PG 19 behavior. `test_subscriber_synchronous_commit` hung, because PG 19 on-access pruning dirties FSM and VM pages during a `SELECT`, and their eviction FPIs were written while the safekeepers were down; the subscriber now keeps its pages in `shared_buffers` (`ded33d1ea`). `too_many_known_xids` sets `autovacuum_worker_slots=1` on the replica, because PG 18 added those slots to `MaxBackends` (`676377f0e`).
     - Skip markers: the ~31 counted before N1 were all for v14–v16 and went away with them. The only version marker left is `test_endpoint_crash` (sanitizer build, v17 only), which does not concern v19.
     - Compatibility snapshots: `test_create_snapshot` makes v19 and v17 snapshots, and `test_backward_compatibility` and `test_forward_compatibility` pass on both. The dump comparison now ignores pg_dump's `\restrict`/`\unrestrict` lines, whose key is random (`24397ffa6`). Run right after the snapshot is made, the backward test fails its check for the ingest-lag warning, because the snapshot's WAL is not yet older than `wait_lsn_timeout` (60 s); that is expected. No published v19 snapshot exists yet, so CI has nothing to compare against until our CI publishes one (Q1).
     - The full `test_runner` run is Q3.
   - **N7** done on `../neon` `wal/v19` (`5ec9bd806`, 2026-12-07, nothing pushed). `compute_ctl` already parsed `19` (N6), and its migrations compare `server_version_num` with `>=`, so they apply to v19 unchanged. The compute test group (`test_compute_*`, `test_extensions`, `test_download_extensions`, `test_neon_superuser`, `test_role_grants`, and others) passes on v19 (37 passed, 9 skipped, with the sql_exporter fix below).
     - Fixed: the sql_exporter jsonnet accepted versions 14–17 only, so the metrics collectors could not be rendered for v19. It now accepts 17 and 19, and every collector query runs on v19.
     - `pg_plan_advice` (new in PG 19) is installed into the local `pg_install`, and `test_pg_plan_advice` checks that `compute_ctl` starts a v19 compute with `shared_preload_libraries='neon,pg_plan_advice'`, that `EXPLAIN (PLAN_ADVICE)` works, and that `pg_plan_advice.advice` changes the plan.
     - Not in `neon`: `compute_ctl` writes the GUCs it gets in the ComputeSpec (`cluster.settings`) and adds only Neon storage settings. The PG 19 settings (`shared_preload_libraries` with `pg_plan_advice`, the `max_connections` and `shared_buffers` formulas) are therefore the job of Pigeon's ComputeSpec builder, written with the control plane. Pigeon sets `io_method=sync` (`libs/computeplan`, 2026-12-08): only in that mode do PG 19 read streams issue `smgrprefetch` advice, which the neon smgr turns into pipelined pageserver requests. Under the default `worker`, `neon_startreadv` reads synchronously in the issuing backend and read streams get no prefetch. N9 revisits this once `smgr_startreadv` is asynchronous.
   - **Q2** harness done on `../neon` `wal/v19` (`d11795a37`, 2026-12-07, nothing pushed): `test_runner/regress/test_wal_page_compare.py`. Zero diffs on v17 and on v19, four runs each, about 15,000 pages per run. It differs from the task text in two ways:
     - The pageserver side is its `fullbackup` at the end LSN, which reconstructs every relation page at once, instead of one `get_raw_page_at_lsn` call per page.
     - The plain side is a PostgreSQL of the same build with only `neon_rmgr` loaded. It starts from the pageserver's fullbackup at the start LSN, streams the WAL from a safekeeper, stops after the last record, and promotes. Promotion is used because its end-of-recovery checkpoint flushes every buffer; a standby's shutdown restartpoint on REL_17_STABLE_neon skips `CheckPointBuffers()` (fixed on v19 by `a13bc51142d`).
     - Compared: every relation page except the FSM (replay updates it only as a hint) and the main and VM forks of unlogged relations; `pd_checksum` is ignored. The workload covers pgbench, updates and deletes on frozen pages, on-access pruning, COPY FREEZE, multixacts, every index AM, TOAST, subtransactions, two-phase commit, rewrites, truncation, unlogged tables, and CREATE DATABASE with both strategies. Running it nightly needs Q1; running `pg_regress` as the workload is a possible extension.
   - **Q3** done on `../neon` `wal/v19` (2026-12-07, nothing pushed): `test_runner/regress` on v19 with binaries built with `--features testing`, `-n6`, about 36 minutes. The first run had 11 failures and 3 errors. After the fixes below, the last full run had 724 passed, 100 skipped, 1 xfailed, and 3 failed plus 1 error, all of them flakes, not regressions: `test_auth_errors` (the container's DNS lookup of `proxy.local.neon.build` failed), and `test_change_pageserver[True]` and `test_storage_controller_leadership_transfer_during_split` (the storage_controller consistency check ran while a reconcile was in progress). All three passed twice in a row on their own, and the full run before the last fix had passed them. The fixes:
     - Query cancel, `statement_timeout` and terminate were ignored while a backend waited on the pageserver, because PG 18+ `smgr.c` holds interrupts around every smgr call. `neon_check_for_interrupts()` now processes cancel and die in those waits (`63cd9b5a5`). Reviewed on 2026-12-08 and narrowed in `3ef8956d5`: `63cd9b5a5` overrode every interrupt hold, including a buffer content lock (PG 19 `BufferLockAcquire()` holds interrupts) and `CommitTransaction()`'s hold after the commit record, where an ERROR becomes a PANIC. It now overrides only smgr.c's own hold (holdoff count exactly 1), so any other hold stays in force, as on PG 17. `test_cancellations` also prewarms catalog VM and FSM forks, since PG 19 on-access pruning reads them during planning (`1b3116aa7`).
     - The last-written-LSN cache raised "out of shared memory" once full: PG 19 shared hash tables preallocate every element and cannot grow, and the cache inserts before it evicts. It now allocates one extra entry (`cc0c01d87`). This bug would hit production.
     - PG 19 output changes: `restore_from_wal*.sh` read the zero-padded LSNs and the 122-byte checkpoint record (`8e652dd19`); the multixact wraparound test follows the 64-bit `MultiXactOffset`, which no longer wraps at 2^32 (`a45406930`).
     - `test_lfc_prefetch` is xfail on v19, because index-scan prefetch (`a6f2a366616`) is deferred to N9 (`f5623dd69`). The xfail was removed when N9 ported it (`9df141174`).
     - The `emergency_relocate` failures came from a partial rebuild without the `testing` feature; a full rebuild fixed them.
     - Evicted FSM and VM pages could be read back stale (`107476f25`). On eviction the neon extension WAL-logs these pages, but the multi-page path stamped the page and its last-written LSN with the *start* of the image record and did not flush it, so a later read could be served the version from before the image. On v19 a level-1 FSM page lost VACUUM's update; `fsm_search` then cleared the root entry, and `test_nbtree_pagesplit_cycleid` failed every run because the deleted index page was never reused. Whether it showed depended on buffer eviction order, which shifted with OID allocation. The path now uses the end of the record and flushes it, like the single-page path. The bug dates from Neon's PG 17 port, so v17 has it too. On 2026-12-08, with this fix and the `ea90ba87f` fallback switched off, `test_pg_regress` passed 12 of 12 runs (4 variants × 3) without the VM warning, so this was also the root cause of that warning. `ea90ba87f` stays as a safety net: clearing a VM bit is always safe.
   - **N9** in progress (2026-12-08). Neon's nbtree index-scan prefetch `a6f2a366616` is ported (`../neon-postgres` `b874d46138a`, merged at `19cba3ee753`, ledger `7be764e0cc1`; neon pin `9df141174`). The hash-vacuum part is dropped, because PG 19 `hashbulkdelete()` reads bucket pages through a read stream; the GUCs `enable_indexscan_prefetch` and `enable_indexonlyscan_prefetch` moved to `guc_parameters.dat`; `_bt_first()` asks `_bt_search()` for the descent stack only for an index-only scan with prefetch. `make check` passes 243/243, and on v19 `test_lfc_prefetch` (xfail removed), `test_prefetch_buffer_resize`, the `test_pg_regress` group and `test_cancellations` pass (19/19). A cold-read measurement on v19 (2026-12-08; 1.5M-row table, `shared_buffers=16MB`, LFC off, local pageserver) showed that the index-scan prefetch works under both `io_method` values (about 122k prefetch hits for 144k heap reads), while a bitmap heap scan got 0 prefetch hits under `worker` and was about 20 % slower than under `sync`; Pigeon therefore runs v19 computes with `io_method=sync`. Still open for N9: a real asynchronous `smgr_startreadv` on the communicator, `io_method=worker`, and LFC/prefetch tuning against the Q4 benchmarks.
     - Design note for the asynchronous `smgr_startreadv` (2026-12-08, not started). `neon_startreadv` today reads in the issuing backend and completes the handle with `pgaio_io_complete_readv()` (`PGAIO_HF_SYNCHRONOUS`). An I/O worker cannot do the read for it, because the pageserver connections and the prefetch ring belong to the backend. The smallest asynchronous design keeps the work in the owner: `neon_startreadv` only registers the blocks in the prefetch ring (`communicator_prefetch_register_bufferv`), which sends the getpage requests, and stages the handle with a new core flag that makes the owner complete it in `pgaio_io_wait()` by calling back into the smgr, which receives the pages from the ring. Core work: the flag, a wait-time callback, and receiving the pages outside `pgaio_io_perform_synchronously()`'s critical section, because a pageserver error there would become a PANIC. Neon work: the callback, and an error path for a handle whose request failed. The other direction is upstream Neon's communicator process (`pgxn/neon/communicator`), which today only serves metrics. Until one of these lands, `io_method=sync` gives the same pipelining through read-stream advice, so N9's remaining work is a performance item, not a blocker for M3.
3. **X4**: create `pg19` branches in `pg_graphql` and `pg_jsonschema` and apply PRs #667 and #111.
4. **Q1**: disable the `neon` workflows that need self-hosted runners or Neon secrets before the first push, so nothing queues forever. Done on 2026-12-08 on `wal/v19` (`aed7f9b91`): 28 workflows lose their push, pull_request, pull_request_target, schedule and merge_group triggers and keep `workflow_dispatch`/`workflow_call`; `actionlint`, `cleanup-caches-by-a-branch` and `regenerate-pg-setting` run on GitHub-hosted runners and keep theirs. Branches without this commit (`main`, and the earlier topic branches) still carry the triggers, so pushing them needs Actions disabled for the repository first. ~~Set up the local regression container~~ done on 2026-12-07: Neon's `build-tools` image, build output in a Docker volume, and commands in AGENTS.md. Revisit the self-hosted server at M3.
