# PostgreSQL 内核分支与修改工作流

> [English](postgres-fork.md) | **简体中文**

> 相关文档：[架构蓝图](architecture.zh-CN.md) · [实施路线图](roadmap.zh-CN.md) · [PG 19 开发计划](pg19-dev-plan.zh-CN.md) · [Neon Postgres 官方文档总结](neon/postgres/README.zh-CN.md)

本文档规定 Pigeon 如何维护自己的 PostgreSQL 内核分支（`neon-postgres` fork）以及配套的 `neon` fork：只支持哪个 PG 大版本、Neon 对 PostgreSQL 改了什么、我们修改内核时必须遵循的流程，以及将 `neon` + `neon-postgres` 推进到 PG 19 的可行性评估。

事实来源：`neon/docs/core_changes.md`（Neon 官方的内核修改清单）、`neon-postgres` 各 `REL_*_STABLE_neon` 分支的实际 diff、[Neon 文档总结](neon/postgres/07-postgres-guides/operations-and-compatibility.zh-CN.md)，以及两个上游仓库的分支状态（2026-12-07 核对）。

---

## 1. 决策与范围

- **对外只提供 PostgreSQL 19 一个大版本。** `caredai/neon-postgres` 新建并维护 `REL_19_STABLE_neon` 分支。`caredai/neon` 的 `vendor/` 下有 `postgres-v19` submodule，删除 v14–v16；`postgres-v17` 作为内部验证基线保留，不对外提供（2026-12-07 决定）。
- **项目的 `pg_version` 字段仍然保留**，当前只接受 `19`。这为将来引入 PG 20 留出余地：届时 Pigeon 需要同时运行两个大版本（Neon 不支持原地大版本升级，升级 = 新建项目 + 迁移数据），所以 neon 内部按版本分派的机制（宏、枚举、构建矩阵）**保留骨架、只启用 v19**，而不是把代码改写成“写死 19”。
- **两个 fork 都由我们自主维护。** 已核实：公开的 `neondatabase/neon` 停在 `fa504217c`（与我们的 fork 相同），从未集成 PG 18；`neondatabase/postgres` 的 `REL_18_STABLE_neon` 停在 2026-04（PG 18.2），没有 PG 19 分支。Neon 云上已于 2026-11-19 上线 PG 19.0，但相应代码没有公开。因此 PG 18/19 在 `neon` 一侧的适配全部需要我们自己完成，不能指望上游合并。
- **`neon` fork 不再是“极薄 fork”。** 它将承载 PG 19 适配这一大块改动（见 §4），架构文档中的 Thin-Fork 原则相应调整为“PG 版本适配 + 必要缺陷修复”。

## 2. Neon 对 PostgreSQL 的修改全景

### 2.1 三个修改层次

| 层次 | 位置 | 说明 | 我们的优先级 |
| :--- | :--- | :--- | :--- |
| **扩展与钩子** | `neon/pgxn/neon`（smgr 实现、LFC、预取、communicator、walproposer）、`pgxn/neon_rmgr`、`pgxn/neon_walredo`、`neon_utils` 等 | 通过 `shared_preload_libraries` 加载，绝大多数 Neon 逻辑在这里 | **首选**：任何新功能先尝试在扩展里实现 |
| **内核补丁** | `neon-postgres` 的 `REL_xx_STABLE_neon` 分支 | 为扩展开放钩子（smgr API、ProcessInterrupts 回调等）或改变无法通过钩子改变的行为 | 仅在扩展做不到时使用，且必须登记台账（§3.3） |
| **镜像与配置** | `neon/compute/compute-node.Dockerfile`、`compute_ctl` 生成的参数、Pigeon `computeplan` | 预装扩展、GUC 默认值（`fsync=off`、`synchronous_standby_names='walproposer'` 等） | 不涉及内核，按常规发布 |

### 2.2 内核补丁清单

