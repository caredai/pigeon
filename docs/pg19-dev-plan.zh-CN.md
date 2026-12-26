# PG 19 数据面开发计划

> [English](pg19-dev-plan.md) | **简体中文**

> 相关文档：[PostgreSQL 内核分支与修改工作流](postgres-fork.zh-CN.md) · [实施路线图](roadmap.zh-CN.md) · [架构蓝图](architecture.zh-CN.md)

本文把 PG 19 移植拆成可执行的任务，为每个任务指定所属仓库、先后顺序、负责角色和验收标准。其余内容由另外两份文档负责：

- [postgres-fork](postgres-fork.zh-CN.md) 讲**为什么做、做什么**：Neon 补丁清单、修改工作流、可行性评估和扩展就绪度。
- [路线图](roadmap.zh-CN.md) 说明这项工作和 Pigeon 控制面的关系，也就是其中的"并行工作流 — PG 19 内核移植"。

如有重叠，以这两份文档为准。

## 1. 范围与仓库

以下为 2026-12-07 的状态。所有仓库都应作为同级检出放在 `pigeon` 的上一层目录中（见 [AGENTS.md](../AGENTS.zh-CN.md)）。

| 仓库 | Origin / 上游 | 角色 | 当前状态 | 工作分支 |
| :--- | :--- | :--- | :--- | :--- |
| `neon-postgres` | `caredai/neon-postgres` ← `neondatabase/postgres` + postgresql.org | 带 Neon 补丁的 PostgreSQL 内核 | `main` 只列出活跃分支。我们的主线是 `REL_19_STABLE_neon`（基于 `REL_19_0`，`5c839a2a08b`，台账各组均已合入），已于 2026-12-08 连同 tag `REL_19_0_neon` 推送；它的 `check-world` CI 跑在免费 runner 上。`REL_17_STABLE_neon` 是 v17 基线。已添加 `upstream-pg` 和 `neon-upstream` 两个 remote | `REL_19_STABLE_neon` |
| `neon` | `caredai/neon` ← `neondatabase/neon`（冻结在 `fa504217c`） | pageserver、safekeeper、proxy、`compute_ctl`、`pgxn/*`、Compute 镜像 | `main` 是我们的主线（2026-12-08）：N1–N10、X 和 Q 的工作都在上面，只构建 v17 和 v19，`pigeon-ci` workflow 跑在免费 runner 上。上游 `neondatabase/neon` 已不再更新。子模块来自同级目录 `../neon-postgres` | `main`（专题分支命名为 `<topic>/v19`） |
| `neon-autoscaling` | `caredai/neon-autoscaling` ← `neondatabase/autoscaling` | NeonVM、autoscaler-agent、调度器插件 | `main` 在 `a4bce09e`（2025-09-23）；上游有更新的提交（2025-12-16） | `main` |
| `pg_graphql` | `caredai/pg_graphql` ← `supabase/pg_graphql` | GraphQL 扩展 | `master` 同上游 v1.6.3，最多支持 PG 18；PG 19 支持在上游 PR #667 中，尚未合并 | `pg19` |
| `pg_jsonschema` | `caredai/pg_jsonschema` ← `supabase/pg_jsonschema` | JSON Schema 扩展 | `master` 同上游，最多支持 PG 18；PG 19 支持在上游 PR #111 中，尚未合并 | `pg19` |
| `h3-pg` | `caredai/h3-pg` ← `postgis/h3-pg`（原 `zachasme/h3-pg`） | H3 地理索引 | `main`（`f8868e0`）的 CI 已经在测 PG 19（提交 `7b3f547`，2026-06-30）；最新发布版 v4.5.0 早于这次提交 | `main`（固定 commit） |
| `pigeon` | `caredai/pigeon` | 控制面与 `images/` 构建 | Phase 0–3 Go 控制面、Helm Charts（`deploy/helm/{pigeon,neon}`）、多架构 CI 流水线（`pigeon-image.yml`、`images.yml`、`e2e.yml`）与 R2 远程扩展发布（截至 2026-12-22） | `main` |

**无需 fork 的扩展**在 `neon/compute/compute-node.Dockerfile` 中按版本固定（见 [postgres-fork §2.4](postgres-fork.zh-CN.md)）：`pg_session_jwt`、`anon`、`pg_tiktoken`、`pg_repack`、`timescaledb`、`pg_partman`。

## 2. 工作原则

- **v17 作为验证基线长期保留，M4 之后也不删除。** Pigeon Phase 0–1b 基于 v17 开发，所以移植期间 `neon` 必须始终能在 v17 上构建并通过测试。M4 之后 v17 仍保留在 `neon` 中（构建、CI、`test_runner`），作为内部参照：v19 出现问题时，在 v17 上运行同一场景，区分 v19 的回归与继承自 Neon 的行为。v17 不对外提供（2026-12-07 决定）。
- **先删再加。** **先**把 v14–v16 从 `neon` 里删掉（任务 N1）。这样就不必抓取三棵永远不会发布的 PG 源码树，之后的每份 diff、每个 CI 矩阵和每次测试也都会变小。
- **先正确，后性能。** v19 先用 `io_method=sync` 和同步的 smgr 读路径跑通。AIO 和预取放到单独阶段（N9），并且要在 WAL 逐页比对（Q2）这道安全网就位之后做。
- **保留来源。** 前移 Neon 的提交时用 `git cherry-pick -x`，保留原作者。我们自己的修改加 `[pigeon]` 前缀，并登记到台账（postgres-fork §3.3）。
- **小步提交，过闸门再合并。** 每个任务以一个或多个 PR 合入我们的 fork，每个 PR 都要通过 postgres-fork §3.5 中适用的闸门。
- **扩展补丁便于回归上游。** `pg_graphql`、`pg_jsonschema`、`h3-pg` 这几个 fork 的改动保持最小，上游一发版就可以丢掉。

## 3. 工作流与任务

任务编号：**P** = `neon-postgres`，**N** = `neon` 核心，**X** = Compute 镜像与扩展，**A** = `neon-autoscaling`，**I** = Pigeon 集成，**Q** = 测试、CI 与加固。工作量单位为人周。

### 3.1 P — `neon-postgres` 内核分支

| 编号 | 任务 | 依赖 | 工作量 | 验收 |
| :--- | :--- | :--- | :--- | :--- |
| P1 | 添加 `upstream-pg` 和 `neon-upstream` 两个 remote；抓取 `REL_19_STABLE` 和 `REL_19_0` tag；从 `REL_19_0` 建立 `REL_19_STABLE_neon`，并在 GitHub 上设为保护分支 | — | 0.5 | 分支已推送；`.gitmodules` 和 CI 指向它 |
| P2 | **补丁台账**：把 `REL_18_STABLE_neon` 自 `Stamp 18.2` 以来的 103 个非合并提交分组，包括构建/测试基础设施、smgr API 与 AIO 钩子、WAL 格式变更（`t_cid`、全零页）、启动与 `neon.signal`、SLRU 按需下载、walproposer/复制钩子、LFC/预取钩子，以及其他。在 `PATCHES.md` 中写明每个提交的分组、在 PG 19 上的状态和移除路径 | P1 | 1 | 所有提交都已分组，并经内核负责人评审 |
| P3 | **按组前移**，依赖顺序为：基础设施 → smgr/AIO 钩子 → WAL 格式 → 启动/SLRU → walproposer → 其余。每组一个 `<group>/v19` 专题分支 | P2 | 2–3 | 每组都能在 `-Werror` 下构建通过；台账已更新 |
| P4 | 原生回归：跑 `make check-world`，把 Neon 的预期差异（`fsync`、表空间等）记为预期输出 | P3 | 0.5–1 | 除有文档记录的预期差异外全部通过 |
| P5 | 打 tag `REL_19_0_neon`，并让 `neon` 的 `vendor/postgres-v19` 指向它 | P4 | — | **M1** |
| P6 | **小版本合并演练**：按 postgres-fork §3.4 的流程合并 19.1（预计 2027-02-11 左右发布） | P5 | 0.5 | 在发布后 7 天内完成合并并打 tag |

### 3.2 N — `neon` 核心适配

| 编号 | 任务 | 依赖 | 工作量 | 验收 |
| :--- | :--- | :--- | :--- | :--- |
| N1 | **裁剪到只剩 v17**：从以下位置删除 v14/v15/v16：`Makefile` 的 `POSTGRES_VERSIONS`、`.gitmodules`、`vendor/revisions.json`、`postgres_ffi` 版本宏、`pg_constants_v1[456].rs`、`walrecord.rs` / `decoder.rs` / `walingest.rs` 的对应分支、`compute-node.Dockerfile` 的 case、`compute/patches/*v1[456]*`、`test_runner` 的 `PgVersion` 枚举与 skip 标记，以及 CI 矩阵。把 `use postgres_ffi::v14::…` 改指向 v17；在 v17 上重新生成基于 v14 的 pageserver 测试夹具（`short_v14_redo.page` 等） | — | 1–2 | `make` 与 `cargo test` 通过；`test_runner` 回归在 v17 上通过 |
| N2 | **v19 脚手架**：添加 `vendor/postgres-v19` 子模块（指向我们的 `REL_19_STABLE_neon`），并设 `POSTGRES_VERSIONS = v19 v17`。让 `walproposer-lib`、`neon-pgindent` 和 `libs/walproposer/build.rs` 从变量读取版本，不再写死 v17。放宽 `PgVersionId`，使其接受 `190000..200000` | N1、P3（基础设施组） | 0.5–1 | v19 内核和 Rust workspace 能编译（C 扩展暂时可以失败） |
| N3 | **`postgres_ffi` v19**：添加 bindgen 目标、`pg_constants_v19.rs`、版本列表宏，以及 `XLOG_PAGE_MAGIC` / 控制文件校验 | N2 | 1 | `postgres_ffi` 的单元测试在 v19 上通过 |
| N4 | **WAL 格式审查（17 → 19）**（记录：[pg19-wal-format](pg19-wal-format.zh-CN.md)）：对比 `src/include/access/*_xlog.h`、`xlogrecord.h`、`rmgrlist.h`、`catalog/pg_control.h` 以及 `storage/` 下的 standby 与锁定义，写一份列出每处记录变更的审查说明。据此更新 `walrecord.rs`、`wal_decoder/decoder.rs`、pageserver 的 `walingest.rs`（`PG14..=PG17` 范围和 `>= PG17` 分支），以及处理数据目录布局变化的 `basebackup.rs` | N3 | 2–4 | 审查说明由两人签字确认；每种变更过的记录都有解码单元测试覆盖 |
| N5 | **`pgxn` 编译与兼容修复**：在 `neon_pgversioncompat.h` 中给 `INT64_HEX_FORMAT` 加条件保护；把 `neon_rmgr_decode.c` 的 `== 16`/`== 17` 改成经过审查的 `>=` 判断；逐一过一遍全部 123 处 `PG_VERSION_NUM` 条件 | N2 | 1 | `pgxn/*` 全部能在 v17 和 v19 上以 `-Werror` 构建通过 |
| N6 | **PG 19 上的同步 smgr**：使用 P3 提供的内核钩子，在 `io_method=sync`、不启用 AIO 的前提下，把 `pagestore_smgr.c` 适配到 PG 18+ 的 smgr 接口；同时适配 `neon_walredo` 的 `inmem_smgr.c`/`walredoproc.c` 和 `walproposer_pg.c` | N5、P3（smgr 组） | 3–5 | v19 Compute 能启动并从 pageserver 读页；`pgbench -i` 和一次短时压测成功 |
| N7 | **`compute_tools` 与 spec**：`extension_server.rs` 能解析 `"19"`；`compute_ctl` 输出 PG 19 的 GUC（`io_method`、预加载 `pg_plan_advice` 等）；PG 19 的 `max_connections` / `shared_buffers` 按 Neon 公式设置 | N2 | 0.5–1 | `compute_ctl` 能根据 Pigeon 的 ComputeSpec 拉起 v19 Compute |
| N8 | **`test_runner` 支持 v19**：添加 `PgVersion.V19`，让 `DEFAULT_PG_VERSION` 可配置，逐一处理约 31 处 skip 标记，并补充 v19 兼容性快照 | N1、N6 | 1–2 | 核心测试套件（`regress`、`test_branching`、`test_pitr`、`test_replica`、`test_logical_replication`）在 v19 上通过 → **M2** |
| N9 | **AIO 与预取**：在 communicator/预取路径上实现 `smgr_startreadv`，验证 `io_method=worker`，并重新调优 LFC 和预取 | N8、Q2 | 3–5 | Q4 基准不低于 v17，Q2 比对差异为零 |
| N10 | **v19 设为默认版本**：在 `neon` 中把 v19 设为默认（`DEFAULT_PG_VERSION`、Compute 镜像、`compute_ctl`）。v17 作为验证基线继续构建并在 CI 中测试，不删除 | M3 | 0.5 | **M4** |

