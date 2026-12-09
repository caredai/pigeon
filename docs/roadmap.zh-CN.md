# Pigeon 实施路线图与功能对齐

> [English](roadmap.md) | **简体中文**

> 相关文档：[架构蓝图](architecture.zh-CN.md) · [PostgreSQL 内核分支与修改工作流](postgres-fork.zh-CN.md) · [PG 19 开发计划](pg19-dev-plan.zh-CN.md) · [Neon Postgres 官方文档总结](neon/postgres/README.zh-CN.md) · [Neon 平台管理与运维文档总结](neon/manage/README.zh-CN.md)

本文档对照 [docs/neon/postgres](neon/postgres/README.zh-CN.md) 与 [docs/neon/manage](neon/manage/README.zh-CN.md) 梳理开源 `neon` + `neon-autoscaling` 的功能缺口，并将 Pigeon 的开发拆分为可落地的阶段性里程碑。

---

## 1. 功能缺口总览（对照 Neon 官方文档）

| 能力领域 | `neon` + `neon-autoscaling` 现状 | Pigeon 的职责 |
| :--- | :--- | :--- |
| **核心存储与 WAL**（`pageserver`、`safekeeper`、`storage_controller`、`storage_broker`） | 已内置 | 通过 `libs/neon` 对接，不改核心逻辑。 |
| **协议代理与连接池**（`proxy`、Compute 内 PgBouncer） | 已内置（依赖控制面实现 `cplane-v1` HTTP 协议；Proxy 不含 PgBouncer 路由逻辑） | 在 `apps/server/internal/hook` 实现 `get_endpoint_access_control`、`wake_compute`、`endpoints/{id}/jwks` 与标准错误体（`reason` 决定 Proxy 重试行为）；`-pooler` 端点返回 `6432`；经 Valkey 频道 `neondb-proxy-ws-updates` 主动失效 Proxy 缓存（架构 §5.1）。 |
| **控制面 Operation 与并发控制** | 缺失（属闭源云控制面） | 所有异步变更落为 `Operation`，同项目/分支冲突变更返回 `423 Locked`；Operation 兼作系统审计日志（架构 §4.3）。 |
| **在线垂直扩缩容**（`neon-autoscaling` / NeonVM） | 已内置（需 CRD 编排与特定标签/注解） | 在 `libs/runtime/neonvm` 管理 `VirtualMachine` CRD：autoscaling 标签、`bounds` 与 `billing-endpoint-id` 注解、`autoscale-scheduler`、`extraNetIP` 路由、`targetRevision` 确认；CU 定义与 autoscaler-agent `scaling.computeUnit` 对齐；> 16 CU 固定规格。 |
| **Scale-to-Zero 生命周期** | 部分具备（`compute_ctl` 提供 `last_active` 并内置 walsender/订阅/autovacuum 豁免；Proxy 可发唤醒；autoscaling 与 `compute_ctl` 都不会自行挂起） | 轮询 `/status.last_active` 执行 `suspend_timeout_seconds`（`0`/`-1`/60–604800）语义，经 `/terminate?mode=fast` + 删除 NeonVM 挂起，generation/`compute_id` 防竞态与并发活跃 Compute 准入控制。 |
| **CU 动态参数公式** | 缺失（`compute_ctl` 与镜像都不计算 `max_connections` 等；仅 vm-monitor 按内存设置 LFC） | 在 `libs/computeplan` 实现纯函数公式并写入 ComputeSpec（`cluster.settings`、`pgbouncer_settings`、`neon.max_file_cache_size`、临时盘），区分 `/configure` 热加载与需重启参数（架构 §4.2）。 |
| **计算镜像更新与维护窗口** | 缺失（属闭源云控制面） | 跟踪镜像版本与运行时长，在 `maintenance_window` 内滚动重启超过 28 天未重启的 Compute，提前发事件并在重启后预热缓存。 |
| **高级分支与 PITR**（Instant Restore、Reset from Parent、TTL、归档、受保护分支、Schema-only、Time Travel） | 仅有底层 Timeline 原语（Branch/Bootstrap 建 Timeline、`archival_config`、`detach_ancestor`、`get_lsn_by_timestamp` + LSN 租约）；**无 restore/swap API、无 Schema-only 支持** | Branch 与 Timeline 解耦、统一 Restore 原语（新建 Timeline + 指针切换），在 `libs/control` 实现原子编排状态机，在 `libs/jobs` 实现周期守护任务；显式下发 `pitr_interval`（pageserver 默认 7 天）。 |
| **项目删除恢复** | 缺失 | 7 天软删除窗口 + 延迟清理任务（清理与 `RecoverProject` API 已于 2026-12-08 实现）。 |
| **只读副本与逻辑复制护栏** | 仅有底层原语 | 副本启动时从主节点同步参数，主节点 `max_cu` 变化时滚动重启副本；单向开启 `wal_level=logical`；40 小时非活跃复制槽清理；子分支自动清除继承的 `pg_subscription`。 |
| **用量计量与出站推送** | pageserver（存储/历史）、proxy（流量）、autoscaler-agent（`effective_compute_seconds`）均可推送 `{"events":[...]}`，失败批次直接丢弃；缺聚合与对外推送 | 幂等接收三路推送（重复事件返回 `2xx`），vCPU 秒折算 CU 秒，proxy 事件按 `endpoint_id` 补全项目，区分根/子分支存储与历史，开启各组件对象存储备份用于对账，经 River + `libs/webhooks` 推送。 |
| **租户可观测性** | Compute 内有 `sql_exporter`、`postgres_exporter`、`pgbouncer_exporter`（无 node_exporter）；日志可经 `logs_export_host` 发往 rsyslog；缺按租户路由 | 独立租户遥测管线，按项目导出指标与日志，补齐主机级指标来源，与控制面指标物理隔离（架构 §4.6）。 |
| **PG 19 内核与托管扩展** | `neon/vendor` 只有 PG 14.18 / 15.13 / 16.9 / 17.5，**没有任何 PG 18/19 适配**；`neon-postgres` 最新为 `REL_18_STABLE_neon`（18.2）；上游 Neon 的 PG 18/19 代码未公开 | Pigeon **只支持 PG 19**：在 `neon-postgres` 建立 `REL_19_STABLE_neon`，在 `neon` 中完成 v19 适配并删除 v14–v17；在 `images/` 复用上游 Dockerfile 构建 PG 19 镜像与远程扩展包（`{base}/{BUILD_TAG}/{arch}/19/extensions/{ext}.tar.zst`），多数扩展的上游已支持 PG 19（`anon` 3.4.0、`pg_session_jwt` 的 `main`、`pg_repack` 的 `master`），只需升级版本；`pg_graphql` 与 `pg_jsonschema` 需要 fork 后携带各自的 PG 19 PR（见 [postgres-fork §2.4](postgres-fork.zh-CN.md)）。 |
| **上层平台与独立 BaaS**（账号、计费、Console、SQL Editor、Managed Auth、AI Gateway、Realtime Live SQL、Lakebase Search） | 不属核心数据库引擎 | 账号/计费/Console 归属上层云平台；Data API（托管 PostgREST）规划在 Phase 3。 |