规模（以 PG 18 为参照，`REL_18_STABLE_neon` 相对上游 `Stamp 18.2`）：103 个非合并提交，157 个文件 `+7606 / −632`，其中非测试文件 147 个 `+6401 / −627`；PG 17 为 149 个文件 `+6446 / −818`。改动量较大的文件包括 `smgr.c`、`xlog.c`、`xlogrecovery.c`、`xlogreader.c`、`bufmgr.c`、`heapam.c`、`nbtsearch.c`/`nbtinsert.c`/`nbtxlog.c`、`slru.c`、`pg_waldump.c`，以及新增的 `include/access/neon_xlog.h`（另有 `pgbench`、等待事件生成文件等非运行时改动）。

按 `core_changes.md` 分类：

| 补丁 | 作用于 | 破坏与原版 WAL 的兼容性 | 去除路径（Neon 自述） |
| :--- | :--- | :--- | :--- |
| 预取（顺序扫描等多处） | Compute | 否 | 依赖 v17 streaming read、v18 AIO 逐步替代 |
| 在 heap WAL 记录中加入 `t_cid` | Compute | **是** | 向上游提交，难度高 |
| 显式标记“不写 WAL 的索引构建”（GIN/GiST/SP-GiST，`smgr_start_unlogged_build` 等） | Compute | 否 | 向上游提交；pgvector 也需要同类改动 |
| 跟踪最后写入页 LSN（`SetLastWrittenPageLSN`） | Compute | 否 | 细粒度跟踪 PR 未合入 |
| 无需检查点记录即可启动（读取 `neon.signal`） | Compute | 否 | 暂无方案 |
| 关闭序列缓存（`SEQ_LOG_VALS 0`） | Compute | 否 | 可改为 GUC |
| smgr 接口对扩展开放（`smgrregister` 等，PG 18 起含 AIO 的 `smgr_startreadv`） | Compute | 否 | 已提交 commitfest，进展缓慢 |
| `smgropen()` 增加 `relpersistence` 参数 | Compute | 否 | 并入 smgr API 补丁 |
| 用 smgr 与 `dbsize_hook` 计算关系/库大小 | Compute | 否 | 向上游提交 |
| `XLogReadBufferForRedo` 只回放目标页 | WAL redo | 否 | 向上游提交 |
| `initdb` 的 `predefined_sysidentifier` | WAL redo / 灾备 | 否 | 可长期保留为独立补丁 |
| `pg_waldump` 忽略错误的选项 | 工具 | 否 | 可长期保留 |
| WAL 摄取反压（`ProcessInterrupts` 回调） | Compute | 否 | 向上游提交钩子 |
| SLRU 按需下载 | Compute | 否 | 暂无 |
| 全零页以单个“空洞”记录写 WAL（v16 起） | Compute | **是** | 寻找其他紧凑表示 |
| walproposer 在 checkpointer 之后关闭 | Compute | 否 | 重构 postmaster 状态机 |
| EXPLAIN 显示预取与 LFC 统计 | Compute | 否 | commitfest 4643 |
| 扩展按需下载 | Compute | 否 | 暂无 |
| 放开 `neon_superuser` 创建发布 | Compute | 否 | 上游细粒度权限 |
| 复制槽、复制快照、relmapper 文件写入 WAL | Compute | 否 | 后台 worker 周期写 WAL |
| `XLogWaitForReplayOf()` | 只读副本 | 否 | — |

两项 **WAL 格式不兼容**（`t_cid`、全零页空洞）意味着 Neon 生成的 WAL 不能被原版 PostgreSQL 回放：pageserver 的 WAL 解码与 WAL redo 都必须使用同一 fork 构建的代码，原版 `pg_waldump` 也无法解析。任何新的内核补丁若改变 WAL 格式，都必须同步修改 `neon` 中的 Rust WAL 解码器。

### 2.3 对用户可见的行为差异

来自 [Neon 兼容性文档总结](neon/postgres/07-postgres-guides/operations-and-compatibility.zh-CN.md)，这些是内核补丁与平台配置共同造成的产品语义，Pigeon 必须保持一致并写入 API 文档：

