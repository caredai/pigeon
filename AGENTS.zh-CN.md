# AGENTS.md

> [English](AGENTS.md) | **简体中文**

本文写给在本仓库工作的 AI 编码代理（也适用于人类开发者）。

## 项目

Pigeon 是一个用 Go 编写的单区域、多租户 **Serverless PostgreSQL 控制面**，构建在 Neon 数据面之上（pageserver、safekeeper、storage_controller、proxy、`compute_ctl`、NeonVM）。所有多租户相关的内容都归 Pigeon：项目、分支、端点、操作、计量，以及面向上游云平台的开放 API。存储和线协议归 Neon。Pigeon **只支持 PostgreSQL 19**。

当前状态（2026-12-07）：仓库里有设计文档和 Phase 0 的 Go 脚手架（`apps/server`、`libs/{proto,core,computeplan,pgident}`、`tools/nx-go`）。修改任何内容之前先读以下文档：

| 文档 | 用途 |
| :--- | :--- |
| [docs/architecture.zh-CN.md](docs/architecture.zh-CN.md) | 目标、工程规则、技术栈、仓库结构、领域模型，以及与 Neon 的集成契约（§5.1） |
| [docs/roadmap.zh-CN.md](docs/roadmap.zh-CN.md) | Phase 0–3，以及并行的 PG 19 工作流 |
| [docs/postgres-fork.zh-CN.md](docs/postgres-fork.zh-CN.md) | 为什么以及如何 fork PostgreSQL 和 Neon：补丁清单、修改工作流、验证闸门、扩展来源 |
| [docs/pg19-dev-plan.zh-CN.md](docs/pg19-dev-plan.zh-CN.md) | 任务级的 PG 19 移植计划（P/N/X/A/I/Q 任务，里程碑 M1–M4） |
| [docs/neon/](docs/neon/) | Neon 公开文档的总结（`postgres/`、`manage/`、`storage/`），来源列在 `SOURCES.md` |

## 工作区布局：同级仓库

Pigeon 依赖另外几个仓库。在 Pigeon 上工作的代理和工具都假定它们**检出在本仓库旁边，即上一层目录 `../` 中**，并且目录名必须与下面完全一致。文档和命令都用这些相对路径（`../neon`、`../neon-postgres` 等）引用它们。任务涉及 Neon、PostgreSQL、自动扩缩容或扩展时，到那里找代码。如果任务需要的仓库不存在，就克隆到约定的路径，不要放到别处。

```text
../                          # 本仓库的上一层目录
├── pigeon/                  # 本仓库
├── neon/                    # caredai/neon
├── neon-postgres/           # caredai/neon-postgres
├── neon-autoscaling/        # caredai/neon-autoscaling
├── pg_graphql/              # caredai/pg_graphql
├── pg_jsonschema/           # caredai/pg_jsonschema
└── h3-pg/                   # caredai/h3-pg
```

缺少某个仓库时，在本仓库根目录下执行：

```bash
git clone https://github.com/caredai/<repo>.git ../<repo>
```

各类任务需要哪些仓库：

- `neon` 和 `neon-postgres`：凡是涉及数据面、PostgreSQL 内核或 PG 19 移植的任务。
- `neon-autoscaling`：NeonVM 或自动扩缩容相关的任务。
- `pg_graphql`、`pg_jsonschema`、`h3-pg`：只在处理这些扩展时需要。
- Pigeon 自身的 Go 代码和文档不需要它们；但如需核实 Neon 的行为，就需要（见下文）。