---

## 2. 分阶段实施路线图

### Phase 0 — 工程脚手架与工具链底座

- 初始化 `go.work`、`mise.toml`、`nx.json`、`package.json`、`pnpm-workspace.yaml`、`tools/nx-go/` 与 `.golangci.yml`（配置 `depguard` 依赖边界）。
- 搭建 `libs/proto`（`edition = "2023"`、Opaque API、`buf lint`、`protovalidate`），验证 `pnpm nx affected -t build test lint tidy-check buf-lint`。
- 核实并锁定 Connect-Go 的大版本与模块路径；评估“多模块 + Nx”与“单模块 + `internal` 包”的维护成本并定案。
- 2026-12-07 状态：以上三项已完成。选定多模块 + Nx；Connect-Go 锁定为 `connectrpc.com/connect` v1.21.1；`libs/computeplan`、`libs/pgident` 以及 `libs/core` 中的 `Operation` 状态机已提前落地，`apps/server` 提供 `/healthz` 与 `/readyz`。`pnpm nx run-many` 下所有目标通过。
- 搭建 `libs/dockertest` 与 `deploy/compose/`，本地一键拉起 `pigeon + neon`（`pageserver`、`safekeeper`、`storage_controller`、`proxy`、Valkey、RustFS）测试栈。
  - 2026-12-08 状态：`libs/dockertest`（只用标准库，基于 Docker Engine API）为受门控的集成测试提供 PostgreSQL 与 Valkey：取自 `PIGEON_TEST_*_URL`，或在 `PIGEON_TEST_DOCKER=1` 时由本地镜像启动容器；从不拉取镜像。`apps/server/Dockerfile` 构建静态（`CGO_ENABLED=0`）的 `pigeon`，基于 `scratch`，以 UID 65532 运行。`deploy/compose/compose.yaml` 编排 Pigeon（Docker Compute 运行时）、元数据 PostgreSQL、Valkey、RustFS（S3；2026-12-08 之前为 MinIO）、Atlas 迁移、`storage_broker`、`storage_controller`（2026-12-08 之前为 `--dev`，此后为严格 JWT 鉴权；见 Phase 1a）、一个 pageserver、三个 safekeeper（2026-12-08 之前为一个；拓扑见 Phase 1a）与 Proxy（`*.localtest.me` 自签名 TLS）。每个镜像都由变量选择（`NEON_IMAGE`、各服务的 `*_IMAGE`、`COMPUTE_IMAGE` / `COMPUTE_TAG`、`PIGEON_IMAGE`），`compose.yaml` 头部给出从 `../neon` 构建 `neon` 镜像与 v19 Compute 镜像的 `docker build` 命令（或用 `deploy/compose/neon-local/build.sh` 打包本地构建容器已编译好的二进制），环境以 `--pull never` 启动。`apps/server/e2e`（由 `PIGEON_TEST_E2E=1` 门控；本地缺少镜像时跳过，用 `dockertest.MissingImages` 检查）在运行中的环境上执行 Phase 1a 闭环：创建项目，经 Proxy 连接并执行 SQL，创建分支并查询，测量分支创建 p95，等待缩容到零，再次唤醒。运行命令见其包注释。2026-12-08 在 arm64 上对两种拓扑均已通过，`neon:local` 由构建容器的产物打包（`../neon` `wal/v19`），Compute 为 X1 镜像（`pigeon/compute-node-v19`，全部扩展）：经 Proxy 唤醒，WAL 写入 storage_controller 放置的三个 safekeeper，20 次分支创建 p95 为 157 ms（上限 1 s），缩容到零，冷唤醒 2.4 s。首次运行发现三个缺陷，均已修复：Compute spec 缺少 Neon 控制面从 `compute/manifest.yaml` 取得的默认设置（`shared_preload_libraries` 中没有 `neon`，`listen_addresses` 仅为 localhost；`libs/neon/computespec` 现将其合并在用户设置之下，按项目的 PostgreSQL 版本选择 manifest 的 `per_version` 条目，19 因 manifest 未列出而使用 17 的条目）；Pigeon 可能在 storage_controller 将 pageserver 标记为 active 之前启动（创建租户返回 409）；测试经主机 DNS 解析 `*.localtest.me`（现直接连接 127.0.0.1，仅以 SNI 发送名称）。