- 无 OS 与真正的 `superuser` 权限，API 创建的角色加入 `neon_superuser`；只能安装平台支持的扩展。
- 不支持表空间（`CREATE TABLESPACE` 报错）与 `track_commit_timestamp`。
- 未写 WAL 的表与临时表位于 Compute 本地盘，重启或挂起后丢失，容量受 `max(20 GiB, 15 GiB × max_cu)` 限制。
- 挂起会丢弃会话状态与累计统计（`pg_stat_*` 不持久化）。
- 关键默认值：`fsync=off`、`wal_level=replica`（开启逻辑复制后为 `logical`）、`synchronous_standby_names='walproposer'`、`hot_standby=off`、`password_encryption=scram-sha-256`、`superuser_reserved_connections=7`。
- 只支持每个大版本的**最新小版本**，不允许跳过或降级小版本；小版本在 Compute 下次重启时生效。
- PG 19 专有：预加载 `pg_plan_advice`（支持 `EXPLAIN (PLAN_ADVICE)`）；`pg_stash_advice` 的建议在 Compute 重启后**尚不持久**；截至 2026-12-02，PG 19 上尚缺 `anon`、`h3`/`h3_postgis`、`pg_graphql`、`pg_partman`、`pg_repack`、`pg_session_jwt`、`timescaledb` 等扩展，因此 Neon 的数据脱敏与 Data API 都不支持 PG 19。这是 Neon 云上的状态；上游就绪度与 Pigeon 的做法见 §2.4。

### 2.4 扩展来源与 PG 19 就绪度

2026-12-07 核对了三处：`neondatabase` GitHub 组织的仓库、各扩展上游，以及 `neon/compute/compute-node.Dockerfile`。Neon 自己维护的扩展很少，大多数是**上游发布包加上 `neon/compute/patches/` 里的小补丁**构建出来的。`neondatabase/*` 下同名的 fork（`postgresql_anonymizer`、`pg_graphql`、`pg_jsonschema`、`pg_tiktoken`）并不是 Neon 构建所用的来源，而且已经停滞：代码停在 2024–2025 年，用 pgrx 0.11–0.16，最多支持到 PG 18。不要以它们为基础。

| 扩展 | neon 构建所用来源 | 上游 PG 19 状态 | Pigeon 做法 |
|---|---|---|---|
| `pg_session_jwt` | `neondatabase/pg_session_jwt`，Neon 自有仓库（Apache-2.0）；neon 固定在 v0.3.1 | `main`（`137bbd39fb`，2026-11-30）已基于 pgrx 0.19.5 加入 `pg19` feature。最新 tag v0.5.0 不含 PG 19。未合并的 PR #59 正迁到 pgrx 0.20.1 | **直接使用**：先固定 `main` 的 commit，等首个含 PG 19 的 release tag 后切换。无需 fork |
| `anon` | dalibo 上游 `gitlab.com/dalibo/postgresql_anonymizer`，加上 `compute/patches/anon_v2.patch`（约 140 行 SQL）。补丁把 `anon` schema 和 `anon.transparent_dynamic_masking` 参数授权给 `neon.privileged_role_name`，并调整 `anon.init` | 3.4.0（2026-12-04）已基于 pgrx 0.19.3 提供 `pg19` feature | **直接使用**：升级到 3.4.0，并在我们的 neon fork 中 rebase `anon_v2.patch`。无需 fork。Neon 把 `anon` 列在 `neon.unstable_extensions` 中，保留这一限制 |
| `pg_tiktoken` | `kelvich/pg_tiktoken`，固定到某个 commit | `main`（`99cb61d1f6`）已基于 pgrx 0.19.2 支持 `pg19` | **直接使用**：固定 commit。无需 fork |
| `pg_repack` | `reorg/pg_repack`，加上 `compute/patches/pg_repack.patch` | PR #483 "Support for postgresql 19" 已于 2026-05-01 合并，但最新 tag `ver_1.5.3`（2025-10）早于它 | 在下一个 release 前固定一个 `master` commit。无需 fork |
| `timescaledb` | `timescale/timescaledb` 发布包 | `main` 已接受 PG 16–19（PR #11126）。发布版 2.32.2 只支持 PG 15–18，PG 19 预计在 2.33.0 | 等 2.33.0；固定 `main` 只用于测试。无需 fork |
| `pg_partman` | `pgpartman/pg_partman` v5.1.0 | v5.5.1（2026-11-17）的 CI 覆盖 PG 14–18，没有声明支持 PG 19 | 先在 PG 19 上编译并跑回归测试；这个扩展主要是 PL/pgSQL 加一个后台 worker。只有确实需要改 C 代码时才 fork |
| `pg_graphql` | `supabase/pg_graphql` v1.5.9，加上 `compute/patches/pg_graphql.patch`（只改测试期望） | v1.6.3 最多支持 PG 18。未合并的 PR #667 基于 pgrx 0.20.1 加入 PG 19 | **需要 fork** `supabase/pg_graphql`，在上游发版前携带 PR #667 |
| `pg_jsonschema` | `supabase/pg_jsonschema` v0.3.3 | v0.3.4 最多支持 PG 18。未合并的 PR #111 基于 pgrx 0.20.1 加入 PG 19 | **需要 fork** `supabase/pg_jsonschema`，携带 PR #111 |
| `h3` / `h3_postgis` | `zachasme/h3-pg` v4.1.3。项目已迁到 `postgis/h3-pg` | `main` 自 2026-06-30（`7b3f547`）起在 CI 中测试 PG 19。最新发布版 v4.5.0（2026-06-08）早于这次提交 | 通过我们的 fork `caredai/h3-pg` 固定 `main` 上的一个 commit，无需自行移植。`h3_postgis` 还要求 PostGIS 已支持 PG 19 |