### 3.3 X — Compute 镜像与扩展

| 编号 | 任务 | 依赖 | 工作量 | 验收 |
| :--- | :--- | :--- | :--- | :--- |
| X1 | **Dockerfile 的 v19 分支**：在 `compute-node.Dockerfile` 约 15 个 `case "${PG_VERSION}"` 中加入 v19；把 `contrib_pg17.patch`、`pg_stat_statements_pg17.patch`、`pg_hint_plan_v17.patch`、`pgaudit-parallel_workers-v17.patch`、`cloud_regress_pg17.patch` 移植到 v19；已弃用或被禁止的扩展不加 v19 分支，`pg_search` 和 `pg_duckdb` 暂缓（postgres-fork §2.4） | N5 | 1–1.5 | v19 镜像能在 arm64 上构建（工作站；amd64 由 CI 检查，不在工作站上靠模拟验收） |
| X2 | **一级扩展**：为 `pgvector`、`postgis`、`pg_cron`、`wal2json`、`pg_stat_statements`、`pgaudit`、`pg_hint_plan` 选定支持 PG 19 的版本，并更新各自的扩展补丁 | X1 | 1–2 | 在 v19 上 `CREATE EXTENSION` 和各扩展自带的测试都通过 |
| X3 | **Phase 3 所需扩展**：`pg_session_jwt` 固定到 `main` 的 `137bbd39fb`（pgrx 0.19.5）；`anon` 用 3.4.0 并 rebase `anon_v2.patch`，保留在 `neon.unstable_extensions` 中；`pg_tiktoken` 固定到 `main` 的 `99cb61d1f6`；`pg_repack` 固定到 `master` 的某个 commit，并 rebase `pg_repack.patch` | X1 | 1 | 同 X2；anon 的授权对 `neon.privileged_role_name` 生效 |
| X4 | **`pg_graphql` / `pg_jsonschema` fork**：在 `pg19` 分支上应用上游 PR #667 和 #111（pgrx 0.20.1），并加上针对我们 `REL_19_STABLE_neon` 的 CI。打 tag `v<上游版本>-caredai.N`。移植 `pg_graphql.patch`（测试期望）。上游发版后弃用 fork | —（CI 需要 P5） | 1 | `cargo pgrx test pg19` 通过；镜像使用该 tag |
| X5 | **`h3` / `h3_postgis`**：把我们的 `h3-pg` fork 固定到 `main` 上一个已测 PG 19 的 commit，并验证 v19 上的 PostGIS 能支撑 `h3_postgis` | X2（PostGIS） | 0.5 | 测试在 v19 上通过 |
| X6 | **等待上游的扩展**：`timescaledb` 在 2.33.0 发布后升级；在 v19 上跑 `pg_partman` v5.5.x 的回归 | X1 | 0.5 | 测试通过；否则在能力集中把该扩展标记为不可用 |
| X7 | **远程扩展包**：发布 `{base}/{BUILD_TAG}/{arch}/19/extensions/{ext}.tar.zst` 和 manifest，并通过 Pigeon 能力 API 暴露可用扩展集 **进展（2026-12-22）：** 已完成。`compute_ctl` 使用的路径是 `{base}/{BUILD_TAG}/{arch}/v19/extensions/{ext}.tar.zst`（`libs/compute_api/src/spec.rs`）。镜像 workflow 运行 `images/extension-repo/build.sh` 并将扩展包和 `ext_index.json` 上传至 R2 桶 `pigeon`，对外地址 `https://pigeon-assets.cared.dev/extensions`（amd64/arm64 均验证 HTTP 200）。Pigeon 读取索引（`--remote-ext-index-url`），作为 `remote_extensions` 下发给 v19 compute（两种 runtime 都会传 `--remote-ext-base-url`），并通过 `CapabilityService.GetCapabilities` 暴露远程扩展（`remote = true`，提交 `55615c1`）。扩展包只包含 `share/extension` 和 `lib`，所以 postgis 和 rdkit 的其他文件仍需在镜像中。 | X2–X6、I1 | 0.5–1 | `compute_ctl` 在 v19 上能按需下载扩展 |

### 3.4 A — `neon-autoscaling`

| 编号 | 任务 | 依赖 | 工作量 | 验收 |
| :--- | :--- | :--- | :--- | :--- |
| A1 | 把 `neondatabase/autoscaling` 截至最新提交（`a4bce09e`，2025-09-23）合并进 `caredai/neon-autoscaling` 的 `main` | — | 0.5 | kind/k3d e2e 通过 |
| A2 | 通过 `vm-builder` 在 NeonVM 下运行 v19 Compute 镜像；检查 VM spec 和 `compute_ctl` / `vm-monitor` 中对 PG 版本的假设（cgroup、LFC 大小） | X1、A1 | 0.5–1 | v19 负载下扩容、缩容都不断连 |
| A3 | Kubernetes 升级到 1.31 之后的版本（涉及调度器插件依赖的 `k8s.io/kubernetes` 和 cluster-autoscaler 补丁）。作为路线图的风险项单独跟踪，**不**在 PG 19 关键路径上 | — | 2–3 | 不属于 M1–M4 的范围；2026-12-08 已完成（1.37） |

### 3.5 I — Pigeon 集成

| 编号 | 任务 | 依赖 | 工作量 | 验收 |
| :--- | :--- | :--- | :--- | :--- |
| I1 | `images/` 流水线：从我们的 `neon` fork 构建 compute、pageserver、safekeeper、proxy 和 storage-controller 镜像，带 `BUILD_TAG`、多架构和 SBOM。先在 Phase 0 产出 v17 镜像，到 X1 时加入 v19 **进展（2026-12-08）：** Pigeon 的 `.github/workflows/images.yml` 从 `images/neon.env` 指定的 `caredai/neon` 提交构建 `neon`、`compute-node-v19` 和 `compute-node-v17`，在 amd64 和 arm64 免费 runner 上原生构建，附带 SBOM 和 provenance，发布为 `ghcr.io/caredai/<image>:<BUILD_TAG>`（提交的前 12 个字符）和 `latest`。 | N1 | 1 | 镜像已发布到我们的镜像仓库 |
| I2 | `pg_version` 准入：开发期只在内部开关打开时接受 `17`；到 M4 只接受 `19` **已完成（2026-12-08）：** `core.ValidatePgVersion` 接受 19；17 只在 `--allow-baseline-pg-version` 打开时接受；API 的 `pg_version` 只接受 17 和 19。 | M4 | 0.5 | API 校验与 Project 层级和架构文档 §5 一致 |
| I3 | 在 v19 上跑 Phase 1b 端到端测试套件 **进展（2026-12-08）：** compose 端到端测试（`apps/server/e2e`）已在工作站上以 v19 arm64 通过。Pigeon 的 `.github/workflows/e2e.yml` 用已发布的镜像在 amd64 上运行它，每次镜像构建后和每次推送时都会跑。 | M3、Phase 1b | 0.5–1 | 满足路线图工作流的退出条件 |

### 3.6 Q — 测试、CI 与加固

| 编号 | 任务 | 依赖 | 工作量 | 验收 |
| :--- | :--- | :--- | :--- | :--- |
| Q1 | **重建 CI**：`neon` 有 43 个 workflow，其中 18 个需要 Neon 自托管的 runner（`small`/`large`/`large-metal`/`large-arm64`），36 个用到 Neon 的 secrets 或 AWS。只保留构建、单测、回归和镜像相关的 workflow，其余禁用。**当前阶段（2026-12-07 决定）**：GitHub 托管的普通 runner（我们的公开仓库免费）负责构建和单测。所有需要大规格 runner 的任务**暂停**，包括 `neon` 全量回归、Compute 镜像构建和性能基准。这些任务在合并内核改动前，由开发者在本地工作站的 arm64 Linux 容器里手动运行。到 M3 时再评估：届时多架构镜像和可信的性能基准需要一台自建 x86 服务器（16–32 核、128 GB 内存、2 TB NVMe，一次性 runner，只在 `main` 或组织成员的 PR 上触发）。不使用付费的大规格托管 runner。构建另配 sccache 缓存 **进展（2026-12-08）：** `neon` 的 `main` 带有 `pigeon-ci`（`.github/workflows/pigeon-ci.yml`、`.github/scripts/pigeon-ci.sh`）：在 x64 和 arm64 免费 runner 上做 release 构建，在 x64 上跑单元测试，并在 x64 上分 4 组跑 v19 Python 回归（每晚也跑 v17），全部在 `build-tools` 镜像内执行。Neon 自带的 workflow 已去掉触发器。`neon-autoscaling` 的 `main` 跑 `lints`、`test` 和 `pigeon-e2e`；`neon-postgres` 在 `REL_19_STABLE_neon` 上跑 `check-world`。三个 fork 的主分支都归我们维护：上游已不再更新它们。 | — | 1–2 | `neon-postgres` 和 `neon` 的托管 CI 覆盖构建和单测；全量回归有一条写入文档的本地命令，在容器中运行 |
| Q2 | **WAL 逐页比对工具**：跑一段负载，然后用我们自己的 `neon-postgres` 构建、以本地存储（非 Neon 的 `md` smgr）实例重放同一段 WAL。对于每个关系页，与 pageserver 在同一 LSN 重建出的页（`neon_test_utils.get_raw_page_at_lsn`）逐页比对；非关系文件用现有的 `check_restored_datadir_content` 辅助函数比对。先在 v17 上建好，再在 v19 上每晚运行 | N1 | 1–2 | N6 开始前在 v17 上零差异；v19 零差异作为 M2/M3 的闸门 |
| Q3 | 在 v19 上跑完整的 `test_runner`：分支、PITR、只读副本、逻辑复制、walredo 和 safekeeper 故障切换 | N8 | 1–2 | 全部通过，作为 M3 闸门 |
| Q4 | 性能基准：pgbench、批量写入、冷启动 / 从零扩容延迟，在同一硬件上对比 v19 与 v17 | N8 | 1 | 回退不超过 5 %，作为 M3 闸门 |
| Q5 | 小版本合并演练，作为流程检验（与 P6 是同一项工作） | P5 | — | 满足退出条件 |

## 4. 里程碑与排期

排期假设从 W1（2026-12-14，周一）起投入 **3 名工程师**：

- **E1** 负责 PG 内核：P、N4、N6、N9。
- **E2** 负责 Rust、pageserver 和测试：N1–N3、N7、N8、Q2–Q4。
- **E3** 负责 Compute、扩展和基础设施：X、A、I、Q1、N5。

第 n 周从 2026-12-14 + 7(n−1) 开始。排期没有计入节假日。