- 锁定 Neon 兼容基线（`neon` @ `fa504217c`、`neon-autoscaling` @ `a4bce09e`，见架构 §5.1），录制 `cplane-v1`、storcon 回调、ComputeSpec 拉取与三路计量推送的请求/响应样例作为契约测试夹具；此前标为“待确认”的 Proxy 缓存失效、计量载荷、按时间戳查 LSN 三项已对照源码核实。
- 建立 PostgreSQL 内核分支工作流（[内核分支文档](postgres-fork.zh-CN.md) §3）：为 `neon-postgres` 添加 `upstream-pg` 远端、建立补丁台账；开发与 CI 暂以 v17 为基线（不对外提供），PG 19 移植作为并行工作流推进（见下文）。

### Phase 1a — 本地闭环与数据模型定型

**目标**：在 Docker 运行时上跑通“创建项目 → 经 `neon proxy` 连接并唤醒 Compute → 执行 SQL → 秒级分支 → 空闲自动挂起”，并一次性定型后期难以修改的数据模型。

- **数据模型**（`libs/core` & `libs/store`，Atlas + `sqlc`）：
  - `projects`（含 `pg_version`、`deleted_at`）、`branches` 与 `timelines` 分表（`branches.current_timeline_id`）、`endpoints`（含 `generation`、镜像版本、最近启动时间）、`roles`（分支级，仅存 SCRAM 校验值）、`databases`、`ip_allow_rules`、`idempotency_keys`、`operations`。
  - 配置三层：`ProjectLimits` / `ProjectDefaults` / `EndpointSettings`。
  - Compute 事件流水（启动、挂起、CU 分配变化），供 Phase 2 计量回放，避免后期无法回填。
- `libs/computeplan` & `libs/pgident`：CU 上下限/跨度/固定规格校验、`suspend_timeout_seconds` 取值规则、PG 参数公式与需重启参数分类、LSN 与连接串/Endpoint 主机名构造。
- `libs/neon`：`storage_controller`（EdDSA JWT）、pageserver 透传、`compute_ctl` 客户端及 ComputeSpec 构造器（含 `pgbouncer_settings` 覆盖与 SCRAM 校验值透传）。
- `libs/runtime/docker`：实现 `ComputeRuntime`。
- `libs/control`、`libs/jobs`（River）、`libs/cache`、`libs/crypto`：
  - Operation 模型、资源锁与冲突矩阵；支持 `Idempotency-Key` 的 Project / Branch / Endpoint CRUD。
  - Proxy `cplane-v1` 回调：`get_endpoint_access_control`（SCRAM 校验值、IP 白名单、冻结以错误体表达）、同步 `wake_compute` + singleflight（`-pooler` → `6432`）、`endpoints/{id}/jwks`；Valkey 发布 Proxy 失效消息，并复用于跨副本缓存失效。
  - `compute_ctl` Spec 拉取接口 `/compute/api/v2/computes/{compute_id}/spec` 与 `/configure` 推送。
  - `storage_controller` 回调（`notify-attach`、`notify-safekeepers`，冲突时返回 `423`）。
    - 2026-12-08 状态：在 `--topology storcon` 下提供 `notify-attach`（架构 §5.1 第 2 项）。放置信息按分片存入 `tenant_shards`，pageserver 地址从 storcon 的节点注册表查得；Compute spec 从中取得 pageserver，发生迁移时在同一事务中为该 Tenant 的每个运行中 Compute（包括只读副本）调度 `apply_config`。重复请求不产生任何操作，回调在提交后返回 `200`，不因冲突返回 `423`。Bearer token 是静态共享密钥（`PIGEON_STORCON_HOOK_TOKEN`）。compose 环境默认运行由 storcon 驱动的放置（2026-12-08）：`--topology storcon`，storcon 带 `--timelines-onto-safekeepers` 调用 Pigeon 的回调，三个位于不同区域的 safekeeper 由一次性的 `storcon-init` 服务注册并激活；`compose.static.yaml` 保留静态拓扑。e2e 测试检查 Compute 是否使用 storcon 为其 timeline 放置的 safekeeper。自 2026-12-08 起，该环境也像生产环境一样启用 JWT 鉴权（架构 §5.1 第 4 项）：storcon 以严格模式运行，不带 `--dev`；pageserver 与 safekeeper 校验由 Pigeon 密钥签发的 token；一次性的 `auth-init` 服务用新增的 `pigeon token` 命令从 `secrets/signing-key.pem` 派生公钥与各服务的 token；每个 Compute spec 都带 tenant scope 的 `storage_auth_token`（`--storage-auth`）；e2e 测试用同一把密钥为其 storcon 调用签名。2026-12-08 已端到端运行（`apps/server/e2e`，见 Phase 0）。同一测试在 Compute 运行时创建并删除一个角色：`apply_config` 到达 `compute_ctl` `/configure`，Proxy 无需重启 Compute 即接受新角色，删除后的角色被拒绝（2026-12-08，两种拓扑）。pageserver 迁移后的 `apply_config`（带新地址的 `notify-attach`）仍未在真实 storcon 上运行：compose 只有一个 pageserver。`notify-safekeepers` 以同样方式提供：集合及其代数按 timeline 存入 `timeline_safekeepers`，更新的代数为该 timeline 上运行中的 Compute 调度 `apply_config`，Compute spec 从中取得 `safekeeper_connstrings` 与 `safekeepers_generation`；重复请求与更旧的代数不产生任何操作。当 storcon 把 timeline 放到 safekeeper 上时（`--timelines-onto-safekeepers`），timeline 创建（`create_timeline`、`restore_branch`）会记录最初的 safekeeper，取自 storcon 已存的成员配置，而非创建响应（重试时响应可能有误）；据此 Pigeon 支持该参数，前提是满足架构 §5.1 第 2 项中的部署条件，2026-12-08 端到端测试已在真实 storcon 上启用它并通过。`import_complete` 仍未实现：它报告的是 Pigeon 从不发起的导入（架构 §5.1 第 2 项）。
  - Scale-to-Zero 周期任务（轮询 `/status.last_active`、`/terminate?mode=fast`、generation/`compute_id` 防竞态）。
  - 2026-12-08 状态：项目删除已端到端打通。`DeleteProject` 立即挂起 Compute；7 天窗口过后，周期任务 `project_purge` 依次调度 `suspend_project` 与 `delete_tenant`，后者删除租户（重试时 storcon 返回 `404` 视为完成）并保留墓碑（架构 §4.1）。周期任务 `stuck_operations` 把 30 分钟未变化且 River 任务已消失或已结束的 Operation 置为失败，使其释放锁（架构 §4.3）。`RecoverProject` 在 7 天内且清理之前撤销项目删除，不恢复其 Compute；`RestartEndpoint` 按请求调度 `restart_compute`；`UpdateEndpoint` 在需重启的参数变化时已自动调度它（架构 §4.1、§4.2、§4.4）。周期任务 `branch_expiry` 经 `DeleteBranch` 路径删除过期分支，并跳过已删除的项目（架构 §4.1）。