结论：

- **Phase 3 不再被扩展卡住。** `pg_session_jwt`（Neon 自有仓库）和 `anon`（dalibo 上游）都已支持 PG 19，各自只需在我们 neon fork 的 `compute-node.Dockerfile` 里升级版本。Neon 云上这两项在 PG 19 仍显示缺失，只是因为它还没上线这些版本。
- **不进 v19 镜像**（2026-12-08 决定）。Pigeon 只支持 PG 19，没有需要继续可用的旧安装。因此 Neon 已弃用或禁止新安装的扩展不为 v19 构建：`plv8`（连同 `plcoffee`、`plls`）、`pgrag`（`rag`，也是 vendored `onnxruntime` 的唯一使用者）、`pg_mooncake`、`pg_ivm`。这些扩展在 Dockerfile 中都不加 v19 分支，也不进能力集。`pg_search`（在 Neon 上不可用）和 `pg_duckdb`（Dockerfile 中有构建阶段，但不在 Neon 的扩展目录中）暂缓：现在不为 v19 构建，以后再决定是否加入（Neon 扩展目录的摘要见 [extensions-catalog §1.5](neon/postgres/06-extensions-and-ai/extensions-catalog.zh-CN.md)）。
- **PostGIS 3.7 拆分**（2026-12-08 对照 PostGIS 3.7.0 的 `NEWS`、#6052 和 #6053 核对）。`address_standardizer` 和 `postgis_tiger_geocoder` 已不再属于 PostGIS，分别移到了 `postgis/address_standardizer` 和 `git.osgeo.org/postgis/postgis_tiger_geocoder`。v19 镜像暂不提供它们；如要加入，需要在 Dockerfile 中为这两个仓库各建构建阶段，与 capability set 一起决定。
- **pgrx 工具链**：这些 Rust 扩展在 PG 19 上用的是 pgrx 0.19.2–0.19.5，而未合并的 PR（#59、#667、#111）正在迁往 0.20.1。按扩展分别建 pgrx 构建 stage，沿用 neon Dockerfile 的现有做法，不要强求全局统一一个 pgrx 版本。
- **需要 fork 到我们组织下的仓库**：
  - 必需：`supabase/pg_graphql` 和 `supabase/pg_jsonschema`。从这两个上游 fork，不要用停滞的 `neondatabase/*` 副本。
  - 已经 fork：`caredai/h3-pg`（来自 `postgis/h3-pg`），只用来镜像固定的 commit，不带任何改动。
  - 其余扩展都不需要 fork。