| 周 | E1 | E2 | E3 | 里程碑 |
| :--- | :--- | :--- | :--- | :--- |
| W1–W2 | P1、P2 | N1 | Q1、A1、I1（v17） | 只含 v17 的 `neon` 全绿；CI 上线 |
| W3–W6 | P3、P4、P5 | N2、N3、Q2（在 v17 上） | N5、X4 | **M1 — 内核分支可构建**（2027-01-22） |
| W7–W12 | N6（同步 smgr）、P6（19.1 ≈ 2027-02-11） | N4、N7、N8 | X1、X2、X3 | **M2 — `neon` 同时支持 v17 和 v19，核心测试全绿**（2027-03-05） |
| W13–W16 | N9（AIO/预取） | Q3、Q4 | X5、X6、X7、A2 | **M3 — 镜像与性能**（2027-04-02） |
| W17–W18 | 加固 | N10、I3 | I2 | **M4 — 对外只提供 v19**（2027-04-16） |

排期说明：

- **关键路径**：P2 → P3（smgr 组）→ N6 → N8 → N9 → M3。风险主要集中在 N6 和 N9（postgres-fork §4.4 风险 1）。
- **缓冲**：为 AIO/smgr 的不确定性预留 4 周，最坏情况下 M4 约在 2027-05-14，仍在 postgres-fork §4.3 估计的 3–5 个月之内。
- **M3 的降级方案**：如果 N9 延期，只要 Q4 的回退不超过 15 %，M3 可以先以 `io_method=sync` 交付，AIO 在 M3 之后作为性能版本继续推进。
- **第二个小版本**：19.2（约 2027-05-13）是 M4 之后合并的第一个小版本，按常规的 §3.4 流程处理。
- **Pigeon**：Phase 0–1b 全程基于 v17 开发，在 M3 之后通过 I2/I3 切换到 v19。

## 5. 里程碑完成定义

| 里程碑 | 完成定义 |
| :--- | :--- |
| M1 | 已打 tag `REL_19_0_neon`；`make world -Werror` 和 `check-world` 通过（预期差异有文档记录）；`PATCHES.md` 完整；`neon` 的 CI 只跑 v17 |
| M2 | `neon` 能构建 v17 和 v19；在 `io_method=sync` 下，核心 `test_runner` 套件在 v19 上全绿；Q2 在 v19 上零差异；N4 的 WAL 审查已签字；19.1 已合并 |
| M3 | v19 Compute 镜像包含一级扩展和 Phase 3 所需扩展；远程扩展包已发布；NeonVM 自动扩缩容在 v19 上工作；Q3 全绿，Q4 达标 |
| M4 | v19 为默认版本；Pigeon 只接受 `pg_version = 19`；v17 作为内部验证基线保留在 `neon` 及其 CI 中；Phase 1b 端到端套件在 v19 上通过；满足路线图工作流的退出条件 |

## 6. 风险与应对

这里只列执行层面的风险，技术风险见 postgres-fork §4.4：

| 风险 | 信号 | 应对 |
| :--- | :--- | :--- |
| P3 中 smgr/AIO 冲突比预估的大 | W5 时 smgr 组仍未完成 | 让 E2 提前与 E1 结对做 N6；启用 M3 的 `io_method=sync` 降级方案 |
| 未发现的 WAL 变更导致页损坏 | Q2 出现非零差异 | 阻塞当前里程碑；按记录类型二分定位；每个修复都补一个解码单元测试 |
| CI 容量或成本不足 | PR CI 超过 60 分钟 | 完整 `test_runner` 改为每晚跑，不再按 PR 跑；PR 只跑构建、单测和回归 |
| 上游扩展切换 pgrx（0.19 → 0.20） | 固定的版本无法构建 | 每个扩展单独一个 pgrx 构建 stage；只固定 commit，不跟随分支 |
| PG 内核专业能力不足 | P/N4/N6 的评审等待超过 3 天 | 引入外部 PostgreSQL 顾问，只负责评审；N4 的双人签字不能省 |

## 7. 近期行动

下面各条记录的是任务完成当时的状态。其中写着“未推送”或“未合并”的，后来都已变化：2026-12-08 `neon` 的各 topic 分支已全部合入其 `main`，`REL_19_STABLE_neon` 和 tag `REL_19_0_neon` 也已推送。

1. **P1**：~~抓取上游 `REL_19_STABLE`~~ 已于 2026-12-07 完成（增量约 66 MB）。`REL_19_STABLE_neon` 已在本地基于 `REL_19_0` 建立。已于 2026-12-08 连同 `REL_19_0_neon` tag 推送到 `caredai/neon-postgres`，并设为禁止 force push 和删除的保护分支。`neon` 的 `wal/v19`、`image/v19` 和 `default/v19` 也已推送；它们都带有 Q1 的触发器移除，推送没有让任何 workflow 排队。
   - **P2** 已于 2026-12-07 完成：台账是 `REL_19_STABLE_neon` 上的 `PATCHES.md`。103 个提交中，port 72 个、squash 15 个、drop 15 个、defer 1 个（C 组前移时丢弃 2 个后为 70 / 15 / 17 / 1）。
   - **P3** 已于 2026-12-07 完成：A–G 各组都已合入 `REL_19_STABLE_neon`。台账中已没有 `todo` 行：已前移 85 行、丢弃 17 行、推迟 1 行。
     - A 组（基础设施）和 B 组（smgr）已前移并合入。两组都能以 `-Werror` 编译；在不加载 `neon` 扩展、Neon 补丁不生效的情况下，`make check` 243/243 全部通过。
     - `a6f2a366616`（nbtree/hash 索引扫描预取）推迟到 M1 之后。它只是性能特性，而 PG 19 重写了 `nbtsearch.c`。已于 2026-12-08 在 N9 中前移（见下文）。
     - `81d4dd1ea1f` 移到 D 组，因为它依赖 `am_wal_redo_postgres`。
     - PG 18 的大杂烩提交 `3750bd51f7a` 已拆分：smgr 部分已前移，WAL redo 部分随 D 组处理。
     - 前移时顺带修复了 Neon 的两个缺陷：`log_newpage_range` 中 `GetBufferDescriptor` 的差一错误，以及 `BufferUsageAdd` 丢失 `temp_blk_*_time`。
     - C 组（WAL 格式）要先做设计；已于 2026-12-07 对照 `REL_19_0` 核实。
       - PG 19 的堆 INSERT、MULTI_INSERT、DELETE、UPDATE、LOCK 记录把可见性映射（VM）页登记为块引用（`heapam_xlog.h` 中的 `HEAP_*_BLKREF_VM`）。DELETE 还新增了 `XLH_DELETE_NO_LOGICAL`。
       - Neon 携带 `t_cid` 的自定义记录（`554334aa3e7`，`RM_NEON_ID`）要按这一布局重新设计。
       - pageserver 的 `libs/wal_decoder` 目前根据 `*_ALL_VISIBLE_CLEARED` 标志合成 VM 更新；对 v19 要改为读取块引用，并且不能重复应用。
       - C 组和 N4 要一起设计，然后再前移。**2026-12-07 已完成**：[pg19-wal-format](pg19-wal-format.zh-CN.md) 既是 N4 评审记录，也是 C 组设计。主要决策：VM 采用混合路由；重写 `554334aa3e7`；在 `log_heap_prune_and_freeze` 中重新实现 `89dd2766e15`；v19 使用 `--no-data-checksums`；丢弃 `beb7b53c59b`。文档还列出了 64 位 multixact offset、16 字节的 `xl_xact_stats_item` 和重新编号的 XLP 标志位。**2026-12-07 已签核**：两位评审人经两轮评审，基于 pigeon `ca50b3f` 签核（pg19-wal-format §9）。`../neon` 的工作清单（pg19-wal-format §6）尚未开始。
     - C 组已于 2026-12-07 前移并合入（`wal/v19`，合并提交 `69b0783bcd3`，台账提交 `29714321cbb`）。能以 `-Werror` 编译，`make check` 243/243 通过。用 `pg_waldump` 做的冒烟测试能无错解码 `RM_NEON_ID`（134）的 INSERT、DELETE、UPDATE、LOCK、MULTI_INSERT 记录，以及全零页 FPI。重放这些 WAL 需要 `neon_rmgr`，与 v17 相同，所以留到 N5 一起测。
       - 前移 9 个提交。`554334aa3e7` 按 PG 19 的 VM 块引用重写；`89dd2766e15` 在 `log_heap_prune_and_freeze()` 及其 redo 中重新实现。
       - 丢弃：`78d4f7bde7b`（上游 `85e0ff62b68` 的回移，`REL_19_0` 已包含）；`beb7b53c59b`。
       - 移动：`85c677f72e2`（D 组）中 `xlogreader.c` 的全零页 hole 检查改随 `e43d163e3a4` 一起前移，因为没有它，原生 reader 会拒绝全零页 FPI。
       - 设计更正：带 `XLH_INSERT_ALL_FROZEN_SET` 的 MULTI_INSERT（COPY FREEZE）用 VM 块引用来置位而不是清位，因此走通用 walredo（[pg19-wal-format](pg19-wal-format.zh-CN.md) §4.3）。
     - D 组（startup/redo）已于 2026-12-07 前移并合入（`startup/v19`，合并提交 `f8b97ac0ab7`，台账提交 `756e56dc88f`）。能以 `-Werror` 编译，`make check` 243/243 通过。`initdb --sysid` 能设置系统标识符，`postgres --wal-redo` 会分派到 `neon_walredo`；wal-redo 进程本身留到 N5/N6 测试。
       - 前移 12 个提交，压入 4 个 fixup。`81d4dd1ea1f` 按意图重新实现：PG 19 读路径上所有决定使用本地缓冲区的判断都加上了 `am_wal_redo_postgres`。`3750bd51f7a` 的 WAL redo 一半也已前移，这个提交至此完整。
       - `3750bd51f7a` 在 heap redo 中加的 VM 保护没有带过来。PG 19 通过块引用读取 VM 页，`redo_read_buffer_filter` 已经会跳过它们；加上这些保护反而会让 wal-redo 无法为 PRUNE 和 COPY FREEZE 记录设置 VM 位。只保护 FSM 更新。init fork 的保护移到 `XLogFlushBufferForRedoIfInit()`，PG 19 的 hash 和 sequence redo 都用它。
       - 移动：`85c677f72e2` 的 `pg_waldump.c` 部分（`--ignore`、单文件模式、`-o`）随 `cf7506a0a89` 归入 G 组，因为 PG 19 为支持 tar 归档重写了 `pg_waldump`。`a6533834676` 是 `33aa70825be` 的 fixup，而不是 `85c677f72e2` 的。
       - `tablespace_1.out` 已于 2026-12-08 对照 PG 19 重新生成（`../neon-postgres` `c054382467b`）。
     - E 组（复制）已于 2026-12-07 前移并合入（`repl/v19`，合并提交 `123fac5c5da`，台账提交 `84cfe29e4bd`）。能以 `-Werror` 编译，`make check` 243/243 通过。walsender 和 walreceiver 路径留到 N5/N6 与 safekeeper 一起测试。
       - 台账 15 行，落成 9 个提交。lag tracker 和背压的 GUC 移到 `guc_parameters.dat`，并适配了 PG 19 重写的 `ProcessStandbyReplyMessage()`。`fc06a1b1349` 和 `da2327f3bec` 压入 `f65daf0c359`（后台 worker 作为 WAL sender）。
       - walreceiver 密码这条链（`500b89213e1`、`cc08987e6ef`、`6b9dc831e96`、`32149dda85e`、`5b3a00f93d2`）按其在 REL_18_STABLE_neon 上的最终状态 `GetWalRcvPassword_hook` 合成一个提交前移。中间引入的环境变量和 `neon_storage_token` GUC 在上游已被删掉；这个 GUC 现在定义在 neon 扩展里。
       - `336121278e0` 在 `WalSndWaitForWal()` 中保留 Neon 用 write LSN 比较的写法，PG 19 原本用 flush 或 write。
     - F 组（扩展/角色）已于 2026-12-07 前移并合入（`ext/v19`，合并提交 `27cb62dc40e`，台账提交 `09986c08869`）。能以 `-Werror` 编译，`make check` 243/243 通过。冒烟测试确认 `pg_dump --no-event-triggers` 会略去事件触发器及其函数。pg_dump 的 TAP 测试需要用 `--enable-tap-tests` 构建，留到 P4 运行。
       - 台账 11 行，落成 10 个提交；`f911638a094` 压入 `902cc694fa2`。除 `publicationcmds.c` 外，所有文件都与 REL_18_STABLE_neon 的最终状态一致。
       - `422cc0d090a`：PG 19 在 `CreatePublication()` 中把 FOR ALL TABLES 与新增的 FOR ALL SEQUENCES 放在一起检查，特权角色可以通过这一合并后的检查。ALTER PUBLICATION 仍只允许超级用户，与 REL_18_STABLE_neon 相同。
       - `2faae8ab330`：`pg_signal_backend_hook` 的类型声明为 `(void)`，因为 PG 19 用 `-Wstrict-prototypes` 编译。
     - G 组（工具）已于 2026-12-07 前移并合入（`tools/v19`，合并提交 `590ee6c6ac9`，台账提交 `8958851759c`）。能以 `-Werror` 编译，`make check` 243/243 通过。
       - `d436a03bd95`、`2902d8873fc`、`cf7506a0a89` 以及 `85c677f72e2` 的 `pg_waldump.c` 部分，按它们在 REL_18_STABLE_neon 上的最终状态合成一个提交（`5058ed423d6`）前移。这几个提交改的是同一批 hunk，而且 PG 19 为支持 tar 归档重写了 `pg_waldump`：段大小移到 `XLogDumpPrivate.segsize`，`XLogFindNextRecord()` 会返回错误信息。单文件模式（`-N`）不能与 tar 归档同时使用。冒烟测试覆盖普通模式、`-N --ignore -o`、针对单个块的 `--save-records`，以及 `--load-records`（能把 `RM_NEON_ID` 记录解码为 `neon`）。
       - pgbench：PG 19 已把长选项编号 18 用于 `--continue-on-error`，所以 `--percentile`、`--debug-latency-multiplier`、`--init-batch-size` 改用 19、20、21。两个告警修复提交都压入 `2a95a1a3784`。冒烟测试覆盖 `--init-batch-size`、`--percentile` 和 `--continue-on-error`。
     - **P4** 已于 2026-12-07 完成（`REL_19_STABLE_neon` 位于 `5e8ee5bea6e`）。`make check-world` 在构建容器中运行，带 `--enable-tap-tests` 和 `IPC::Run`（见 AGENTS.md）。
       - 核心堆代码无条件写 `RM_NEON_ID`（134）记录，REL_17_STABLE_neon 也是如此，所以重放或解码 WAL 的原生测试在没有 `neon_rmgr` 时会失败。因此测试套件通过 `TEMP_CONFIG` 设置 `shared_preload_libraries = 'neon_rmgr'` 运行，并把 v19 `neon` 构建出的 `neon_rmgr.so` 复制到 `tmp_install`。上游测试不做修改。
       - 发现并修复的缺陷（`bringup/v19`，合并提交 `000bff8938c` 和 `e069a4fa489`）：关机 restartpoint 跳过了 `CheckPointBuffers()` 和复制状态，导致备库重启后丢失已重放的页面（`a13bc51142d`；继承自 Neon `85c677f72e2`，v17 上同样存在）；`pg_dump` 测试中 `no_event_triggers` 一组缺少 `--statistics`（`3d45b4c1dc6`）；`smgrregister()` 在内容不同时反而返回旧 ID（`89ee13e4f5b`）；WAL redo 进程会扫描 `pg_notify`（`8c8730ae63c`）。
       - 预期差异，共 7 个套件中的 10 个测试：
         - 测试自行设置 `shared_preload_libraries`，导致 `neon_rmgr` 未加载：recovery 的 `013_crash_restart` 和 `027_stream_regress`，以及 `test_custom_rmgrs`（它还会跨 neon 记录读取 `pg_walinspect` 输出）。
         - 堆记录是 neon 记录而不是 `Heap`：`pg_walinspect`（`pg_walinspect.out`）。
         - 序列每个值都写 WAL（`SEQ_LOG_VALS = 0`）：recovery `001_stream_rep` 的第 4–5 项。
         - 槽和快照文件以 `neon-file:` 逻辑消息写入 WAL：`pg_upgrade` 的 `003_logical_slots`（槽永远不算“追上”）和 recovery 的 `038_save_logical_slots_shutdown`。
         - Neon 的日志行和 GUC：`initdb` 第 29 项（stderr 上的 `Continue writing WAL at`）和 `test_misc` 的 `003_check_guc`（`max_replication_*_lag`、`neon_test_evict` 不在 `postgresql.conf.sample` 中）。
         - `test_decoding` 的 `oldest_xmin`：`VACUUM pg_attribute` 之后，解码看到了错误的行版本。REL_17_STABLE_neon 同样失败（得到错误的元组而不是报错）。**已于 2026-12-08 修复**（`../neon` `6df839de5`）：`neon_rm_decode()` 在 fast-forward 模式下直接返回，因此对 `RM_NEON_ID` 堆记录，`pg_replication_slot_advance()` 从不构建 base snapshot，而槽的候选 `catalog_xmin` 要受这个快照的 xmin 约束（上游在 `aaf9e95e876` 中修复了 `heap_decode()`）。于是槽的 `catalog_xmin` 越过了仍在运行的事务还需要的行，VACUUM 把它们删掉了。修复后，加载 `neon_rmgr` 的 v19 上 `test_decoding` 全部通过（regress 21/21，isolation 16/16）。
       - `tablespace` 在 `make check` 中通过；`tablespace_1.out`（Neon 的变体）留到 N8 对 Neon compute 运行 `pg_regress` 时检查。
     - **P5** 已于 2026-12-08 完成：附注 tag `REL_19_0_neon`（本地，未推送）标记 `REL_19_STABLE_neon` 的 `87813545662`，即所有 N 任务 core 改动之后的提交。在该提交上 `make world-bin` 以 `-Werror` 构建通过，`make check` 通过 243/243，`check-world` 只有上文所列的预期差异；`test_decoding` `oldest_xmin` 已不再失败，剩下 7 个套件中的 9 个测试。`neon` 的 `vendor/postgres-v19` 指向该提交，`vendor/revisions.json` 也已记录（`../neon` `b4ca0cb8a`）。