| 仓库 | 上游 | 角色 | 默认分支 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `../neon` | `neondatabase/neon`（冻结在 `fa504217c`） | pageserver、safekeeper、storage_controller、proxy、`compute_ctl`、`pgxn/*` C 扩展、Compute 镜像（`compute/compute-node.Dockerfile`） | `main` | `main` 是我们的主分支（上游已不再更新）：v19 的工作都在上面，它的 `pigeon-ci` workflow 跑在 GitHub 免费 runner 上。`vendor/postgres-v*` 子模块**尚未初始化**，见下文 |
| `../neon-postgres` | `neondatabase/postgres` + postgresql.org（`upstream-pg` remote） | 带 Neon 补丁的 PostgreSQL 内核，每个大版本一个 `REL_<major>_STABLE_neon` 分支 | `main` | `main` 只列出活跃分支。PG 19 的工作放在 `REL_19_STABLE_neon` 分支（见 postgres-fork §3.1），它是我们的主线，其 `check-world` CI 跑在免费 runner 上 |
| `../neon-autoscaling` | `neondatabase/autoscaling` | NeonVM CRD/控制器、autoscaler-agent、调度器插件、`vm-builder` | `main` | 决定 Kubernetes 版本基线（目前为 1.37）。`main` 是我们的主分支，不是上游的镜像：我们的修改合入这里，它的 CI（`lints`、`test`、`pigeon-e2e`）跑在 GitHub 免费 runner 上 |
| `../pg_graphql`、`../pg_jsonschema` | `supabase/pg_graphql`、`supabase/pg_jsonschema` | 上游发版前需要我们打 PG 19 补丁的扩展 | `master` | 在 `pg19` 分支上工作，与上游的差异保持最小 |
| `../h3-pg` | `postgis/h3-pg` | H3 扩展 | `main` | 只做镜像：固定一个 commit，不带任何改动 |

`../` 下这里没列出的其他目录不在本仓库的工作范围内，动之前先询问。

同级仓库的规则：

- **它们都是我们的 fork，任务需要时可以修改。** 遵循 [postgres-fork](docs/postgres-fork.zh-CN.md) §3：
  - 准入原则：`neon` 里不放多租户控制逻辑；fork 只承载 PG 19 适配和缺陷修复。
  - 专题分支命名为 `<topic>/v19`。
  - 前移 Neon 的提交时用 `git cherry-pick -x`。
  - 我们自己的提交加 `[pigeon]` 前缀，每个内核修改都要登记补丁台账。
- **绝不推送到上游 remote**（`neondatabase/*`、`supabase/*`、`postgis/*`、postgresql.org）。`origin` 始终是 `caredai/*`。
- **源码优先于总结。** `docs/neon/` 只是 Neon 公开文档的总结。设计决策依赖 Neon 的行为时，要到 `../neon` 或 `../neon-autoscaling` 里核实，并在所更新的文档中注明文件（必要时注明 commit）。
- **`../neon` 的子模块**：`.gitmodules` 用的是相对地址 `../postgres.git`，但我们的 fork 不叫这个名字，所以解析不到。改为指向同级目录中的检出，不走网络：

  ```bash
  git -C ../neon config submodule.vendor/postgres-v17.url "$(cd ../neon-postgres && pwd)"
  git -C ../neon -c protocol.file.allow=always submodule update --init vendor/postgres-v17
  ```

  有两个要求：URL 必须是绝对路径；Git 默认禁止从本地路径克隆子模块，必须加 `protocol.file.allow=always`。`neon` 为 v17 固定的 commit 已经在 `../neon-postgres` 里（`REL_17_STABLE_neon` 分支）。v14–v16 即将删除（pg19-dev-plan 任务 N1），不要初始化它们。

### 本地构建容器

原本需要大规格 CI runner 的构建和测试，改在工作站上的 Linux 容器里运行（pg19-dev-plan Q1）。容器使用 Neon 自己的 `build-tools` 镜像，把上一层目录 `../` 挂载到 `/work`，所有构建产物写入 Docker volume `pigeon-pg19-build`，不会落到各仓库里。以下命令在本仓库根目录执行。x86 主机改用 `linux/amd64`。Docker 虚拟机至少分配 16 GB 内存。必须加 `--security-opt seccomp=unconfined`：Docker 25 起默认 seccomp 策略禁止 `io_uring`，而 pageserver 依赖它（否则其单元测试会直接 abort）。同样必须加 `--init`：它让 `tini` 成为 PID 1，负责回收孤儿进程。不加的话，退出的 PostgreSQL 和存储进程会变成僵尸进程，`neon_local` 报告它们“did not stop”，下一个测试因端口仍被占用而失败。`--dns 1.1.1.1` 用于主机上运行带 fake-IP DNS 的代理工具时：这类工具会把 `*.local.neon.build`（公网 DNS 解析为 `127.0.0.1`）解析到 `198.18.0.0/15` 网段，测试连接因此到不了本地 proxy。