- **使用方式**：
  - 在 neon fork 的 `compute/compute-node.Dockerfile` 中按 tag 或 commit 固定每个扩展，并校验 sha256。
  - 扩展补丁放在 `compute/patches/`。
  - 每次变更固定版本都要过 §3.5 的扩展闸门。
  - 上游一发布 release tag，就从固定 commit 切回 tag。

## 3. 修改工作流

### 3.1 仓库与分支模型

```text
postgresql.org (upstream)          neondatabase/postgres (只读参考)
   REL_19_STABLE  ──merge──▶  caredai/neon-postgres  REL_19_STABLE_neon  ◀── 我们的补丁
                                          │ submodule（.gitmodules branch = REL_19_STABLE_neon）
                                          ▼
                              caredai/neon  vendor/postgres-v19 + vendor/revisions.json {"v19": ["19.x", "<sha>"]}
                                          │ 构建 compute 镜像 / walredo 二进制
                                          ▼
                              Pigeon images/compute-node（BUILD_TAG）→ 维护窗口滚动重启
```

- `neon-postgres` 配置两个远端：`upstream-pg`（`https://git.postgresql.org/git/postgresql.git` 或其 GitHub 镜像）与 `neon-upstream`（`neondatabase/postgres`，仅用于挑拣 Neon 后续公开的修复）。
- 长期分支只有 `REL_19_STABLE_neon`。功能开发在 `<topic>/v19` 分支上进行，经评审后合入。
- 与 Neon 保持一致：上游小版本用 **merge** 合入（不 rebase），保证 submodule 指针引用的提交永远可达。
- 每个上线的小版本打标签 `REL_19_<minor>_neon`（例如 `REL_19_1_neon`），`neon` 的 `vendor/revisions.json` 记录版本号与提交 SHA。

### 3.2 修改准入原则

按以下顺序寻找实现方式，只有前一种不可行时才进入下一种：

1. **Pigeon 控制面**：通过 GUC 默认值、ComputeSpec、`compute_ctl` 行为解决。
2. **`neon` 扩展**：在 `pgxn/neon*` 中利用已有钩子实现。
3. **在内核中增加钩子**：只开放一个通用钩子，逻辑仍放在扩展中（Neon 的 smgr、`ProcessInterrupts` 回调都属于这种）。
4. **直接修改内核行为**：最后手段。

额外硬性要求：

- **改变 WAL 记录格式的补丁**必须同时修改 `neon` 的 Rust WAL 解码器（`postgres_ffi` / `wal_decoder` / pageserver `walingest`）并补充回放测试，否则 pageserver 会错误重建页面。
- **影响 WAL redo 的补丁**必须在 seccomp 沙箱下的 walredo 进程中验证。
- 补丁应尽量小、集中在少数文件、以 `/* Neon: ... */` 或 `/* Pigeon: ... */` 注释标出，降低每次合并上游时的冲突。

### 3.3 补丁台账

- 在 `caredai/neon` 中维护 `docs/core_changes.md`（沿用 Neon 的格式），每个补丁一节：涉及文件、要解决的问题、是否破坏 WAL 兼容、作用于 Compute 还是 WAL redo、去除路径。
- Pigeon 新增的补丁在标题前加 `[pigeon]` 前缀；提交信息使用 `pigeon: <summary>`，便于在合并上游时识别和重放。
- 每个补丁都应有一个“向上游提交”的判断：有通用价值的（如 smgr API、`ProcessInterrupts` 钩子）记录对应的 commitfest 链接。

### 3.4 上游小版本合并流程

PostgreSQL 至少每季度发布一次小版本（2 月 / 5 月 / 8 月 / 11 月），另有针对严重 CVE 的临时发布。Neon 的实际节奏是当天到 5 天内上线；Pigeon 的目标是 **7 天内**，CVE **72 小时内**。