- `apps/server`：单二进制（`all`/`api`/`worker`）、Connect-Go + Vanguard REST、API Key 鉴权与 OpenTelemetry 装配。
  - 2026-12-08 状态：三种角色的单二进制、Connect-Go（Connect、gRPC、gRPC-Web）、按 `google.api.http` 路径提供的 Vanguard REST 与静态 API Key 已完成（架构 §5.2）。OpenTelemetry 的 trace 与 metric 已装配，包括数据面 hook（架构 §4.6）；OpenAPI 文档已生成并有漂移检查（`buf-gen-check`）；日志以 JSON 写入 stderr，span 内带 `trace_id`/`span_id`，并在 `OTEL_LOGS_EXPORTER` 或端点要求时经 `otelslog` 导出。

**退出标准**：compose 环境下端到端测试通过；分支创建 p95 < 1 s（不含 Compute 启动）；唤醒并发压测无重复启动；挂起/唤醒竞态用 `testing/synctest` 覆盖。

2026-12-08 状态：四条退出标准均已由测试覆盖（架构 §4.4）。compose 上的端到端测试：`apps/server/e2e` 已在 arm64 上以 v19 Compute 镜像通过两种拓扑（见 Phase 0）。分支创建 p95：20 个不带 Endpoint 的分支，从 `CreateBranch` 到其 Operation 完成，首次为 157 ms，其后三次为 133–568 ms（568 ms 时主机上另有一套 Neon 环境在运行）（上限 1 s）。无重复启动：在 compose 上，20 个并发连接（`PIGEON_E2E_WAKE_CONNS`）经真实 Proxy 连向已挂起的 Endpoint；Proxy 的 `wake_compute` 锁默认关闭，因此每个连接都可能调用 Pigeon；所有连接落在同一个 PostgreSQL 实例上（`pg_postmaster_start_time` 相同），Docker 事件显示该 Endpoint 的容器只创建一次、启动一次，每个连接耗时约 2.4 s。这只针对一个 `api` 副本；跨副本由 `TestConcurrentWakeAcrossReplicas` 覆盖：向三个共享同一数据库与缓存总线的 `api` 副本成批并发发出 60 个 `wake_compute` 调用，后端为假运行时，运行时每批只创建一个 Compute。两者都不是生产规模的压测。挂起/唤醒竞态：`libs/control` 中的 `testing/synctest` 测试覆盖缩容到零与被替换的 Compute、挂起期间的唤醒、重启与唤醒竞争，以及 terminate 的 `compute_id` 不一致。它们发现 `restart_compute` 期间的唤醒会在旧 Compute 终止前启动新 Compute，现已修复。

### Phase 1b — 生产运行时与部署

**目标**：在 Kubernetes + NeonVM 上达到可生产运行的单 Region 控制面。

- `libs/runtime/neonvm`：NeonVM CRD + Informer、CU 上下限、临时盘容量（按 `computeplan` 公式）、热迁移状态处理；autoscaling 标签与 `bounds`/`billing-endpoint-id` 注解、`schedulerName: autoscale-scheduler`、以 `extraNetIP` 作为唤醒地址、`targetRevision` 确认变更。
  - 状态 2026-12-08：`libs/runtime/neonvm` 用 client-go 动态客户端（`vm.neon.tech/v1`）实现 `ComputeRuntime`，由 `--runtime neonvm` 选用。只有自动伸缩的 endpoint 才带 autoscaling 标签和 `bounds` 注解（固定规格与 min = max 都不带），另设 `billing-endpoint-id` 注解、`autoscale-scheduler`、按 CU 上下限的 CPU 和 1 GiB 内存槽、按 `computeplan` 临时盘公式设定容量并启用配额的 `emptyDisk`、`AUTOSCALING=true`（不设则 `compute_ctl` 不启动 vm-monitor，A2 测试中发现），开启 overlay 网络时唤醒地址取 `extraNetIP`。同一 `compute_id` 重复启动是幂等的，旧 VM 会被替换；`Migrating` 视为运行中。单元测试基于 fake 动态客户端；设置 `PIGEON_TEST_NEONVM_KUBECONFIG` 和 `PIGEON_TEST_NEONVM_IMAGE` 时，`TestNeonVMCluster` 在真实集群上运行；2026-12-08 在 A1 的 k3d 集群（三个节点，Kubernetes 1.31，OrbStack）上通过，`pigeon/vm-compute-node-v19:local` 的 VM 在 11 秒内进入 `running`（kubeconfig 需指向 `127.0.0.1`：k3d 写入的是 `0.0.0.0`，OrbStack 对其返回 "Not Found"）。自 2026-12-08 起，读取来自按命名空间、只覆盖本实例 VM（标签 `pigeon.instance`）的 Informer，由进程启动并在对外服务前完成同步（超时 30 秒）；写入仍走 API server，运行时刚写过的 VM 或缓存中没有的 VM 会从 API server 读取，直到 Informer 送达该版本（read-your-writes；architecture §5.1 第 5 项）。`ComputeRuntime.ResizeCompute` 在线修改运行中计算的上下限：NeonVM 在 VM 创建时的范围内改写 `bounds` 注解（webhook 不允许修改 `cpus`/`memorySlots` 的 `min`/`max`），超出该范围或固定规格 VM 返回 `ErrRestartRequired`；`apply_config` 调用它，遇到 `ErrRestartRequired` 时改为重启计算。Pigeon 从不写 `spec.targetRevision`，它属于 autoscaler-agent；当实际使用的资源落在新上下限内且 `status.currentRevision` 等于 `spec.targetRevision` 时，视为调整已确认（`ComputeInstance.Resizing`）。`Scaling` 与 `PreMigrating` 现在也视为运行中。`TestNeonVMCluster` 覆盖这两项：2026-12-08 在同一 k3d 集群（arm64，无 KVM，`PIGEON_TEST_NEONVM_CPU_SCALING_MODE=SysfsScaling`，因为 QEMU 的 arm64 机型不支持 CPU 热插拔，控制器默认的 `QmpScaling` 会一直无法完成调和）上，开启缓存后 VM 16 秒进入运行，从 0.25–1 CU 调整到 0.5–1 CU 由 autoscaler-agent 完成扩容并在 1.5 秒内确认（revision 1，`memorySlots.use` 为 2），超出 VM 范围的上限返回 `ErrRestartRequired`。未完成：`--runtime neonvm` 还没有设置 `cpuScalingMode` 的参数（arm64 集群需给控制器设置 `--default-cpu-scaling-mode=SysfsScaling`）；vm-monitor 拒绝的缩容会让计算一直处于 `Resizing`，目前没有流程等待它；按上下限判定是否重启的规则（`computeplan.RequiresRestart`）会让每次 `max_cu` 变更都重启（它会改变 `neon.max_file_cache_size`），因此在线调整只发生在不改变需重启参数的 `min_cu` 变更上。