```bash
docker pull --platform linux/arm64 ghcr.io/neondatabase/build-tools:pinned-bookworm
docker volume create pigeon-pg19-build
docker run -d --name pigeon-pg19-dev --platform linux/arm64 --init \
  --security-opt seccomp=unconfined --dns 1.1.1.1 \
  -v "$(cd .. && pwd)":/work -v pigeon-pg19-build:/build \
  -e CARGO_TARGET_DIR=/build/cargo-target -w /work \
  --user root --entrypoint sleep \
  ghcr.io/neondatabase/build-tools:pinned-bookworm infinity
docker exec pigeon-pg19-dev chown nonroot:nonroot /build
```

从 `../neon-postgres` 以 Neon 的 configure 参数做树外构建，然后跑内核回归测试：

```bash
docker exec -u nonroot pigeon-pg19-dev bash -lc '
  mkdir -p /build/pg19 && cd /build/pg19 &&
  /work/neon-postgres/configure --prefix=/build/pg_install/v19 \
    CFLAGS="-fsigned-char -O2 -g3" \
    --enable-debug --enable-depend --enable-tap-tests --with-openssl --with-libseccomp --with-icu \
    ICU_CFLAGS="-I/usr/local/icu/include -DU_STATIC_IMPLEMENTATION" \
    ICU_LIBS="-L/usr/local/icu/lib -L/usr/local/icu/lib64 -licui18n -licuuc -licudata -lstdc++ -Wl,-Bdynamic -lm" &&
  make -j"$(nproc)" -s COPT=-Werror world-bin && make -s install-world-bin && make -s check'
```

必须加 `--enable-depend`。Neon 的 release 参数里没有它；不加的话，改了头文件之后增量构建会把按不同结构体布局编译的目标文件链接在一起，回归测试随之崩溃，看起来却像真正的 bug。

TAP 测试（`--enable-tap-tests`，由 `make check-world` 运行）需要 Perl 模块 `IPC::Run`，`build-tools` 镜像里没有。每个容器装一次：

```bash
docker exec pigeon-pg19-dev bash -lc 'apt-get update -qq && apt-get install -y -qq libipc-run-perl'
```

完整测试在 `/build/pg19` 中用 `make -k -j8 -Otarget check-world` 运行。

在任务 N2 加入 v19 之前，`neon` 只构建 v17。需要先按上文初始化 v17 子模块：

```bash
docker exec -u nonroot -w /work/neon pigeon-pg19-dev bash -lc \
  'export POSTGRES_INSTALL_DIR=/build/neon/pg_install &&
   make -j"$(nproc)" -s BUILD_TYPE=release POSTGRES_VERSIONS=v17 BUILD_DIR=/build/neon \
     NEON_CARGO_ARTIFACT_TARGET_DIR=/build/cargo-target/release'
```

`POSTGRES_INSTALL_DIR` 必须 export，因为 Rust 构建脚本从环境变量读取它。`NEON_CARGO_ARTIFACT_TARGET_DIR` 必须与 `CARGO_TARGET_DIR` 一致，否则 `neon.so` 找不到 `libcommunicator.a`。截至 2026-12-07（`fa504217c`），这样只能构建 C 部分：PostgreSQL 和 `pgxn` 扩展。Rust 工作区仍写死了 v14–v17（`libs/postgres_ffi/build.rs`），要等任务 N1 完成后才能构建。

Neon 的构建在配置 PostgreSQL 时不带 `--enable-depend`。`vendor/postgres-v19` 换到另一个提交后，重新构建前要先运行 `make -C /build/neon/v19 clean`：否则嵌入版本串的对象文件不会重新编译，`postgres` 与 `initdb` 报告的提交不一致，`initdb` 会拒绝运行（2026-12-08）。