1. `git fetch upstream-pg` 后在 `merge/19.x` 分支上执行 `git merge REL_19_x`（发布标签）。
2. 解决冲突。冲突集中的文件（`smgr.c`、`xlog*.c`、`bufmgr.c`、`heapam.c`、`slru.c`）由熟悉补丁的成员处理，并逐条对照台账确认补丁仍然完整。
3. 运行 §3.5 的验证闸门。
4. 合入 `REL_19_STABLE_neon`，打 `REL_19_x_neon` 标签。
5. 在 `neon` fork 中更新 submodule 与 `vendor/revisions.json`，必要时调整 `postgres_ffi` 常量（如 `XLOG_PAGE_MAGIC`、控制文件版本）。
6. 构建新的 compute 镜像与 walredo 二进制，同步发布 pageserver（pageserver 自带的 walredo 必须能回放新版 Compute 产生的 WAL）。
7. Pigeon 记录新镜像版本，Compute 在下次唤醒时自动使用；常驻 Compute 由维护窗口机制在 28 天内滚动重启（架构 §4.4）。CVE 修复可缩短为立即滚动重启。

### 3.5 验证闸门

| 闸门 | 内容 |
| :--- | :--- |
| 编译 | 内核 `make world` + `neon` 全量构建（含 `pgxn/*` 与 Rust 工作区），`-Werror` |
| PG 原生回归 | `make check-world` 中与 Neon 相关的子集；已知差异（如 `fsync`、表空间）登记为预期输出 |
| Neon 测试 | `test_runner` 中的回归、`pg_regress` over Neon、walredo、分支/PITR、只读副本、逻辑复制测试 |
| WAL 兼容 | 用新内核生成 WAL，确认 pageserver 解码与 redo 得到的页面与 Compute 一致；**所有在线 pageserver 在 Compute 升级前完成升级** |
| 扩展矩阵 | 镜像中每个扩展在 PG 19 上 `CREATE EXTENSION` 与其自带测试通过；更新 API 能力集 |
| 性能 | pgbench / 摄取基准与上一版本对比，回退超过阈值即阻断 |

### 3.6 PG 大版本策略

- 当前只做 PG 19。PG 20（预计 2027 年第 4 季度）发布后，按本文 §4 的方法评估移植，并在 `pg_version` 中增加 `20`；PG 19 的支持期以上游 5 年 EOL 为上限。
- 大版本移植始终从**上一个 `_neon` 分支逐个提交前移**（forward-port），而不是从头重写；每个补丁对照台账判断是保留、改写还是因上游已有等价能力而删除。

---

## 4. PG 19 可行性评估

### 4.1 现状（2026-12-07 核对）

| 项 | 事实 |
| :--- | :--- |
| 上游 PostgreSQL | 19.0 于 2026-11-19 发布；`neon-postgres` 本地尚未获取上游 `REL_19_STABLE`，需新增 `upstream-pg` 远端 |
| `neon-postgres` | 最新的 Neon 分支为 `REL_18_STABLE_neon`（PG 18.2，2026-04），无 PG 19 分支；上游 `neondatabase/postgres` 同样停在此处 |
| `neon` | `vendor/` 只有 v14–v17（submodule 未检出），`POSTGRES_VERSIONS = v17 v16 v15 v14`；**完全没有 PG 18 适配**，唯一相关分支 `prep_pg18_perf_validation` 只改了 CI 基准 |
| 已被验证的可行性 | Neon 云上 PG 19 已于发布当天上线，说明架构上可行；但对应代码未公开 |

因此我们面对的是 **`neon` 一侧跨两个大版本（17 → 19）的适配**，`neon-postgres` 一侧则有 PG 18 的补丁集可作为前移基础。

### 4.2 `neon` 中与 PG 版本耦合的位置

约 134 个文件显式引用 v14–v17。分类如下：