- autoscaler-agent 配置：`scaling.computeUnit` 与 `computeplan` 的 CU 定义一致，计费端点指向 Pigeon（同时作为 Phase 2 计量的 CU 数据源）。
- `endpoint_storage` 部署与 ComputeSpec 预热参数（`autoprewarm`、`offload_lfc_interval_seconds`）。
  - 状态 2026-12-08：设置 `--endpoint-storage-addr` 后，主 Compute 的 spec 带 `autoprewarm`、`offload_lfc_interval_seconds`（`--lfc-offload-interval`，默认 5 分钟）、`endpoint_storage_addr`，以及限定到其租户、timeline 和 endpoint 的 EdDSA `endpoint_storage_token`；只读副本不带。`delete_tenant` 同时删除该租户在 `endpoint_storage` 中的对象（`--endpoint-storage-url`，默认 `http://<addr>`）。尚未对真实的 `endpoint_storage` 运行：compose 没有部署它。
- 并发活跃 Compute 准入控制（`max_active_computes`）。
  - 状态 2026-12-08：已在 Phase 1a 完成（`libs/control`，启动路径在项目锁下占用名额）；`ProjectLimits` 校验同样已完成。
- **Kubernetes 版本风险**：neon-autoscaling 基线曾锁定 1.31，已超出上游社区支持期，生产集群只能依赖托管云厂商的延长支持。Phase 1b 内需定案：等待上游 autoscaling 升级，或在 fork 中按其 `UPDATING-K8S.md` 自行升级（`go.mod`、调度器插件、cluster-autoscaler 补丁），并为升级建立 kind/k3d 回归测试。
  - 状态 2026-12-08：已定案并完成：在 fork 中升级到 1.37（`caredai/neon-autoscaling` 分支 `k8s/v19`，`b52e6714`；architecture §6、pg19-dev-plan A3）。构建、lint、单元测试以及针对 1.37.0 API server 的 envtest 套件均通过；k3d 回归测试（k3s v1.37.3 上的 kuttl）发现两个依赖回归，修复后结果与 1.31 基线一致。
- mTLS/JWKS 鉴权；`ProjectLimits` 全量字段校验。
  - 2026-12-08 状态：完成（architecture §5.2 第 2、3 项）。公开 API 可以使用独立监听（`--api-addr`），开启 TLS 与客户端证书校验（`--api-tls-cert-file`、`--api-tls-key-file`、`--api-client-ca-file`；文件变化时重新加载），并在静态 Key 之外接受按外部 JWKS 校验的平台 JWT（`--jwt-jwks-url` 或 `--jwt-jwks-file`；EdDSA、RS256、ES256；`iss`、`aud`、`region_id`、`exp`/`iat` 不超过 `--jwt-max-ttl`；遇到未知 `kid` 时刷新，每 30 秒最多一次；可选的 RFC 8705 证书绑定），静态 Key 优先校验；幂等键按 `iss` + `sub` 隔离。Helm chart 提供这两部分配置（`api.tls`、`api.jwt`）。`ProjectLimits` 的每个字段都在 core 中校验，不依赖服务端设置的规则也写入了 protovalidate。未完成：每个 Region 一个签发者，没有按主体的项目授权，`storage_quota_bytes` 尚未执行（需要第 2 阶段的存储计量），chart 的 TLS 与 JWT 取值尚未在集群上安装验证。