在 N1 分支 `trim/v17-only` 上（2026-12-07，`7c57ffd25`），整个工作区都能构建并运行测试。有两个 crate 要求构建产物位于仓库目录内：`libs/walproposer/build.rs` 从 `<repo>/build/walproposer-lib` 链接，部分单元测试查找 `<repo>/pg_install`。先建两个符号链接（两个路径都在 `.gitignore` 中），再运行 Rust 测试。`test_real_gcs` 需要真实的 bucket（`GCS_TEST_BUCKET`），因此排除：

```bash
docker exec -u nonroot pigeon-pg19-dev bash -lc \
  'ln -sfn /build/neon /work/neon/build && ln -sfn /build/neon/pg_install /work/neon/pg_install &&
   mkdir -p /build/neon/build && ln -sfn ../v17 /build/neon/build/v17 && ln -sfn ../v19 /build/neon/build/v19'
docker exec -u nonroot -w /work/neon pigeon-pg19-dev bash -lc \
  'export POSTGRES_INSTALL_DIR=/build/neon/pg_install CARGO_HOME=/build/cargo-home \
          LD_LIBRARY_PATH=/build/neon/pg_install/v17/lib &&
   cargo nextest run --workspace --features testing -E "not binary(test_real_gcs)"'
```

Python 回归测试（`test_runner/regress`）需要用带 `testing` feature 的 release 二进制：在上面的 `make` 命令中加上 `CARGO_BUILD_FLAGS="--locked --features testing"`（failpoint、proxy 的 `postgres` 认证后端和 `test_helper_*` 二进制都只在该 feature 下存在）。CI 还启用了 `rest_broker`，但它依赖闭源的 `subzero_core`，在公开仓库中无法编译。`test_pg_regress` 会在 `pg_install/../build/v<N>`（`v17`、`v19`）下查找 `pg_regress`，所以要一次性建好这些链接。Poetry 虚拟环境放在 volume 里，换新容器后仍可复用：

```bash
docker exec -u nonroot -w /work/neon pigeon-pg19-dev bash -lc \
  'export PATH=$HOME/.pyenv/shims:$PATH POETRY_VIRTUALENVS_PATH=/build/poetry-venvs \
          POETRY_CACHE_DIR=/build/poetry-cache NEON_BIN=/build/cargo-target/release \
          POSTGRES_DISTRIB_DIR=/build/neon/pg_install DEFAULT_PG_VERSION=17 BUILD_TYPE=release \
          TEST_OUTPUT=/build/test_output &&
   poetry install --no-root && ./scripts/pytest test_runner/regress -n6 --dist=loadgroup'
```

## 工程规则（适用于搭建后的 Go 代码）

这些规则来自 [architecture](docs/architecture.zh-CN.md) §1.3 和 §3.1；两边不一致时以该文档为准。

- Go 1.27+，所有二进制都用 `CGO_ENABLED=0` 编译。只有一个二进制 `cmd/pigeon`，以 `all` / `api` / `worker` 三种角色运行。
- 结构：`apps/server` 是唯一的组装根，`libs/*` 都是库。依赖方向由 `depguard` 强制：
  - `core` 不引入任何基础设施包。
  - 基础设施模块实现 `core` 定义的端口，彼此之间不互相引用。
  - 只有 `apps/server` 负责把它们组装起来。