- **构建与 CI**：`Makefile`（`POSTGRES_VERSIONS`，`walproposer-lib` 与 `neon-pgindent` 写死 v17）、`postgres.mk`（通用循环）、`.gitmodules`、`vendor/revisions.json`、根 `Dockerfile`、`compute/compute-node.Dockerfile`（约 15 个按 `PG_VERSION` 分支的 `case`，未知版本会直接失败）、`compute/patches/` 下按版本的 contrib / `pg_stat_statements` / `pg_hint_plan` / `pgaudit` 补丁、`.github/workflows` 中的版本矩阵。
- **Rust FFI 与 WAL 解码**：
  - `libs/postgres_ffi/build.rs` 用 bindgen 从各版本头文件生成绑定（`XLOG_PAGE_MAGIC`、`ControlFileData`、`XLogRecord` 等自动得到）。
  - 其余均为手写：`lib.rs` 中 4 个版本列表宏、`pg_constants_vNN.rs`、`walrecord.rs` 中逐版本的 WAL 记录结构、`libs/wal_decoder/src/decoder.rs` 的逐版本 match 分支。
  - `libs/postgres_versioninfo` 的 `PgVersionId` 只接受 `140000..180000`，必须放宽；`libs/walproposer/build.rs` 写死 `v17`。
- **pageserver / safekeeper / compute_tools**：
  - `walingest.rs` 的版本区间 `PG14..=PG17` 与若干 `>= PG17` 分支。
  - `basebackup.rs` 的数据目录布局。
  - 多处直接 `use postgres_ffi::v14::…`。
  - walredo 只需在 `pg_install/v19` 下放好二进制。
  - `compute_tools/extension_server.rs` 解析 `"14".."17"`。
- **C 扩展 `pgxn/`**：
  - 24 个文件共 123 处版本条件编译，最集中的是 `pagestore_smgr.c`（28 处）、`neon_walredo/walredoproc.c`（19）、`inmem_smgr.c`（15）、`walproposer_pg.c`（15）。
  - 两类必然出错的点：`neon_rmgr_decode.c` 使用 `== 16` / `== 17` 精确匹配，v19 会静默缺失解码逻辑；`neon_pgversioncompat.h` 无条件定义 `INT64_HEX_FORMAT`，与 PG 18+ 头文件冲突。
- **测试**：`test_runner` 的 `PgVersion` 枚举、`DEFAULT_PG_VERSION`、约 31 处 `skip_on_postgres` / `run_only_on_postgres`、按版本命名的兼容性快照、pageserver 中基于 PG14 的测试夹具（`short_v14_redo.page` 等）。

### 4.3 工作量拆解

| 工作包 | 内容 | 难度 | 估算（熟悉 PG 内核 / Rust 的工程师人周） |
| :--- | :--- | :--- | :--- |
| A. 内核分支 | 以 `REL_18_STABLE_neon` 的约 100 个提交为基础，逐个前移到上游 `REL_19_STABLE`，解决 smgr、xlog、bufmgr、AIO 相关冲突，更新台账 | 高 | 3–5 |
| B. Rust FFI 与解码 | 新增 v19 绑定与 `pg_constants_v19.rs`；逐条核对 PG 18、19 的 WAL 记录格式变化（heap、xact、dbase、checkpoint、SLRU、neon rmgr）并更新 `walrecord.rs` / `decoder.rs` / `walingest.rs`；放宽 `PgVersionId` | 高 | 3–6 |
| C. C 扩展 | `pagestore_smgr.c` 适配 PG 18+ 的 smgr 接口（含 AIO 的 `smgr_startreadv`）及预取 / communicator 协作；walproposer、`neon_walredo` 的 `inmem_smgr`、`neon_rmgr` 解码、兼容头修复 | **最高** | 4–8 |
| D. Compute 镜像 | `compute-node.Dockerfile` 新增 v19 分支、各扩展版本选择与补丁移植；PG 19 上缺失的扩展需等待上游或自行移植 | 中 | 2–4 |
| E. 删除 v14–v16 | 把 `v14::` / `v16::` 引用改指 v17、替换测试夹具、精简 CI 矩阵（已在 pg19-dev-plan N1 完成）。v17 作为验证基线保留 | 低 | 1–2 |
| F. 测试与稳定 | `test_runner` 全量、WAL 回放一致性、分支 / PITR / 副本 / 逻辑复制、性能基准 | 中 | 4–6 |