- `deploy/helm/pigeon` & `deploy/helm/neon`：生产级 Kubernetes Helm Charts（Kubernetes 版本跟随 neon-autoscaling 基线，当前 1.37；含 Valkey 高可用、`neonvm-vxlan-controller` + Multus、`generic-device-plugin`、出站 NAT IP 规划）。
  - 状态 2026-12-08：两个 Chart 都已完成（architecture §6）。`deploy/helm/pigeon` 把 `api`/`worker` 部署为两个独立的 Deployment，包含 pre-upgrade 迁移 Job（先 Atlas 后 River）、API/hooks/metering 三个 Service、metering 的 NetworkPolicy、NeonVM RBAC，ServiceMonitor 可选。它已安装到 k3d 集群（Kubernetes 1.31.6）上，验证了迁移 Job、探针、令牌鉴权、NetworkPolicy（由 Cilium 执行）和 RBAC。`deploy/helm/neon` 包含 storage controller、按可用区划分的 pageserver 和 safekeeper、proxy、broker、`endpoint_storage` 和 autoscaler-agent 的 ConfigMap；它在同一集群上用本地镜像成功注册了一个 pageserver 和三个 safekeeper（本地镜像不含 `endpoint_storage`，因此没有运行它）。NeonVM、Multus、`neonvm-vxlan-controller` 和 `generic-device-plugin` 仍直接使用 neon-autoscaling 的渲染清单，出站 NAT IP 规划写在 neon Chart 的 README 中。高可用 Valkey 只按 URL 引用，没有打包进 Chart。未完成：没有通过这两个 Chart 启动 Compute；ServiceMonitor 只做了渲染，没有应用（测试集群没有 Prometheus Operator）；storage controller 和 broker 都只有一个副本。

**退出标准**：冷启动唤醒 p99 达到数百毫秒级目标（Phase 1b 内定具体值）；控制面 `api` 副本滚动升级期间 Proxy 鉴权不中断；冻结后 Proxy 鉴权在秒级内全部拒绝。

### Phase 2 — 高级分支编排、计量推送与运维生命周期

**目标**：对齐 Neon 核心数据库工作流与日常运维能力，具备完整的上层云平台计费集成能力。

- **高级分支状态机**（基于统一 `RestoreBranch` 原语）：
  - **Instant Restore & Reset from Parent**（存储层无 restore API：经 `get_lsn_by_timestamp?with_lease=true` 解析目标 LSN → 新建 Timeline → 切换 `current_timeline_id` → 重启 Compute；需成为独立根时调用 `detach_ancestor`；保持原 Branch ID / Endpoint / 连接串不变；`preserve_under_name` 规则；子分支迁移到备份分支；根分支身份变化；恢复时清理复制槽）。2026-12-08 状态：从分支自身、其父分支或其他分支按 LSN、时间戳（经 storcon 调用 `get_lsn_by_timestamp`）或 HEAD 的 `RestoreBranch` 以及 `ResetBranch` 已完成，包括备份分支、子分支迁移、恢复失败时会被跳过的 Compute 重启、TTL 重算、创建前在每个 shard 上为分支点获取的租约，以及删除失败的恢复与删除遗留在存储中的 Timeline 的 `timeline_reaper` 扫描（架构 §4.1、§4.3），以及让恢复到自身历史的根分支仍为根分支的 `detach_ancestor`（`v2` 行为），分支或恢复所得 Timeline 上的 Compute 会删除继承的订阅；删除继承的复制槽尚未完成（架构 §4.1）。
  - **Time Travel 临时只读端点**：0.5 CU 临时分支与只读 Compute，30 秒无活动自动销毁，不出现在分支列表、不产生租户遥测但计入 CU 用量；作为恢复前确认目标时间点的前置能力（从 Phase 3 提前）。Proxy 已将 `neon_lsn`/`neon_timestamp` 透传为 `wake_compute` 的 `options`，Pigeon 据此启动 `Static(lsn)` 模式 Compute 并返回其地址，`WRONG_LSN_OR_TIMESTAMP` 用于超出历史窗口的请求。已完成（2026-12-08），但不创建临时分支：在端点所在分支的 Timeline 上启动 `Static(lsn)` Compute，空闲 30 秒后回收（architecture §4.4）；其 CU 用量计入端点（2026-12-08：autoscaler-agent 以运行时键 `<endpoint>-tt-<12 位十六进制>` 上报，接收时映射回端点），按项目的上限尚未实现。
  - **受保护分支**：禁止删除/重置/过期，豁免归档，可选在子分支重新生成密码；IP 白名单可选“仅作用于受保护分支”。状态 2026-12-08：已完成。删除、过期和从父分支重置都会被拒绝；从其他分支恢复需要 `preserve_under_name`；`protected_branches_only` 把 IP 白名单规则限定在受保护分支；开启 `Project.protected_child_passwords` 后，受保护分支的子分支继承的角色会获得新密码，由 `CreateBranchResponse.role_passwords` 返回一次。
  - **Branch Expiration（TTL）** 定时清理，最长 30 天，Reset 后按 `ttl_interval_seconds` 重算。2026-12-08 状态：过期扫描已完成（`branch_expiry`，架构 §4.1），每次恢复与重置都会按 TTL 重算 `expires_at`（`Branch.RenewExpiry`）。
  - **Branch Archiving** 自动归档（14 天/24 小时与未归档数量上限、受保护分支与有运行 Compute 的分支豁免、首次访问自动触发祖先链 Unarchive）。状态 2026-12-08：已完成（architecture §4.1），只是达到未归档分支上限时拒绝新建分支，而不是立即归档。
  - **Schema-only 分支**（存储层无原生支持：编排 `pg_dump --schema-only` → Bootstrap 模式建独立根 Timeline → 导入 Schema；单分支存储上限）。2026-12-08 状态：已完成（architecture §4.1）。带 `init_source = INIT_SOURCE_SCHEMA_ONLY` 的 `CreateBranch` 调度 `create_timeline`（Bootstrap）和 `create_schema_only_branch`，后者通过源 compute 的 `compute_ctl /database_schema` 导出每个数据库，并以每次尝试使用新密码的临时超级用户导入新分支；`max_schema_only_branch_bytes` 设置 `neon.max_cluster_size`。未完成：Pigeon 不管理的角色和数据库不复制，订阅和统计被跳过，部分加载的分支在删除前保持禁用，API 不返回源分支，新的上限从下一次 compute 启动起生效。