- 契约优先：`libs/proto`（Protobuf edition 2023、Buf、Connect-Go、`protovalidate`）是外部 API 和计量载荷的唯一事实来源。
- 显式 SQL，不用 ORM：Atlas 管理 `libs/store/schema/` 中的 schema，查询用 `sqlc` + `pgx/v5`，主键用 UUIDv7。
- 所有改变数据面状态的写操作都是一个 `Operation`，由 River 执行，并且和业务写入在同一事务里入队。唯一的同步例外是 proxy 热路径（认证、唤醒）。
- 只有 `apps/server` 初始化 OTel SDK。控制面指标不得带 `project_id` / `branch_id` 标签。
- 验证：先执行一次 `pnpm install`，再运行 `pnpm nx affected -t build test lint tidy-check buf-lint`（全量用 `pnpm nx run-many -t …`）。`mise install` 安装锁定版本的工具链。每个模块也可以单独运行 `go test ./...` 和 `golangci-lint run`。修改 `.proto` 后，在 `libs/proto` 中运行 `buf generate` 并提交 `gen/` 与 `openapi/`（`buf-gen-check` 目标在二者漂移时失败）。修改 `libs/store/schema/schema.sql` 后，在 `libs/store` 中运行 `atlas migrate diff <name> --env local`（会启动一个临时的 `postgres:18` 容器）和 `sqlc generate`，并提交 `migrations/` 与 `db/`。store 的测试只在 `PIGEON_TEST_DATABASE_URL` 指向一个可写的 PostgreSQL 17/18 数据库时运行，每个测试使用独立的 schema。Valkey 相关测试（`libs/cache`，以及 `apps/server` 启动测试中的缓存总线）只在 `PIGEON_TEST_VALKEY_URL` 指向一个 Valkey 或 Redis 服务时运行，例如临时 `valkey/valkey:8` 容器的 `redis://127.0.0.1:6379`；未设置时，启动测试改用 PostgreSQL 总线。设置 `PIGEON_TEST_DOCKER=1` 且未给出 URL 时，`libs/dockertest` 会自行启动数据库和 Valkey：只使用本地已有的镜像（默认 `postgres:17` 与 `valkey/valkey:8`，可用 `PIGEON_TEST_POSTGRES_IMAGE` / `PIGEON_TEST_VALKEY_IMAGE` 改写；从不拉取），同一测试二进制内每个镜像共用一个容器，结束后删除。`apps/server` 启动测试仍只从 `PIGEON_TEST_VALKEY_URL` 取得 Valkey。`apps/server/Dockerfile` 在仓库根目录构建 `pigeon` 镜像，`deploy/compose/compose.yaml` 运行本地栈；用法见二者开头的注释。`apps/server/e2e` 在 `PIGEON_TEST_E2E=1` 时对该环境运行端到端闭环，否则跳过；运行命令见其包注释。

## 文档约定

- **双语文档。** 英文 `*.md` 为准。`*.zh-CN.md` 与之对应，**标题结构完全相同**（标题数量和顺序一致），表格、链接和代码也一致。修改时两份同步更新。
- 每份文档开头先放语言切换行（`> [English](….md) | **简体中文**`），再放一行由相对链接组成的 `> 相关文档：`。
- 一律使用绝对日期（`2026-12-07`），不要写"最近""下个月"。如果某个事实是对照源码或上游仓库核实过的，写明核实日期，并给出 commit 或 tag。
- 文档之间保持一致。改动 PG 版本策略、扩展状态或 Neon 契约时，通常要同时修改 `architecture`、`roadmap`、`postgres-fork` 和 `pg19-dev-plan`。
- 不要为了迎合 Pigeon 的设计去改 `docs/neon/**`。那些文件是 Neon 文档的总结；Pigeon 自己的结论写进设计文档。

## Git 与安全

- **每到一个合适的节点就提交**，不必等待要求：例如完成一处文档修改、前移完一组补丁、修好一个能编译通过的问题。本仓库和同级的 fork 仓库（在各自的专题分支上）都适用。未经要求不要推送。
- **直接在 `main` 上提交。** 本仓库不建功能分支，也不开 PR。（同级的 fork 仓库按 postgres-fork §3.1 的分支模型工作。）
- **不加 `Co-Authored-By:` 行**，提交信息和说明中也不加任何 AI 或工具署名行。此规则优先于工具的默认行为。
- 提交信息遵循 Conventional Commits，例如 `docs(neon): …`、`feat(control): …`。
- 绝不提交密钥、kubeconfig 或 `.env` 文件。
- 大规模网络下载之前先询问，例如把上游 PostgreSQL 分支抓取到 `../neon-postgres`。任何会创建云资源的操作也要先询问。
- 维护者使用中文交流；除非另有要求，用中文回复。代码、标识符和提交信息使用英文。