合计约 **17–31 人周**。按 2–3 名工程师并行，约 **3–5 个月**可以达到“功能正确、可内测”的状态，性能（AIO 预取）与扩展覆盖还需持续投入。删除 v14–v16 不会带来数据兼容问题：我们没有存量租户，pageserver / safekeeper 持久化状态中的旧版本号不会出现。

### 4.4 主要风险

1. **AIO 与 smgr 集成（PG 18 引入）**：PG 18 把读路径改为异步 I/O，Neon 内核分支已经对扩展开放了 `smgr_startreadv`，但 `pgxn/neon` 中对应的实现从未公开。这是关键路径上最大的未知数。缓解：先以 `io_method=sync` 与同步实现保证正确性，再逐步接入 AIO 与预取。
2. **WAL 格式变化未被发现**：pageserver 用 Rust 解码 WAL 并决定写入哪些页面，漏掉 PG 18/19 的记录格式变化会导致页面**静默损坏**。缓解：逐个核对 `src/include/access/*_xlog.h` 在 17 → 19 间的 diff；建立“Compute 页面 vs pageserver 重建页面”的逐页比对测试。
3. **没有上游可合并**：Neon 后续的修复不会公开，小版本合并、CVE 跟进、PG 20 移植的成本全部由我们承担（§3.4）。
4. **扩展缺口**：截至 2026-12-02，Neon 云上的 PG 19 仍缺这些扩展，但上游已基本跟上（§2.4）。`anon` 3.4.0 和 `pg_session_jwt` 的 `main` 都已支持 PG 19，所以 Phase 3 的前置条件只剩升级版本。`pg_graphql` 和 `pg_jsonschema` 需要我们 fork 后携带各自未合并的 PG 19 PR，`timescaledb` 等 2.33.0，`h3` 在下一次发版前需要固定 `main` 上的 commit。剩余风险：pgrx 从 0.19 迁到 0.20 带来的变动，以及生产环境固定在未发布的 commit 上。
5. **人才**：A、B、C 三个工作包都需要同时熟悉 PostgreSQL 存储 / WAL 内部机制与 Neon 架构的工程师，这是比工时更紧的约束。

### 4.5 结论与建议路径

**结论：可行，但这是一项内核级工程，不是 thin fork 的小改动。** Neon 已在生产中证明 PG 19 可以跑在这套架构上；内核侧有 PG 18 补丁集可以前移；真正的难点在 `neon` 一侧，需要一次性补上从未公开的 PG 18 适配（AIO / smgr）与 PG 19 的增量。

建议按以下里程碑推进，并且**不让 Pigeon 控制面开发阻塞在移植上**：

1. **开发期基线用 v17。** Pigeon Phase 1a/1b 先在现有 v17 上打通全链路（v17 仅作开发与 CI 基线，不对外提供），与 PG 19 移植并行。之后 v17 继续作为验证基线保留。
2. **M1 — 内核分支可编译**：获取上游 `REL_19_STABLE`，完成工作包 A；`neon-postgres` 在 PG 19 上通过原生回归测试（Neon 预期差异除外）。
3. **M2 — `neon` 双版本并存（v17 + v19）**：完成工作包 B、C（同步 I/O），`test_runner` 核心用例在 v19 上通过，WAL 逐页比对测试通过。
4. **M3 — 镜像与性能**：完成工作包 D 与 AIO / 预取性能，基准不低于 v17。
5. **M4 — 对外只提供 v19**：完成工作包 E，把 v19 设为默认版本，v17 作为内部验证基线保留；Pigeon 在 GA 前切换为只接受 `pg_version = 19`。

任务级拆解、排期和负责人见 [PG 19 开发计划](pg19-dev-plan.zh-CN.md)。

中间不需要发布 PG 18：PG 18 的补丁集只作为前移参照，`neon` 侧直接针对 PG 19 的头文件与行为适配。