- **只读副本与逻辑复制护栏**：
  - 副本启动时同步 `max_connections`、`max_prepared_transactions`、`max_locks_per_transaction`、`max_wal_senders`、`max_worker_processes`；主节点 `max_cu` 变化时滚动重启副本。状态 2026-12-08：已完成。副本的 spec 把这些参数提高到该分支读写端点会得到的值（`computeplan.ApplyReplicaFloor`，在 `loadConfig` 中），主节点的变更改动了其中任一参数时，`UpdateEndpoint` 在同一事务中为该分支的副本调度 `restart_compute`。
  - 项目级 `wal_level=logical` 单向开关（触发全项目滚动重启 Operation）、40 小时非活跃逻辑复制槽自动清理、子分支启动前自动清理继承的 `pg_subscription`。状态 2026-12-08：开关已完成。`UpdateProjectRequest.enable_logical_replication` 置位 `Project.logical_replication`，之后不会再变回 false（存储层取 `logical_replication OR` 新值）；该项目的每个 Compute spec 都带 `wal_level=logical`，开启时在同一事务中为每个端点调度 `restart_compute`（项目处于 Suspended 时不调度）。订阅清理已完成（见 architecture §4.1）。复制槽清理使用 PostgreSQL 的 `idle_replication_slot_timeout=40h`（与 Neon 的差异见 architecture §4.2）；同时覆盖已挂起 Compute 的控制面清理未完成。
- **用量计量与出站推送**：
  - `libs/metering` + `libs/webhooks`：幂等接收 pageserver、proxy、autoscaler-agent 三路推送（proxy 端点无鉴权头，需网络隔离；开启对象存储备份对账）；按固定时间窗口聚合 `compute_cu_seconds`（`effective_compute_seconds` ÷ 每 CU vCPU 数）、`root_storage_bytes`、`child_storage_bytes`、`history_bytes`、`data_transfer_bytes`，以及 Operation 与生命周期事件，通过 River 事务入队 + Standard Webhooks 幂等推送。用量部分已完成（2026-12-08，architecture §5.1 第 6 项与 §5.2 第 4 项）：`--metering-addr` 提供三路推送路径，样本按 `(source, idempotency_key)` 去重并在 `usage_samples` 中解析到项目，`usage_aggregator` 与 `webhook_sender` 周期任务把它们变成签名的 `usage.batch` 消息（`pigeon.metering.v1.UsageBatch`），带重试地推送到 `--webhook-url`。时间窗口按接收时间而非固定时钟划分。Operation 状态变更以 `operation.status` webhook 推送，以 Operation 执行的生命周期变更也由此覆盖。维护通知以 `maintenance.scheduled` 推送（2026-12-08）。Docker 运行时的计算用量由 worker 的 `compute_usage` 任务上报，Time Travel Compute 在两种运行时上都计入其端点（2026-12-08）。尚未完成：与对象存储备份的对账，以及 compose 中的 webhook 接收端。
- **运维生命周期**：
  - 计算镜像版本管理、`maintenance_window` 与 `maintenance_scheduled_for`、28 天阈值滚动重启、提前事件通知、重启后缓存预热。2026-12-08 状态：已完成（architecture §4.4）。每次启动都记录 `endpoints.image_version`；`maintenance` 周期任务把在旧镜像上已运行 `--maintenance-after`（28 天）且不超过 16 CU 的 Compute 安排进项目的 `maintenance_window`（默认 `--maintenance-window 1-7 03:00-04:00`，UTC），提前至少 `--maintenance-notice`（24 小时）设置 `maintenance_scheduled_for` 并发送 `maintenance.scheduled` webhook，再在窗口内以 `restart_compute` 重启它们；错过的窗口会重新调度。重启后的预热在配置了 `endpoint_storage` 时使用它。尚未完成：窗口外的紧急维护，以及对 16 CU 以上 Compute 的逐个通知。
  - 项目 7 天软删除与恢复。2026-12-08 状态：软删除与 7 天后的清理已完成（Phase 1a）；恢复（`RecoverProject`）也已完成。
  - 租户遥测管线（抓取 `sql_exporter`/`postgres_exporter`/`pgbouncer_exporter`，日志经 `logs_export_host` 汇入 Collector，按项目路由导出；支持慢查询日志阈值等受限 `pg_settings`）。2026-12-08 状态：OTLP/HTTP 部分已完成（architecture §4.6）。`TelemetryService` 为每个项目保存导出配置，请求头以信封加密存储；worker 的 `tenant_metrics` 任务从 `compute_ctl`、`sql_exporter`、`postgres_exporter` 与 `pgbouncer_exporter` 抓取白名单内的指标族，`logs_export_host` 指向的 syslog 接收端（仅 NeonVM）按项目转发 Postgres 日志；`Endpoint.pg_settings` 设置白名单内的日志参数，包括 `auto_explain`。失败的导出按退避重试，并保存在按项目划分的有界内存缓冲中（2026-12-08）。未完成：Datadog 与 gRPC 导出器、NeonVM `extraNetwork` 下的来源 IP、Docker 运行时、限速、syslog TLS 与 compose 端到端测试。
- **扩展镜像与远程扩展包（`images/`）**：
  - 复用 neon `compute/compute-node.Dockerfile`，为 PG 19 自动化构建核心扩展（`pgvector`、`postgis`、`pg_cron`、`wal2json`、`pg_stat_statements`，以及 `anon` 3.4.0、`pg_session_jwt`、`pg_repack`、`pg_partman`；来源与固定版本见 [postgres-fork §2.4](postgres-fork.zh-CN.md)），由 API 暴露当前可用的扩展集。

### Phase 3 — 扩展工作流与数据面增值能力