2. **N1** 已于 2026-12-07 在 `neon` 的 `trim/v17-only` 分支上完成（基于 `fa504217c` 的 7 个提交，head 为 `7c57ffd25`；尚未合并或推送）。已在本地构建容器中验证（见 AGENTS.md）：
   - Rust 工作区、构建、镜像、CI 矩阵和 `test_runner` 都只支持 PG 17。
   - `make` 构建通过。`cargo nextest` 863/863 通过，排除了需要真实 GCS bucket 的 `test_real_gcs`。
   - v17 上 `test_runner/regress` 的失败已逐个排查，所有非工作站原因的失败重跑后都通过。剩下一类属于环境问题，未重跑：pageserver 所在磁盘使用率超过 80% 时，磁盘用量驱逐会记一条 warning，而测试把它当作错误。
   - 在 PG 17 上重新生成的测试数据：walredo 的短记录和页面、walingest 的 pgbench WAL 段及其 `initdb.tar.zst`，以及 metadata 和 `index_part.json` 测试数据中序列化的 `pg_version`。
   - 除版本号外改动了两个测试。`test_historic_storage_formats` 改为跳过：它的数据集放在 Neon 的 S3 bucket 中，现在返回 403，而 Pigeon 没有 fork 之前的数据需要兼容。`test_stderr` 原本依赖 PG 16 处理 PG 14 记录时崩溃，现在改为篡改 `xl_rmid` 来制造失败。
   - 有意保留：`pgxn/` C 代码中的 `#if PG_MAJORVERSION_NUM` 条件编译，它们标出了 v19 移植要看的位置；以及面向 Neon 云的 benchmark workflow（仍为 v16，由 Q1 禁用）。
   - 跑回归测试需要用 `--features testing` 构建 release 二进制。CI 还启用了 `rest_broker`，它在公开仓库中无法构建（依赖闭源的 `subzero_core`）。
   - **N2** 已于 2026-12-07 完成（`scaffold/v19`，`8a22e7296`，基于 `trim/v17-only`；尚未合并或推送）。`vendor/postgres-v19` 子模块跟踪 `REL_19_STABLE_neon` 的 `35eb5ff259f`，`make` 能构建 v19 和 v17。`.gitmodules` 的 URL 改为 `../neon-postgres.git`，与我们的 fork 名一致。walproposer-lib 暂时仍针对 v17 构建（`WALPROPOSER_PG_VERSION`），等在 v19 上验证后再切换。
   - **N3** 已于 2026-12-07 完成（`scaffold/v19`，`4dedda7c0`）。`postgres_ffi` 生成 v19 的 bindings 和常量，包括 64 位 multixact offset 和重新编号的 XLP 标志（pg19-wal-format §3）。pageserver 和 `wal_decoder` 能为 v19 编译；在 N4 的混合 VM 路由落地前，v19 的 heap 记录走通用 walredo。PG 19 把 VM 页作为块引用携带，所以解码器不为 v19 合成 `ClearVmBits`。工作区的 `cargo nextest` 通过，v19 的三个 `wal_craft` 测试自 N5 起通过。
   - **N5** 已于 2026-12-07 完成（`compat/v19`，`3e256af30`，基于 `scaffold/v19`）。`pgxn/*` 全部能在 v17 和 v19 上以 `-Werror` 构建，v19 的库中没有未解析的符号。不配置 pageserver、设置 `shared_preload_libraries = 'neon,neon_rmgr'` 的 v19 集群能启动，`CREATE EXTENSION neon` 可用。
     - v19 核心沿用 Neon PG 18 的 smgr API：带 `smgr_owns` 的 `smgrregister()`、unlogged build 和 SLRU 下载的钩子、没有 block 级 lwlsn 钩子、核心中没有 `LastWrittenLsnLock`。公开的 `pgxn` 从未实现这套 API，所以 N5 把 neon 和 walredo 的 smgr 适配到它上面，SLRU 下载钩子现在自己写 segment 文件。
     - `neon_rmgr_decode.c` 原本没有 v19 分支，`neon_rmgr` 根本无法加载。现在 v17 的解码器同时覆盖 v19，并带上 PG 19 `decode.c` 的改动（`XLH_DELETE_NO_LOGICAL`、不含新元组的 update）。
     - 当时留给 N6 的：PG 19 的缓冲区管理器通过 AIO 读取（`smgr_startreadv`）；walredo 的共享内存初始化需要一处核心改动（wal-redo 时跳过 `AsyncShmemInit()` 中对 `pg_notify` 的扫描）。两项都已完成，见 N6。
   - **N6** 已于 2026-12-07 完成（`../neon` `c718cf8f2` 和 `35baf740c`；`../neon-postgres` `b95e25eb10f`，合并提交 `7d4b881c3f1`；均未推送）。验收达成：在 `neon_local` 下，v19 的 tenant 和 endpoint 能启动，`pgbench -i -s 10` 和 4 个客户端、30 秒的压测无失败事务；关闭 LFC 并重启 endpoint 后，从 pageserver 读回的总额一致。pageserver 日志无错误。同样的流程在 v17 上仍然通过。
     - 读路径：新增核心函数 `pgaio_io_complete_readv()`，用于完成一个数据已由 smgr 填好的 AIO 句柄（fd 为 -1，同步完成）。`neon_startreadv()` 和 `inmem_startreadv()` 通过 `neon_readv()`（LFC、预取环、pageserver）读取，然后完成句柄，并注册 md 的 READV 回调把字节数换算成块数。限制：核心在 `smgrstartreadv()` 期间屏蔽中断，所以取消操作打断不了对 pageserver 的等待。真正的异步预取留到以后。
     - v19 的 walredo：重置 inmem smgr 时不再调用 `smgrinit()`（它每次调用都会注册一个 `on_proc_exit` 回调），并调用 `pgaio_init_backend()` 和 `InitLockManagerAccess()`。
     - 另外修复：`compute_ctl` 能识别 PostgreSQL 19；v19 的 `initdb` 带 `--no-data-checksums`（pg19-wal-format §6）；非 lakebase 模式下 walproposer 会通过空指针写 Databricks 损坏计数器（继承自上游，v17 同样存在）。
     - 顺带推进的 N4 工作（`455eb7927`）：`postgres_ffi::PgControl` 按 `pg_control_version` 解码 `pg_control`，pageserver 的导入路径、`pagectl` 和图层转储都改用它，所以创建 v19 timeline 时不再按 v17 的布局解码。pg19-wal-format §6 清单中的其余项（混合 VM 路由、`walingest` 中的 64 位 multixact 偏移）仍未完成。
   - **N4** 已在 `../neon` 的 `wal/v19` 分支上完成（`42da8f53a` … `d57f76d93`，2026-12-07，未推送）。评审说明 [pg19-wal-format](pg19-wal-format.zh-CN.md) 已于 2026-12-07 由两位评审人签字（§9，`4a02e6d`），§6 清单已全部实现：
     - 64 位 multixact 偏移全链路。decoder 读取 v19 的 create 和 truncate 记录。`walingest` 写入新的 `NeonWalRecord` 变体（`MultixactOffsetCreateV2`、`MultixactMembersCreateV2`），offset 为 8 字节，每个 offsets 页一条记录。截断时删除 `oldestOffset` 以下的 members 段和 `oldestMulti` 以下的 offsets 段。basebackup 用 15 位十六进制数命名 members 段。
     - `XlXactParsedRecord::decode` 增加 `pg_version` 参数，因为 v19 的 `xl_xact_stats_item` 是 16 字节。按 12 字节解析时，删除统计信息的提交会让 safekeeper 的 WAL sender panic：在 interpreted 协议下，safekeeper 替 pageserver 解码 WAL，所以 decoder 的缺陷会让整个 timeline 的摄取停住。
     - 已在 v19 的 `neon_local` 上验证：`pgbench` 执行 `SELECT ... FOR SHARE`（24 个客户端），生成了跨越 offsets 和 members 段边界的 5.5 万个 multixact；`VACUUM FREEZE`（包括 template0）截掉了 0 号段，之后 pageserver 的 basebackup 只含剩余的段；每次重启 endpoint 后数据都能读回。同样的测试在 v17 上通过。
     - `wal_craft` 和 Python fixture（`VanillaPostgres`、`ProposerPostgres`）在 v19 上使用 `--no-data-checksums`（`96cb26b81`）。
     - `XLOG_LOGICAL_DECODING_STATUS_CHANGE` 和 v19 checkpoint 中的 `logicalDecodingEnabled` 会写入 pageserver 的 `pg_control`；`PARAMETER_CHANGE` / `END_OF_RECOVERY` 在所有版本上都更新 `wal_level`（`65a308800`）。此前，尽管 Neon 运行在 `wal_level=logical` 下，v19 compute 从 basebackup 启动时逻辑解码却是关闭的。
     - `neon_rmgr` 的 v19 redo（`86103e8f7`）。`neon_rmgr.c` 的 v19 移植仍按 v17 的方式清 VM，忽略了 VM 块引用（pg19-wal-format §5.1）：COPY FREEZE 丢失 VM 位，之后的插入也不清位。主 timeline 掩盖了这个缺陷，因为 compute 在页面淘汰和关闭时会写 VM 页镜像；在中间 LSN 创建的分支上启动 endpoint 才暴露出来。修复照搬了 PG 19 的 `heap_xlog_vm_clear` 顺序、UPDATE 的 `VM_NEW` / `VM_OLD` 处理、`pd_prune_xid` 维护以及 COPY FREEZE 的 VM 置位。
     - 混合 VM 路由（pg19-wal-format §4.3；`fc1f2da75`），以及新的 `ClearVisibilityMapFlagsV2` 记录及其 LSN 规则。v19 的 `xl_heap_prune` 不需要改 decoder（pg19-wal-format §4.3）。
     - 已在 v19 和 v17 的 `neon_local` 上验证：脚本在七个步骤（初始 freeze、UPDATE、DELETE、`FOR UPDATE`、COPY FREEZE、checkpoint 后的 INSERT、跨页 UPDATE）之后分别记录 VM 摘要和 LSN，在每个 LSN 创建分支，比较分支上的 VM 和 `pg_check_visible()`。两个版本上七步全部一致；去掉 `neon_rmgr` 修复后，v19 上 COPY FREEZE 和 checkpoint 后的 INSERT 两步不一致。Neon 的 `test_vm_bits.py` 在 v17 上通过。
     - v19 fixture（`7c3e6ae0f`、`d57f76d93`）：`short_v19_redo`（两条 heap 插入的 walredo 结果与 PG 19 写出的页一致，包括 `pd_prune_xid`）和 `sk_wal_segment_from_pgbench_v19`（解码并摄取一个 pgbench WAL 段）。
     - Q2 页面比较和在 v19 上运行 `test_runner`（N8）均已完成，见下文。
   - **N8** 已在 `../neon` 的 `wal/v19` 分支上完成（`ded33d1ea` … `24397ffa6`，2026-12-07，未推送）。Python fixture 中已有 `PgVersion.V19`，设置 `DEFAULT_PG_VERSION=19` 即在 v19 上运行测试。N8 的核心测试集（`regress`、`test_branching`、`test_pitr`、`test_replica`、`test_logical_replication`）已在构建容器中于 v19 上运行：124 个通过，3 个跳过。`test_pg_regress` 组（对 Neon compute 运行 `pg_regress`、isolation 和 `sql_regress`）通过；同一组在 v17 上也通过。发现并修复的缺陷：
     - `pg_regress`（`box.sql`）中的零 LSN PANIC：在 Neon 的 PG 18 smgr API 下，`FlushBuffer()` 把持久缓冲区按 `RELPERSISTENCE_PERMANENT` 打开，于是另一个后端淘汰正在无 WAL 构建的索引（GiST、SP-GiST、GIN 的 unlogged build）的页面时，走了 pageserver 路径并发现页面没有 LSN。`FlushBuffer()` 恢复为与 v17 相同地传入持久性 0，由 `neon_writev()` 检查本地文件（`../neon-postgres` `2ac419f48ab`，合并于 `7f85bd79afc`；neon 子模块指针 `daefa090f`）。
     - `tablespace_1.out`（Neon 版本的 `tablespace` 期望输出）按 PG 19 重新生成（`c054382467b`，合并于 `73d7db5a794`；指针 `bd066e4d9`）。
     - 启用 `rel_size_v2` 时，`drop_dbdir` 只删除 v1 的关系目录，所以用相同 OID 重新创建数据库时会报 `relation ... already exists` 警告。现在会为 v2 条目写入 `RelDirExists::Removed` 墓碑（`e150b414e`）。该缺陷继承自 Neon。
     - pageserver 永远清不掉的 VM 位（`ea90ba87f`）：PG 19 只在 compute 内存中的 VM 页被改动时才登记该页，而 compute 的副本可能与 pageserver 的不一致，所以大约每四次 `test_pg_regress` 就有一次报出 `page is not marked all-visible but visibility map bit is set`。decoder 现在会清除没有 VM 块引用覆盖的带标志位（[pg19-wal-format](pg19-wal-format.zh-CN.md) §4.3 第 4 项，已修订）。修复后，`test_pg_regress` 的四个变体循环运行三轮，12/12 通过，没有再出现该警告。
     - 两个测试按 PG 19 的行为调整。`test_subscriber_synchronous_commit` 曾经挂起，因为 PG 19 的访问时剪枝会在 `SELECT` 时弄脏 FSM 和 VM 页，而它们的淘汰 FPI 是在 safekeeper 停止期间写入的；现在订阅端把页面留在 `shared_buffers` 中（`ded33d1ea`）。`too_many_known_xids` 在副本上设置 `autovacuum_worker_slots=1`，因为 PG 18 把这些槽位计入了 `MaxBackends`（`676377f0e`）。
     - 跳过标记：N1 之前统计的约 31 处都针对 v14–v16，已随之删除。剩下唯一的版本标记是 `test_endpoint_crash`（sanitizer 构建，仅 v17），与 v19 无关。
     - 兼容性快照：`test_create_snapshot` 可生成 v19 和 v17 快照，`test_backward_compatibility` 和 `test_forward_compatibility` 在两者上都通过。dump 比较现在忽略 pg_dump 的 `\restrict`/`\unrestrict` 行，其密钥是随机的（`24397ffa6`）。若在生成快照后立即运行，backward 测试会在检查 ingest 滞后警告时失败，因为快照的 WAL 还没有超过 `wait_lsn_timeout`（60 秒）；这是预期行为。目前还没有发布的 v19 快照，CI 要等我们自己的 CI 发布一份后才有比较对象（Q1）。
     - 完整运行 `test_runner` 属于 Q3。
   - **N7** 已在 `../neon` 的 `wal/v19` 分支上完成（`5ec9bd806`，2026-12-07，未推送）。`compute_ctl` 在 N6 时已能识别 `19`；它的迁移脚本用 `>=` 比较 `server_version_num`，在 v19 上无需修改。compute 测试组（`test_compute_*`、`test_extensions`、`test_download_extensions`、`test_neon_superuser`、`test_role_grants` 等）在 v19 上通过（含下面的 sql_exporter 修复后，37 个通过，9 个跳过）。
     - 已修复：sql_exporter 的 jsonnet 只接受 14–17，因此无法为 v19 生成指标采集配置。现在接受 17 和 19，所有采集查询都能在 v19 上执行。
     - `pg_plan_advice`（PG 19 新增）安装到本地 `pg_install`。`test_pg_plan_advice` 验证：`compute_ctl` 能以 `shared_preload_libraries='neon,pg_plan_advice'` 启动 v19 compute，`EXPLAIN (PLAN_ADVICE)` 可用，`pg_plan_advice.advice` 能改变执行计划。
     - 不在 `neon` 中的部分：`compute_ctl` 原样写入 ComputeSpec 中的 GUC（`cluster.settings`），只额外添加 Neon 存储相关设置。因此 PG 19 的设置（包含 `pg_plan_advice` 的 `shared_preload_libraries`、`max_connections` 和 `shared_buffers` 公式）由 Pigeon 的 ComputeSpec 生成器负责，随控制面一起编写。`io_method` 保持 PG 19 默认的 `worker`（`libs/computeplan`；2026-12-08 曾强制为 `sync`，同日下文的 N9 改动后撤回）。neon smgr 声明自己同步读，所以它管理的关系在任何 `io_method` 下都走 `io_method=sync` 的读路径；`io_uring` 不可用，因为 Compute 镜像构建时没有 `--with-liburing`。
   - **Q2** 比对工具已在 `../neon` 的 `wal/v19` 分支上完成（`d11795a37`，2026-12-07，未推送）：`test_runner/regress/test_wal_page_compare.py`。v17 和 v19 各运行四次，每次约比较 15,000 页，差异均为零。与任务描述有两处不同：
     - pageserver 一侧使用其在结束 LSN 的 `fullbackup`，一次重建全部关系页，而不是逐页调用 `get_raw_page_at_lsn`。
     - 普通回放一侧是同一构建、只加载 `neon_rmgr` 的 PostgreSQL。它从 pageserver 在起始 LSN 的 fullbackup 启动，从 safekeeper 流式接收 WAL，回放完最后一条记录后提升为主库。之所以用提升，是因为 end-of-recovery checkpoint 会刷写所有缓冲区；而 REL_17_STABLE_neon 上 standby 关闭时的 restartpoint 会跳过 `CheckPointBuffers()`（v19 已由 `a13bc51142d` 修复）。
     - 比较范围：除 FSM（回放只把它当作提示更新）以及 unlogged 关系的 main 和 VM fork 外的所有关系页，忽略 `pd_checksum`。负载包括 pgbench、对已冻结页面的更新和删除、访问时剪枝、COPY FREEZE、multixact、所有索引 AM、TOAST、子事务、两阶段提交、表重写、截断、unlogged 表，以及两种策略的 CREATE DATABASE。每晚运行需要 Q1；把 `pg_regress` 作为负载是可选的扩展。
   - **Q3** 已完成，在 `../neon` `wal/v19` 上（2026-12-07，未推送）：用 `--features testing` 构建的二进制在 v19 上运行 `test_runner/regress`，`-n6`，约 36 分钟。第一次运行有 11 个失败和 3 个错误。修复以下问题后，最后一次完整运行结果为 724 通过、100 跳过、1 xfail，另有 3 个失败和 1 个错误，全部是偶发失败而非回归：`test_auth_errors`（容器内解析 `proxy.local.neon.build` 的 DNS 失败），以及 `test_change_pageserver[True]` 和 `test_storage_controller_leadership_transfer_during_split`（storage_controller 一致性检查运行时恰好有 reconcile 在进行）。这三个测试单独运行连续两次通过，在最后一个修复之前的完整运行中也都通过了。修复如下：
     - 后端等待 pageserver 时会忽略查询取消、`statement_timeout` 和终止，因为 PG 18+ 的 `smgr.c` 在每次 smgr 调用外屏蔽中断。现在由 `neon_check_for_interrupts()` 在这些等待中处理取消和终止（`63cd9b5a5`）。已于 2026-12-08 审核，并在 `3ef8956d5` 中收窄：`63cd9b5a5` 会越过所有中断屏蔽，包括 buffer content lock（PG 19 的 `BufferLockAcquire()` 会屏蔽中断）以及 `CommitTransaction()` 在写完提交记录之后的屏蔽，在那里 ERROR 会升级为 PANIC。现在只越过 smgr.c 自己的那一层屏蔽（屏蔽计数恰好为 1），其他屏蔽照常生效，与 PG 17 一致。`test_cancellations` 还会预热系统表的 VM 和 FSM fork，因为 PG 19 的访问时剪枝会在规划阶段读取它们（`1b3116aa7`）。
     - last-written-LSN 缓存写满后报 "out of shared memory"：PG 19 的共享哈希表预分配全部元素、无法增长，而该缓存先插入后淘汰。现在多分配一个条目（`cc0c01d87`）。这个缺陷会影响生产。
     - PG 19 输出变化：`restore_from_wal*.sh` 改为读取补零的 LSN 和 122 字节的 checkpoint 记录（`8e652dd19`）；multixact 回卷测试适配 64 位 `MultiXactOffset`，它不再在 2^32 处回卷（`a45406930`）。
     - `test_lfc_prefetch` 在 v19 上标为 xfail，因为索引扫描预取（`a6f2a366616`）推迟到 N9（`f5623dd69`）。N9 前移该补丁后已去掉 xfail（`9df141174`）。
     - `emergency_relocate` 的失败来自未带 `testing` feature 的局部重建；完整重建后通过。
     - 被淘汰的 FSM 和 VM 页可能被读回旧版本（`107476f25`）。neon 扩展在淘汰这些页时会写 WAL，但多页路径用镜像记录的*起始* LSN 标记页面和 last-written LSN，而且没有 flush，所以之后的读取可能拿到镜像之前的版本。在 v19 上，一个第 1 层 FSM 页丢失了 VACUUM 写入的更新；`fsm_search` 随后清掉根节点条目，被删除的索引页永远不会被重用，`test_nbtree_pagesplit_cycleid` 因此每次都失败。是否出现取决于缓冲区淘汰顺序，而淘汰顺序会随 OID 分配变化。现在该路径改用记录的结束 LSN 并 flush，和单页路径一致。这个缺陷从 Neon 移植 PG 17 时就存在，v17 也受影响。2026-12-08 在本修复之上关闭 `ea90ba87f` 的兜底，`test_pg_regress` 12 次（4 种参数 × 3 轮）全部通过且没有 VM 警告，说明这也是该警告的根因。`ea90ba87f` 作为安全网保留：清除 VM 位总是安全的。
   - **N9** 功能已完成（2026-12-08），验收只差在专用机器上重跑 Q4（≤ 5 % 门槛）。Neon 的 nbtree 索引扫描预取 `a6f2a366616` 已前移（`../neon-postgres` `b874d46138a`，合并于 `19cba3ee753`，台账 `7be764e0cc1`；neon 子模块指针 `9df141174`）。hash vacuum 部分丢弃，因为 PG 19 的 `hashbulkdelete()` 已经通过 read stream 读取 bucket 页；GUC `enable_indexscan_prefetch` 和 `enable_indexonlyscan_prefetch` 移到 `guc_parameters.dat`；`_bt_first()` 只在启用预取的 index-only scan 中向 `_bt_search()` 要下降栈。`make check` 通过 243/243；在 v19 上 `test_lfc_prefetch`（已去掉 xfail）、`test_prefetch_buffer_resize`、`test_pg_regress` 组和 `test_cancellations` 全部通过（19/19）。在 v19 上做了冷读测量（2026-12-08；150 万行的表，`shared_buffers=16MB`，关闭 LFC，本地 pageserver）：索引扫描预取在两种 `io_method` 下都生效（14.4 万次堆页读取中约 12.2 万次命中预取）；bitmap heap scan 在 `worker` 下预取命中为 0，比 `sync` 慢约 20 %。`io_method=worker` 的差距见下文，已解决。
     - 异步 `smgr_startreadv` 的设计说明（2026-12-08，尚未开始）。目前 `neon_startreadv` 在发起读请求的后端内读取，再用 `pgaio_io_complete_readv()`（`PGAIO_HF_SYNCHRONOUS`）完成句柄。I/O worker 无法代为读取，因为 pageserver 连接和预取环都属于该后端。最小的异步方案让读取仍由句柄所有者完成：`neon_startreadv` 只把这些块登记进预取环（`communicator_prefetch_register_bufferv`），由它发出 getpage 请求；句柄带上一个新的内核标志暂存，所有者在 `pgaio_io_wait()` 中回调 smgr，从预取环收取页面后完成该句柄。内核侧工作：新增该标志和等待时的回调，并且在 `pgaio_io_perform_synchronously()` 的临界区之外收取页面，否则 pageserver 报错会升级为 PANIC。Neon 侧工作：实现该回调，并为请求失败的句柄提供错误路径。另一个方向是上游 Neon 的 communicator 进程（`pgxn/neon/communicator`），它目前只提供指标。未采用（2026-12-08）：PG 在调用 `smgr_startreadv` 之前就开始了缓冲区 I/O（`BM_IO_IN_PROGRESS`），如果读取要等发起者等待时才完成，另一个读同一页的后端就要等发起者，而发起者可能正等着这个后端的锁：这是锁管理器发现不了的死锁。
     - `io_method=worker` 已完成（2026-12-08）。新增 core 字段 `f_smgr.smgr_reads_synchronously`（`../neon-postgres` `68ec89e2f45`，合并于 `730ea9819c6`，台账 `87813545662`）：在发起读请求的后端内读取的 smgr，会被缓冲区管理器和 read stream 当作 `io_method=sync` 处理，即先发预取提示，再在 `WaitReadBuffers()` 中读取。neon 和 inmem smgr 设置了该字段（`../neon` `d7905b12f`，附 `test_prefetch_io_method`）；md 管理的关系仍使用配置的 IO 方式。冷读（设置同上）：bitmap heap scan 在 `worker` 下现在也有约 3.1 万次预取命中，与 `sync` 相同（2.0 s 对 1.9–2.3 s），索引扫描不变。由于 read stream 在 `worker` 下也开始预读，原来 shared buffers 四分之一的 pin 上限会在并行查询中耗尽 1 MB 的测试缓冲池（`select_parallel` 报 `no unpinned buffers available`），因此上限改为十六分之一（`e1233f0cc`）；16 MB 以上时较小的界是 `readahead_buffer_size`，`test_explain_with_lfc_stats` 恢复原来的断言（`ba13ff1f0`）。之后完整 v19 测试只剩与负载有关的失败，单独运行均通过。代价：shared buffers 为 1 MB 时，Q4 `pgbench -i` 中的 `VACUUM` 在 v19 上约 3.2 s，v17 为 1.9 s（v17 的 vacuum 预取不需要 pin）；128 MB（最小的 Compute 规格）时 v19 为 1.65 s，v17 为 1.9 s。因此 Q4 按生产的 `shared_buffers` 测量。N9 不再需要异步 `smgr_startreadv`。
     - LFC 与预取调优已完成（2026-12-08）。LFC 本来就按向量服务最多 `PG_IOV_MAX` 个块的读取，预取队列与 LFC 也按向量查找，因此无需改代码。在 LFC 已热的情况下测量（150 万行的表，`shared_buffers=16MB`，1 GB LFC，3 轮，本地构建）：v19 与 v17 一样快或更快，顺序扫描 0.09–0.12 s 对 0.13–0.15 s，bitmap heap scan 0.11–0.15 s 对 0.24–0.30 s，index scan 0.10–0.13 s 对 0.26–0.32 s。`io_combine_limit` 从 16 提到 32 没有变化，设为 1 时 bitmap 与 index scan 约慢 40 %，因此保持默认值。N9 在代码上已完成；验收标准是在 Compute 镜像上以生产 `shared_buffers` 跑 Q4（X1 之后）。
     - Q4 首次本地测量（2026-12-08，release 构建，本地 pageserver，`pgbench`，v17 与 v19 交替 3 轮，v19 为基于 `fa504217c` 的 `wal/v19`）：`simple-update` 和 `select-only` 的 TPS 差异在噪声范围内（`simple-update` −2 % 到 +4 %，`select-only` −1 % 到 −2 %，另有一次 −9 % 的离群值），但 v19 的 `pgbench -i` 慢约 9 %，全部来自 `VACUUM`：它逐块等待 `PS_ReadIO`。原因：测试用 `shared_buffers=1MB`，PG 19 的 read stream 只能 pin `NBuffers/(MaxBackends+NUM_AUXILIARY_PROCS)` 个缓冲区，因为 `GetAdditionalPinLimit()` 没有调用 Neon 的 `get_pin_limit_hook`，而 `neon` 扩展也从未设置这个 hook。修复：`GetAdditionalPinLimit()` 遵从该 hook（`../neon-postgres` `408240d994e`，合并于 `eec5a6f9857`，台账 `468607df619`），`neon` 将其设为 `max(公平份额, min(readahead_buffer_size, NBuffers/4))`（`../neon` `64d9a4ac0`）。VACUUM 从 2.4–2.9 s 降到约 1.7 s（v17 约 1.85 s）；`shared_buffers=128MB` 时 v19 本来就比 v17 快。修复后完整 v19 测试通过 727 个；`test_explain_with_lfc_stats` 在 1 MB 下会把 32 个缓冲区的 bulk-read ring 全部 pin 住、没有 shared hit，所以改为只检查是否报告了缓冲区用量（`ca47a22e7`）；`test_lfc_prewarm[autoprewarm]` 失败一次，单独运行通过。上限和测试改动当天已修订，见上文 `io_method=worker` 一项。Q4 真实 Compute 镜像上的批量写入和冷启动已于同日测量（见下一条）。
     - 真实 Compute 镜像上的 Q4（2026-12-08，arm64，单台笔记本上的 OrbStack）。在 Neon 的 docker-compose 环境（一个 pageserver、三个 safekeeper）中运行 `none` Compute 镜像（`pigeon/compute-node-v17:none` 17.5、`pigeon/compute-node-v19:none` 19.0），采用接近生产的设置：`shared_buffers=128MB`、1 GB LFC、`wal_level=replica`、Pigeon 的 manifest 默认值（`io_combine_limit=1`），`io_method` 用默认值（19 上为 `worker`）。每个版本交替跑 3 轮，每轮都用全新的环境。均值，v17 → v19：
       - 批量写入：500 万行 `CREATE TABLE AS` 7.73 → 7.66 s（−1 %），其上的索引 3.29 → 2.90 s（−12 %），客户端 `COPY` 200 万行 1.88 → 1.87 s，重启后的冷全表扫描 2.79 → 2.67 s（−4 %）。`pgbench -i -s 50` 为 4.38 → 5.13 s（+17 %；generate +13 %，vacuum 0.22 → 0.38 s，primary keys +20 %），但单独的 `-s 100` 测试（每个变体两个全新环境，各跑 3 次）在 14 到 27 s 之间波动，没有一致的先后：全新环境上的第一次运行，v17 为 15.6/18.3 s，v19 `worker` 为 16.6/14.5 s，`sync` 为 17.1/15.6 s；随后的重复运行随着 pageserver 落后而变慢。`sync` 从未比 `worker` 快。
       - 冷启动（停止再启动 Compute 容器，每轮 5 次）：`compute_ctl` 的 `total_startup_ms` 中位数 v17 为 111 ms、v19 为 110 ms（basebackup 33–60 ms，81 KB），两者从 `docker start` 到第一条查询都约 0.7 s。每轮 5 次启动中都有一次在 basebackup 上等待 2.4–3.5 s（v17 2.39–2.56 s，v19 2.94–3.51 s）；原因在测试主机，与 PostgreSQL 和 v19 无关（2026-12-08 排查）。Neon 的 compose 从宿主机 bind mount `pageserver_config`，宿主机数据卷已用 89%；pageserver 默认的按磁盘用量驱逐（`max_usage_pct` 80，每 60 s 一次）于是驱逐了全部 layer，下一次 basebackup 再从 RustFS 按需下载 L0 delta layer（每个约 270 MB，每个 0.8–1.0 s；pageserver 日志为 `basebackup_millis=1907`、`lsn_await_millis=0`，`compute_ctl` 没有重试）。把 `tenants` 目录放到 Docker 卷（VM 磁盘，已用 46%）后，每个版本 11 次启动都没有驱逐或下载，v17 和 v19 的 basebackup 都是 30–55 ms。Pigeon 的 compose 栈把 pageserver 数据放在命名卷上，不受影响；生产环境只有在 pageserver 磁盘超过驱逐阈值时才会出现同样的现象。附带发现：`docker-compose/compute_wrapper/shell/compute.sh` 不把 SIGTERM 转发给 `compute_ctl`，因此 `docker stop` 会等满 10 s 后强杀 compute。
       - 结论：除小规模 `pgbench -i` 外，没有超出本机噪声的回退，而更大规模的测试并未复现该差异。M3 门槛（≤ 5 %）需要安静的专用主机；测量脚本尚未提交。
      - x86_64 上的 Q4（`scripts/bench/colab_setup.py`、`scripts/bench/q4_pg19_vs_pg17.py`；2026-12-20，Google Colab 高内存 CPU 实例：8 核 AMD EPYC 7B12、50 GiB 内存、Ubuntu 24.04、内核 6.6.159+，`caredai/neon` `6fec1f22b326` release 构建，`neon_local` 因 Colab seccomp 禁用 `io_uring` 统一使用 `virtual_file_io_engine="std-fs"`，`shared_buffers=128MB`、1 GB LFC、`wal_level=replica`、v19 上 `io_method=worker`，每版本交替 3 轮、每轮全新目录）：
        - 首次在 Colab overlayfs（`/content`）上运行 6/8 项通过（`simple-update` −1.92 %、CTAS −0.95 %、CREATE INDEX −1.32 %、COPY −3.66 %、冷全扫 −10.52 %、冷启动 +0.58 %），但 `pgbench -i -s 50` 偏慢 24.06 % 且 `select-only` 第 2 轮出现一次离群值。通过 `pg_stat_activity` wait-event 采样证实多出耗时全部来自 `IPC:SyncRep`（safekeeper 往 Colab 共享 overlayfs 做 `fdatasync` 的抖动；本地容器无论 `io_uring` 还是 `std-fs` 下 PG 19 均比 PG 17 快 6.6–16.4 %）。
        - 改用 `/dev/shm`（tmpfs，消除 overlayfs 抖动，并在 `select-only` 前加 5 秒预热）重跑：**8 项指标全部通过 ≤ 5 % 门槛，且 PG 19 在每一项上均优于 PG 17**。均值，v17 → v19：`pgbench -i -s 50` 9.46 → 8.78 s（−7.16 %）、`pgbench simple-update` 4,072.98 → 4,643.82 TPS（+14.02 %）、`pgbench select-only` 30,551.81 → 34,031.02 TPS（+11.39 %）、500 万行 `CREATE TABLE AS` 15.93 → 11.09 s（−30.39 %）、`CREATE INDEX` 4.21 → 3.34 s（−20.81 %）、客户端 `COPY` 200 万行 2.53 → 1.92 s（−23.92 %）、清空 LFC 后的冷全表扫描 7.14 → 5.87 s（−17.83 %）、冷启动（每轮 10 次，中位数）350.27 → 332.83 ms（−4.98 %）。**N9 / Q4 门禁已正式达成。**
        - 同台 Colab x86_64 实例上的 Stage 3 回归验证（`scripts/bench/colab_stage3.py`，`--features testing`，`std-fs`，2026-12-20）：Q2 `test_wal_page_compare[release-pg19-std-fs]` 零差异通过；`test_create_snapshot[release-pg19-std-fs]` 通过并生成首个 x86_64 v19 兼容性快照（`compatibility_snapshot_pgv19`，压缩后 39.6 MB）；Q3 核心套件（`test_branching.py`、`test_pitr_gc.py`、`test_replica_promotes.py`、`test_logical_replication.py`）**24/24 全部通过**（耗时 3 分 21 秒，零 flake）。2026-12-22，该快照已发布至 R2 `https://pigeon-assets.cared.dev/compat-snapshots/v19/latest-amd64.tar.zst`（及不可变路径 `6fec1f22b326/amd64/compatibility_snapshot_pgv19.tar.zst`），`../neon` `pigeon-ci.yml` 已接入针对该快照运行 `test_backward_compatibility` 的 `compat` job（提交 `e2911993c`）。
   - **X1** 已在 `../neon` 的 `image/v19` 分支上完成 arm64 部分（`2d5d2624d`、`61d37a414`，2026-12-08；已快进合并到 `wal/v19`，未推送）。`compute-node.Dockerfile` 按 PG 版本拆分扩展集合（`extensions-{none,minimal,all}-v19`、`extension-tests-v19`）；v19 镜像 `pigeon/compute-node-v19:all`（905 MB）能启动 PostgreSQL 19.0，v19 集合中的 27 个扩展 `CREATE EXTENSION` 全部成功，`pg_graphql`、`pg_jsonschema`、`rdkit`、`pgvector` 的冒烟查询结果正确。版本选用支持 PG 19 的最新上游版本（PostGIS 3.7.0、pgrouting 4.0.2、pgvector 0.8.7、pg_hint_plan `REL19_1_9_0`、pgaudit 19.0、pg_cron 1.6.8、pg_partman 5.5.1、rdkit `Release_2026_09_3` 等），这也完成了 X2 中选版本的部分。发现：
     - `rum` 1.3.15 早于 PG 19 适配；v19 钉在 `master` 的 `c341a57`（2026-11-18），与 Neon 对 v17 的做法相同。
     - `rdkit` `Release_2026_09_3` 需要 Boost 1.81（bookworm 在 1.74 之外也提供 1.81；v19 的运行镜像安装对应的库），关闭了新增的 ChemDraw 支持，并把构建从 C99 改为 C11，因为 PG 19 头文件使用了 `StaticAssertDecl`（2026-12-08 时 rdkit `master` 仍固定 C99）。
     - `pgvector` 0.8.7 需要新的 NEON_SMGR 补丁（`pgvector_v0.8.7.patch`）；pgaudit 19.0 已在上游跳过并行 worker，不需要补丁；`pg_stat_statements`、`contrib`、`pg_hint_plan` 的补丁可直接用于 v19。
     - PostGIS 3.7 把 `address_standardizer` 和 `postgis_tiger_geocoder` 移到了独立仓库，v19 暂不提供；Dockerfile 只把本次构建实际安装的控制文件标为 trusted。
     - `cloud_regress_pg19.patch` 推迟：它只服务于 Neon 的云端回归 CI，而 Pigeon 还没有 staging 环境。
     - X1 未做：amd64（交给 CI）、各扩展自带的测试套件（X2），以及有独立任务的扩展（X3、X5、X6）。
   - **X2** 已完成（2026-12-08，arm64，`../neon` `image/v19` `bae86028a`）。用 Neon 的 docker-compose 测试框架（`docker_compose_test.sh`，以 RustFS 代替 MinIO）在 v19 compute 上运行 v19 扩展测试镜像：23 个扩展（含全部 7 个一级扩展）和 contrib 模块全部通过。v19 测试镜像另外加入了 Neon 的 v17 测试集从未覆盖的 `wal2json` 和 `pgaudit`。发现：
     - **PostgreSQL 19 新增 `output_plugin_libraries`**（上游 `5d47df21e89`，默认 `pgoutput, test_decoding`）：逻辑解码拒绝其他输出插件，因此创建 `wal2json` slot 失败。Pigeon 的 ComputeSpec 构建器现在为 19 设置 `pgoutput, test_decoding, wal2json`（`libs/neon/computespec`，`6b9e491`），测试框架也做了同样设置。
     - PostgreSQL 19 对每次 MD5 登录都发出警告，几乎所有 expected 输出因此失配；测试框架的 spec 改用 SCRAM。`pgaudit` 的测试仍会用它自己设置的 MD5 哈希登录，所以其包装脚本只放过新增该警告的 diff。
     - PostGIS 3.7.0 需要单独的 `postgis-common-v19.patch`（v17 的补丁已无法应用）；377 项测试通过。
     - `plpgsql_check` 2.12.0 的 `plpgsql_check_profiler_queryid` 假定没有查询标识符提供者，但 compute 预加载了 `pg_stat_statements`；该测试以 `compute_query_id=off` 运行。
     - `pg_hint_plan` 只多出三行 neon smgr `DEBUG1` 日志（测试在 `DEBUG1` 级别下运行时，由于测试框架的 `shared_buffers=1MB`，有目录页从 pageserver 读取）；其包装脚本只放过这几行。计划和 hint 报告均一致。
     - v19 上尚未测试：尚未构建的扩展（`h3`、`pg_repack`、`pg_session_jwt`、`pg_tiktoken`、`pgx_ulid`、`timescaledb`）、`rdkit`（Neon 在所有版本上都跳过），以及已废弃的扩展。
   - **X4** 已完成（2026-12-08）。`caredai/pg_graphql` 的 `pg19`（v1.6.3 + PR #667，tag `v1.6.3-caredai.1`）和 `caredai/pg_jsonschema` 的 `pg19`（v0.3.4 + 上游 `cd51714` + PR #111，tag `v0.3.4-caredai.1`）已推送；两者都在 `Cargo.toml` 中开启 pgrx 的 `unsafe-postgres`，因为 cargo-pgrx 会忽略命令行上的这个 feature。`cargo pgrx test pg19` 通过（9/9 和 15/15），`pg_graphql` 回归套件也通过（123/123，以 `cloud_admin` 并打上 `pg_graphql.patch` 时同样通过）。镜像在新的 pgrx 0.20.1 阶段（Rust 1.100.1、`clang-14`）中构建这两个扩展。Neon 的 `jsonschema_edge_cases` 期望输出随 jsonschema crate 0.17 → 0.37 改变，与 PG 19 无关。两个 fork 的 CI workflow 还没有在 GitHub 上运行过。
   - **X3** 和 **X5** 已完成（2026-12-08，arm64，`../neon` `image/v19` `c812dc9f4`）。每个 v19 构建都固定在上游第一个支持 PostgreSQL 19 的版本上；v17 保持原来的版本。`h3`/`h3_postgis`：`caredai/h3-pg` `main` `f8868e0`，用 CMake 构建，H3 core 4.6.0 静态链接（扩展版本 `4.6.0dev`）。`pg_session_jwt`：`main` `137bbd39fb`（0.5.0）；`local_proxy` 仍要求 0.3.1，而 Pigeon 不运行它。`anon` 3.4.0 加 `anon_v3.patch`（即 `anon_v2.patch` 的 rebase：授权语句移到最后的 `RESET search_path` 之前）。`pg_tiktoken`：`main` `99cb61d1f6`，pgrx 从 =0.19.2 升到 =0.19.5。`pg_repack`：`master` `bdf2ce2b53`；它不再基于 pgrx 0.11 镜像构建（那里的 `cargo pgrx init` 不认 PG 19），测试使用 `pg_repack_v19.patch`。三个 pgrx 扩展共用新的 pgrx 0.19.5 阶段。五个扩展在 v19 harness 中全部通过，harness 现在共跑 27 个扩展（anon 没有 harness 测试套件）。harness 有两处修正：h3 的 wrapper 像上游一样把 `schemas` 测试放到最后（它会把扩展重装到别的 schema），`pg_repack` 的 wrapper 给 master 的 `nosuper` 测试用来登录的角色设了密码。在 v19 compute 上，`CREATE EXTENSION anon`（需开启 `neon.allow_unstable_extensions`）后，`neon_superuser` 拥有 `anon` schema 和表的全部权限，以及 `anon.transparent_dynamic_masking` 的 `SET` 权限，`anon.init()` 能加载假数据。
   - **N10** 已完成（2026-12-08，`../neon` `default/v19` `5762e2966`，基于 `image/v19`）。`neon_local`、storage controller 的数据库、`PgVersion.DEFAULT` 和 docker-compose 栈都默认使用 v19；v17 照常构建，用 `DEFAULT_PG_VERSION=17` 选择。验证：在不设 `DEFAULT_PG_VERSION` 的情况下，跑包含"仅默认版本"测试的 15 个测试文件，加上 `test_branching` 和 `test_pg_regress`。第一次运行与镜像构建同时进行，通过 362 个、失败 15 个、报错 27 个，还有一个 pytest-xdist worker 崩溃；失败都是 v17 和 v19 上同样出现的超时（进程"did not stop in 10s"）。重跑失败用例全部通过，最后六个是在空闲机器上通过的。2026-12-08 在空闲机器上把这 17 个文件完整重跑一遍（`-n6`）：通过 532 个、跳过 24 个、失败 6 个、报错 2 个，v17 和 v19 上都有（`test_timeline_copy`、`test_tenant_import`、`test_storcon_few_sk`、`test_ps_unavailable_after_delete`、`test_storage_controller_leadership_transfer_during_split`、`test_tx_abort_with_many_relations`）；这 8 个单独重跑全部通过，属于并行负载下的时序抖动，不是 v19 缺陷。
   - **X6** 的 `pg_partman` 部分已完成（2026-12-08，arm64，`../neon` `default/v19` `a94a20d10`）。pg_partman 5.5.1 的 pgTAP 测试集在 v19 harness 中运行：40 个文件、5032 个断言全部通过。该测试集要求扩展装在 `partman` schema 中、安装 `pgtap`、以超级用户运行，并且 `max_locks_per_transaction` 高于默认的 64（harness 设为 256）。`test-time-monthly-source-generated.sql` 被排除：它的期望行数取决于当天日期（文件里有对应的 TODO），2026-12-08 时期望 91 行、实际 74 行。`timescaledb` 仍在等 2.33.0。
   - **A1** 已完成（2026-12-08）。合并是空操作：`caredai/neon-autoscaling` 的 `main` 已与上游 `main` `a4bce09e`（2025-09-23）一致；任务表中的 2025-12-16 是一个 dependabot 分支的日期，已更正。分支 `e2e/v19`（已推送）带三个针对上游失效和本机环境的修复：multus-cni 改从 `docker.io/bitnamilegacy` 拉取（`c042d190`，因为 Bitnami 迁移了镜像）；e2e 测试镜像的 bullseye 软件包改从 `archive.debian.org` 获取（`96c7964f`，因为 Debian 11 LTS 已于 2026-08-31 结束）；没有 KVM 的 arm64 guest 使用 `-cpu neoverse-n1`（`618e9f5c`，因为在 TCG 下用 `-cpu max` 时 Linaro 16.02 UEFI 固件没有任何输出）。kuttl e2e 在 OrbStack 中的 k3d（k3s v1.31.6，一个 server、两个 agent）上运行，M1 Max 上的 OrbStack 没有 `/dev/kvm`。因此集群还把 `enableAcceleration` 的默认值改为 false，并让 controller 使用 `SysfsScaling`，因为 arm64 `virt` 不支持 CPU 热插拔。14 个测试中 8 个通过：`vm-tls`、`vm-ssh`、`vm-secret-sync`、`vm-neonvmd`、`vm-migration`、`disk-quota`、`runner-pod`、`restart-counted`。6 个失败都来自环境。`autoscaling`、`autoscaling.revisions`、`autoscaling.cpu-sys-fs-state-scaling` 和 `swap` 断言初始规格，但 TCG 的开销使 agent 立即扩容，这恰好说明扩缩容本身是工作的。`default-values` 期望 `QmpScaling`。`s3` 需要 `minio/minio` 镜像，它已从 Docker Hub 和 Quay 下架。完整验收需要一台有 KVM 的主机。
   - **A2** 已完成（2026-12-08，同一个 k3d 集群）。`vm-builder`（`compute/vm-image-spec-bookworm.yaml`）把 `pigeon/compute-node-v19:all` 转成 1.09 GB 的 VM 镜像，VM 连接 docker-compose 中的 pageserver 和 safekeeper 运行 PostgreSQL 19.0。没有遇到对 PG 版本的假设：`vm-monitor` 使用 `neon-postgres` cgroup，只通过 GUC 调整 LFC 大小；`sql_exporter` 的 checkpointer 查询已走 PG ≥ 17 的分支。`compute_ctl` 只在 guest 设置了 `AUTOSCALING` 环境变量时才启动 `vm-monitor`（`compute_tools/src/compute.rs`，`start_vm_monitor`）。Neon 的控制面会设置它，所以 Pigeon 的 VM spec 也必须设置，同时传入 `--filecache-connstr`。在 scale 20 的 `pgbench -c 8 -T 300` 负载下，VM 从 500m/2 GiB 扩到上限 2 CPU/4 GiB，负载停止后三分钟内缩回 750m/3 GiB：24,632 个事务，0 失败，没有连接错误。还剩两个限制。harness 的 spec 没有 LFC（`neon.max_file_cache_size=0`），所以 `vm-monitor` 调整 LFC 没有生效（"actual = 0 MiB"）；LFC 调整需要在有 LFC 的配置下重跑。空闲时规格停在 250m 下限之上，原因是 TCG 的开销。镜像里的 `postgres_exporter` 警告 `/etc/postgres_exporter.yml` 为空（EOF），无害。
   - **A3** 已完成（2026-12-08，`caredai/neon-autoscaling` 分支 `k8s/v19` `b52e6714`，基于 `e2e/v19`），应维护者要求提前进行。按 `UPDATING-K8S.md` 将基线从 1.31 升级到 1.37：`k8s.io/*` v0.37.3（v0.37.4 的 staging 模块尚未发布）、controller-runtime v0.25.3、cert-manager v1.21.3、Go 1.26。调度器插件跟随调度框架迁到 `k8s.io/kube-scheduler/framework`（`CycleState`、`NodeInfo`、`PodInfo` 变成了接口）。NeonVM webhook 改用带类型的 `admission.Defaulter`/`Validator`，因为 controller-runtime 0.25 删除了无类型的接口。客户端和 CRD 已重新生成。cluster-autoscaler 补丁迁到 `cluster-autoscaler-release-1.37`（`841fe916`）；CA 的核心现在是独立模块 `sigs.k8s.io/cluster-autoscaler`，因此补丁打在该模块的 v0.0.0-k8s.v1.37.1 上，镜像构建时用打过补丁的副本替换这个依赖。构建、`golangci-lint`（现为 v2.14.0）、单元测试以及针对 1.37.0 API server 的 envtest 套件均通过；`TestNormalizeScoreRandomization` 在 1.31 基线上同样失败，Azure 计费上报测试需要构建容器内有 Docker daemon。controller-runtime 新的弃用项（`Result.Requeue`、`GetEventRecorderFor`、`scheme.Builder`）用 `nolint` 保留，因为替代接口会改变重排队退避或事件所需的 RBAC。在 k3s v1.37.3 的 k3d 集群上（主机和设置与 A1 相同）运行 kuttl e2e，发现依赖升级带来的两个回归，均已修复：controller-runtime 0.20 起，defaulting webhook 在对象没有变化时不再返回 patch，于是 `cpus: 0.25` 的 VM 被 int-or-string 的 MilliCPU schema 拒绝（`9e299615`，`DefaulterRemoveUnknownOrOmitableFields`）；prometheus/common 0.66 起，零值的 `expfmt.TextParser` 会 panic，autoscaler-agent 因此读不到负载（`2e163bff`）。修复后结果与 1.31 基线一致：通过的仍是那 8 个测试，失败的仍是那 6 个环境原因的测试。`swap` 的失败实际是因为断言用 macOS 主机 16 KiB 的页大小计算期望值，guest 的 swap 本身正确。`k8s/v19` 上的后续提交：`f1d3bdb4` 修复控制器对每台新 VM 都打印 "resource name may not be empty" 的问题（上游缺陷：patch 的是 Get 失败后留下的空 Pod，而不是刚创建的 Pod）；`s3` 改用 `rustfs/rustfs:1.0.7` 后通过（`4c48cd40`），`swap` 的断言改为从 guest 读取页大小（`e6d8ef0b`），因此 14 个测试通过 10 个，其余 4 个失败（三个 autoscaling 测试和 `default-values`）需要有 KVM 的主机。
3. **X4**：在 `pg_graphql` 和 `pg_jsonschema` 中建 `pg19` 分支，应用 PR #667 和 #111。已于 2026-12-08 完成（见上文 X4）。
4. **Q1**：在第一次推送前，禁用 `neon` 中需要自托管 runner 或 Neon secrets 的 workflow，避免任务一直排队。已于 2026-12-08 在 `wal/v19` 上完成（`aed7f9b91`）：28 个 workflow 去掉了 push、pull_request、pull_request_target、schedule 和 merge_group 触发器，保留 `workflow_dispatch`/`workflow_call`；`actionlint`、`cleanup-caches-by-a-branch` 和 `regenerate-pg-setting` 运行在 GitHub 托管的 runner 上，保留原有触发器。不含这个提交的分支（`main` 以及更早的 topic 分支）仍带着这些触发器，推送它们之前需要先在仓库层面关闭 Actions。~~建好本地回归容器~~ 已于 2026-12-07 完成：使用 Neon 的 `build-tools` 镜像，构建产物放在 Docker volume 中，命令写在 AGENTS.md。M3 时再评估自建服务器。