- **数据脱敏工作流（Data Anonymization）**：基于 `anon` 扩展实现静态脱敏状态机（`created → initialized → anonymizing → anonymized`，以及 `initialization_error`、`error`）与外键级联临时调整；dalibo 上游 `anon` 3.4.0 已支持 PG 19，工作量只是升级版本并 rebase Neon 的 `anon_v2.patch`（[postgres-fork §2.4](postgres-fork.zh-CN.md)）。2026-12-08 状态：已完成（architecture §4.1「脱敏分支」）。`AnonymizationService` 创建脱敏分支（父分支 HEAD 的子分支），读取和替换其脱敏规则（anon 安全标签），启动脱敏并报告状态；`initialize_anonymized_branch` 在每个数据库中安装 anon（`neon.allow_unstable_extensions`），`anonymize_branch` 以一个事务脱敏每个数据库，引用被脱敏列的外键在运行期间被替换为 `ON UPDATE CASCADE` 副本，之后恢复并重新校验。两者都像 Schema-only 分支一样，在临时 compute 上以会被封存的内部超级用户运行；分支在进入 `anonymized` 之前不接受连接，父分支从不被修改。已在 PG 19 compute 镜像的 anon 3.4.0 上验证，并在 `deploy/compose` 上端到端验证。未完成：脱敏分支上的 Time Travel 与基于 LSN 的子分支、脱敏 compute 的固定规格与超时、脱敏函数对唯一约束和触发器的影响、初始化瞬时故障的重试，以及 PG 17 基线镜像上的 anon。
- **托管 Data API**：按分支编排 PostgREST 实例、外部 JWKS 管理（依赖 `pg_session_jwt`，Ed25519）、Schema 缓存刷新与安全/性能 Advisors 检查；与 IP 白名单互斥；`pg_session_jwt` 的 `main` 已支持 PG 19，在发布 tag 前先固定该 commit（[postgres-fork §2.4](postgres-fork.zh-CN.md)）。状态 2026-12-08：已完成（architecture §4.7）。`DataAPIService` 启用、读取、刷新、停用分支的 Data API 并列出 advisor 结果；每次变更都作为 `apply_data_api` Operation 执行：在计算规格中加入保留角色 `pigeon_data_api` 与 `authenticator`（密码用 `PIGEON_SECRETS_KEY` 密封），准备 `pg_session_jwt` 以及 `anonymous`、`authenticated` 角色，拉取 JWKS（Ed25519 及其他 JWK 类型），并为每个分支经 proxy 运行一个 `postgrest/postgrest:v16.7`：Docker 上是容器，Kubernetes 上是 Deployment 及其 Service 与 Secret（Helm `dataAPI.*`，含 RBAC）。api 角色的网关在 `--data-api-url` 下提供服务；停用、删除分支或项目以及 `data_api_reaper` 任务会停止它，恢复项目会重新启动它。项目有 IP 白名单时拒绝启用，反之亦然。compose 端到端测试 `TestDataAPI` 用两个用户的 JWT 覆盖基于 `auth.user_id()` 的 RLS。待办：定时刷新 JWKS、多个 audience、proxy 的 `endpoints/{id}/jwks`、回收孤立的 Secret 与 Service、网关限流。
- **Snapshots 与定时快照**：根分支快照生命周期与定时保留策略。状态 2026-12-08：已完成（架构 §4.1「快照与定时备份」）。`SnapshotService` 为根分支创建（头部、LSN 或时间戳）、列出、重命名、设置过期和删除快照，将快照恢复到新的根分支（`detach_ancestor` 使其 Timeline 在存储中成为根）或恢复到已有分支（保留备份分支），并维护按天、周、月的定时备份计划及各自的保留期，由周期任务 `snapshot_scheduler`（`--snapshot-interval`）执行；`ProjectLimits.max_snapshots` 限制其数量。快照是源 Timeline 的子 Timeline，在存储中归档，并让分叉点免于 GC。状态 2026-12-08：快照恢复冷却期已生效（从快照恢复的分支，其子分支在 `--snapshot-restore-cooldown`（默认 24 小时）内不能从它重置）。状态 2026-12-08：快照存储已计量：`create_snapshot` 在归档快照 Timeline 之前记录其逻辑大小（通过 pageserver 的 Timeline 详情接口并带 `include-non-incremental-logical-size=true`，因为 pageserver 推送的指标不包含已归档的快照 Timeline），每个 `usage.batch` 按快照以 `SNAPSHOT_STORAGE_BYTES` 上报（架构 §4.1、§5.2 第 4 项）。待办：Neon 对定时快照按增量计费的大小（目前按全量上报）。

### 并行工作流 — PG 19 内核移植

与 Phase 0–2 并行推进，详细评估见 [PostgreSQL 内核分支文档](postgres-fork.zh-CN.md) §4（估算 17–31 人周，2–3 人约 3–5 个月）。任务、负责人和日期见 [PG 19 开发计划](pg19-dev-plan.zh-CN.md)，目标是 M1 在 2027-01-22、M2 在 2027-03-05、M3 在 2027-04-02、M4 在 2027-04-16，另留 4 周缓冲：

- **M1 — 内核分支可编译**：获取上游 `REL_19_STABLE`，把 `REL_18_STABLE_neon` 的约 100 个提交前移为 `REL_19_STABLE_neon`，通过 PG 原生回归测试。
- **M2 — `neon` 支持 v19（与 v17 并存）**：`postgres_ffi` / `wal_decoder` / pageserver `walingest` 核对 PG 18、19 的 WAL 格式变化；`pgxn/neon` 适配 PG 18+ smgr（先 `io_method=sync`）；修复 `neon_rmgr` 精确版本匹配与兼容头冲突；`test_runner` 核心用例与 WAL 逐页比对测试通过。
- **M3 — 镜像与性能**：PG 19 compute 镜像与扩展集；AIO / 预取性能不低于 v17。
- **M4 — 对外只提供 v19**：v19 成为默认版本。v14–v16 已删除（N1）；v17 作为内部验证基线保留在 `neon` 及其 CI 中，不对外提供（2026-12-07 决定）。Pigeon 在 GA 前切换为只接受 `pg_version = 19`。

**退出标准**：Pigeon Phase 1b 的端到端测试在 v19 上全部通过；WAL 逐页比对零差异；一次上游小版本合并按工作流（内核分支文档 §3.4）在 7 天内完成演练。
