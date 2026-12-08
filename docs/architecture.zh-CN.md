# Pigeon 架构蓝图

> [English](architecture.md) | **简体中文**

> 相关文档：[实施路线图](roadmap.zh-CN.md) · [PostgreSQL 内核分支与修改工作流](postgres-fork.zh-CN.md) · [PG 19 开发计划](pg19-dev-plan.zh-CN.md) · [Neon Postgres 官方文档总结](neon/postgres/README.zh-CN.md) · [Neon 平台管理与运维文档总结](neon/manage/README.zh-CN.md)

Pigeon 是一个开源的、**单 Region 自治的 Serverless PostgreSQL 控制面**，构建在 [Neon](https://github.com/neondatabase/neon) 与 [NeonVM / neon-autoscaling](https://github.com/neondatabase/autoscaling) 之上。它负责单个地域内的多租户项目、分支、端点、NeonVM 计算节点生命周期、缩容至零（Scale to Zero）、PITR/恢复编排、计算镜像维护以及用量计量；既可独立自托管部署，也可作为标准区域单元（Regional Cell）接入任意上层云平台。

---

## 1. 定位与工程原则

### 1.1 目标

- **单 Region 完全自治**：每个 Pigeon 实例管理一个独立地域（`region_id`），拥有独立的 Kubernetes 集群、Neon 数据面、元数据数据库与对象存储桶。数据面热路径（Proxy 鉴权、IP 白名单、Compute 唤醒）全程在区域内闭环，对上层平台零运行时强依赖。
- **与 Neon 数据面彻底解耦**：多租户控制逻辑不进入 `neon`；`neon` 与 `neon-postgres` 两个 fork 只承载 PG 19 适配与必要的缺陷修复（见[内核分支文档](postgres-fork.zh-CN.md)）。所有多租户控制逻辑、分支状态机、计算调度与计量均在 Pigeon 中实现。
- **平台无关的开放契约**：Pigeon 不内置用户、组织或商业套餐模型。任何上层云平台均通过强类型 Connect/gRPC/REST API、纯数值资源配额以及 Standard Webhooks 计量推送完成对接。
- **单二进制、多角色部署**：同一个 `CGO_ENABLED=0` 的 Go 二进制（`cmd/pigeon`）可通过参数以 `all`、`api` 或 `worker` 角色运行。
- **端口与适配器（六边形架构）**：领域模型与业务编排（`libs/core`、`libs/control`）零基础设施依赖；仅 `apps/server` 负责装配。

### 1.2 非目标

- 全局账号、组织、团队 RBAC、商业套餐定价、发票与收款（由上层云平台负责）。
- 重写 Neon 存储引擎（`pageserver`、`safekeeper`、`storage_controller`）或线协议代理（`proxy`）。
- 单个项目的跨 Region 共享存储（跨地域容灾/只读通过独立区域项目间的原生 PostgreSQL 逻辑复制实现）。
- PG 大版本原地升级（与 Neon 一致：项目 PG 大版本在创建时固定，升级 = 新建项目 + 数据迁移）。

### 1.3 工程约定

1. **禁止 CGO**：所有 Go 二进制均以 `CGO_ENABLED=0` 构建。
2. **独立 Go 模块 + Nx 编排**：`apps/*` 与 `libs/*` 下每个目录都是独立 Go 模块，汇总于 `go.work` 并保留相对路径 `replace`，使 `GOWORK=off go mod tidy` 与 `go test ./...` 可脱离 Nx 独立运行。Nx（`tools/nx-go`）仅用于多 Go 模块的 `affected` 增量构建与缓存，不含任何业务 TypeScript 代码。（2026-12-07 定案：采用多模块 + Nx，已在 Phase 0 搭建。`.golangci.yml` 中的 `depguard` 约束模块内与模块间的分层。）
3. **契约先行**：`libs/proto` 是对外控制面 API 与计量载荷的唯一事实来源。
4. **强制依赖方向**：通过 `.golangci.yml` 中的 `depguard` 在 Lint 阶段硬性约束模块依赖。
5. **显式 SQL，拒绝 ORM**：`libs/store/schema/` 中的声明式 SQL 是唯一事实来源，由 Atlas 生成不可变迁移，经 `sqlc` + `pgx/v5` 生成类型安全的 Go 代码。
6. **事务内原子入队**：多步状态变更及其触发的异步后台任务或计量推送，通过 River 在同一个 PostgreSQL 事务中原子提交。
7. **所有变更皆为 Operation**：每个改变数据面状态的写请求都落为一条持久化的 `Operation` 记录并由 River 执行，同一项目/分支上的冲突变更被串行化（见 §4.3）。热路径（Proxy 鉴权与唤醒）例外，必须同步完成。

---

## 2. 技术选型

| 维度 | 选型 | 选型理由（针对 Pigeon 场景） |
| :--- | :--- | :--- |
| **语言与工具链** | **Go 1.27+（`CGO_ENABLED=0`）**、`go.work`、`mise.toml`、**Nx**（`tools/nx-go`） | 静态单二进制部署极简；现代标准库（`log/slog`、`iter.Seq`、`testing/synctest`、`net/http` 路由模式）；`mise` 锁定全团队工具版本；Nx 提供多模块 `affected` 增量测试与缓存。 |
| **契约与 RPC** | **Protobuf `edition = "2023"`（Opaque API）**、**Buf**、**Connect-Go**（`connectrpc.com/connect` v1.21.1，当前大版本为 v1，2026-12-07 核实并锁定）、**`protovalidate`** | `buf breaking` 保障跨 Region 灰度发布兼容；Connect 协议走标准 HTTP/1.1 & HTTP/2，跨公网/LB 穿透性极好；拦截器自动校验请求。长时操作遵循 AIP-151 `Operation` 模式。 |
| **REST & OpenAPI** | **`connectrpc.com/vanguard`**、`protoc-gen-connect-openapi` | 基于 `google.api.http` 注解，从同一 `http.Handler` 同时提供 Connect、gRPC、gRPC-Web 与 AIP 风格 REST/JSON。 |
| **数据面回调** | 标准库 **`net/http`** | 原生实现 Neon 数据面要求的 HTTP 接口：Proxy `cplane-v1` 协议（`get_endpoint_access_control`、`wake_compute`、`endpoints/{id}/jwks`）、`compute_ctl` Spec 拉取、`storage_controller` 回调（`notify-attach`、`notify-safekeepers`、`import_complete`）、pageserver/proxy/autoscaler-agent 计量推送接收，以及 `/healthz`、`/readyz`、`/metrics`。各接口载荷与错误语义见 §5.1。 |
| **元数据存储** | **PostgreSQL 17/18**、**`pgx/v5`**、**`sqlc`**、**Atlas**、**UUIDv7** | 零反射强类型查询；声明式 schema → 版本化迁移；UUIDv7 天然时间有序、索引友好。 |
| **后台任务与定时调度** | **`riverqueue/river`**（PostgreSQL） | 与业务表共享 PG 事务原子入队，自带唯一任务、周期调度（Scale-to-Zero、TTL、归档、死槽清理、维护重启、延迟清理）与 Leader Election，**免去额外运维 Redis/RabbitMQ**。稳定吞吐（5k–10k+ jobs/s）远超单 Region 控制面实际负载（百倍以上余量）。 |
| **热路径缓存** | 进程内 LRU + **Valkey**（`valkey-go`），位于 `libs/cache` 端口后 | 缓存 Proxy 鉴权凭据与 IP 白名单，实现亚毫秒级热路径校验。**生产环境 Valkey 为必选**：`neon proxy` 的缓存失效只认 Redis pub/sub 频道 `neondb-proxy-ws-updates`，查询取消（cancel key）也依赖 Redis；Pigeon 各副本的 LRU 失效复用同一 Valkey 广播。本地 Docker 开发可退化为 PG `LISTEN/NOTIFY` + Proxy 默认 TTL（4 分钟）。 |
| **计算运行时** | **`k8s.io/client-go`**（SharedInformer + Watch）编排 **NeonVM CRD**（`libs/runtime/neonvm`）；本地 **Docker**（`libs/runtime/docker`） | NeonVM 是生产必备运行时，支持不停机 CPU/RAM 热扩缩容与热迁移（热迁移会改变 Pod IP，路由必须使用 `status.extraNetIP`）；Docker 运行时支撑本地开发与快速 CI，无需重型 K8s 集群。 |
| **安全与加密** | **mTLS** / 外部 **JWKS**（Ed25519/RS256）/ API Key、SCRAM-SHA-256 校验值、**AES-256-GCM** 信封加密、**EdDSA** 内部签名密钥 | 零用户账号耦合；PG 角色**只存 SCRAM 校验值**（Proxy 鉴权与 ComputeSpec 均只需校验值），明文密码仅在创建/重置时返回一次；信封加密用于 webhook 签名密钥、外部凭据等确需可逆的机密。Pigeon 持有一把 EdDSA 密钥，用于签发访问 `storage_controller`（`pageserverapi`/`admin` scope）、pageserver 与 safekeeper（每个 ComputeSpec 中的 `tenant` scope token，以及供存储服务自身凭据使用的 `pigeon token`；§5.1 第 4 项）和 `compute_ctl`（`compute_id` 绑定）的 JWT，并向 `compute_ctl` 下发对应 JWKS。 |
| **出站事件推送** | **Standard Webhooks**（HMAC-SHA256，`webhook-id`/`webhook-timestamp`/`webhook-signature`） | 中立、幂等地向任意上层平台推送计量批次、Operation 状态与生命周期事件。 |
| **CLI 与配置** | **Cobra** + **koanf** | 统一加载 `pigeon.toml`、`PIGEON_*` 环境变量与命令行参数。 |
| **可观测性** | **OpenTelemetry**（`otelhttp`、`otelpgx`、`otelriver`、`otelslog`）+ Prometheus；租户遥测走独立管线（§4.6） | 库只依赖 OTel API，仅 `apps/server` 装配 SDK 与导出器；控制面自身指标不带 `project_id`/`branch_id` 等高基数标签（仅放 Trace Span 和日志）。 |
| **质量与测试** | **`golangci-lint`**（`gofumpt`、`depguard`）、`libs/dockertest`、`testing/synctest` | `depguard` 硬卡依赖边界；`testing/synctest` 实现确定性并发与超时测试（极适合 Scale-to-Zero 与唤醒竞态状态机）。 |

---

## 3. 仓库目录结构

```text
pigeon/
├── go.work                               # 汇总所有独立 Go 模块
├── mise.toml                             # 锁定工具链（go、node、pnpm、buf、sqlc、atlas、golangci-lint、helm）
├── nx.json                               # Nx 任务图与缓存配置（注册 tools/nx-go）
├── package.json                          # 仅 devDependencies: nx（无业务 TS 代码）
├── pnpm-workspace.yaml                   # 仅纳入 tools/nx-go
├── .golangci.yml                         # gofumpt + goimports + depguard 分层约束
├── AGENTS.md  AGENTS.zh-CN.md
│
├── apps/
│   └── server/                           # [Go] 唯一装配根（cmd/pigeon：all | api | worker）
│       ├── Dockerfile
│       ├── go.mod
│       ├── cmd/pigeon/main.go            # Cobra 入口（serve / migrate / inspect）
│       └── internal/
│           ├── app/                      # 依赖装配与优雅退出
│           ├── cli/                      # Cobra 子命令
│           ├── config/                   # koanf 配置加载
│           ├── rpc/                      # 对外控制面 API：Connect-Go + Vanguard REST + 拦截器
│           ├── hook/                     # Neon 数据面回调（原生 net/http，契约见 §5.1）：
│           │                             #   - proxy cplane-v1：get_endpoint_access_control / wake_compute / endpoints/{id}/jwks
│           │                             #   - compute_ctl Spec 拉取：/compute/api/v2/computes/{id}/spec
│           │                             #   - storage_controller 回调：notify-attach / notify-safekeepers / import_complete
│           │                             #   - 计量推送接收：pageserver / proxy / autoscaler-agent（{"events":[...]}）
│           │                             #   - /healthz /readyz /metrics
│           ├── rpctest/                  # 端到端 RPC 测试辅助
│           └── telemetry/                # 唯一初始化 OTel SDK 与导出器的位置
│
├── libs/
│   ├── proto/                            # [Go] 开放契约（Apache-2.0）：唯一事实来源
│   │   ├── buf.yaml  buf.gen.yaml
│   │   ├── pigeon/
│   │   │   ├── project/v1/               # Project（↔ Tenant）、Limits / Defaults、Suspended、删除与恢复、逻辑复制开关
│   │   │   ├── branch/v1/                # Branch（稳定 ID → 当前 Timeline）、统一 Restore（含 Reset from Parent）、
│   │   │   │                             #   TTL、Archive、Protected、Schema-only
│   │   │   ├── endpoint/v1/              # Compute（主/只读副本）、CU 上下限、Scale-to-Zero、Restart、维护窗口
│   │   │   ├── access/v1/                # PG Role、密码、Database、IP Allow
│   │   │   ├── operation/v1/             # 长时操作资源（AIP-151）：状态、错误、关联资源
│   │   │   ├── metering/v1/              # 标准化用量事件结构（UsageEvent / UsageBatch）
│   │   │   └── dataapi/v1/               # Phase 3：托管 PostgREST Data API 配置
│   │   ├── gen/                          # 生成的 Go Opaque API + connect-go
│   │   └── descriptor/pigeon.binpb
│   │
│   ├── computeplan/                      # [Go 纯函数库] CU 上下限/跨度/固定规格校验、Scale-to-Zero 取值校验、
│   │                                     #   PG 参数公式（连接数、池大小、LFC、临时盘）与“需重启参数”判定
│   ├── pgident/                          # [Go 纯函数库] LSN、TenantID/TimelineID 解析、连接串与 Endpoint 主机名构造
│   │
│   ├── core/                             # [Go] 领域实体、状态机与端口接口（零基础设施依赖）
│   │                                     #   端口：Store / NeonClient / ComputeRuntime / Cache / Jobs / UsageSink / EventSink
│   │
│   ├── control/                          # [Go] 核心业务编排引擎（仅依赖 core / computeplan / pgident）
│   │                                     #   - Project/Branch/Endpoint 生命周期、Operation 与资源锁
│   │                                     #   - Restore / Reset from Parent / Schema-only / Time Travel 编排
│   │                                     #   - 只读副本参数同步、Proxy 本地鉴权与唤醒决策（singleflight + generation）
│   │                                     #   - 计算镜像滚动与维护窗口调度
│   │
│   ├── neon/                             # [Go] Neon 数据面客户端（storage_controller / pageserver 透传 / compute_ctl）与 ComputeSpec 构造
│   │
│   ├── runtime/                          # [Go] 计算节点运行时后端（均实现 core.ComputeRuntime）
│   │   ├── neonvm/                       # 生产必须：基于 client-go 编排 NeonVM CRD（VirtualMachine 启停、CU 上下限、
│   │   │                                 #   autoscaling 标签/注解、extraNetIP、targetRevision、Informer）
│   │   └── docker/                       # 本地开发与快速 E2E 测试用 Docker 容器运行时
│   │
│   ├── store/                            # [Go] PostgreSQL 元数据存储（Atlas 声明式 schema + sqlc + pgx/v5）
│   ├── jobs/                             # [Go] River 后台任务（Operation 执行、Scale-to-Zero、TTL、归档、槽 GC、
│   │                                     #   维护重启、项目延迟清理、计量推送）
│   ├── metering/                         # [Go] 接收 pageserver/proxy/autoscaler-agent 计量推送、去重聚合，生成标准 UsageEvent
│   ├── webhooks/                         # [Go] 通用出站推送器（Standard Webhooks HMAC-SHA256 签名 / 重试）
│   ├── cache/                            # [Go] Cache 端口实现：进程内 LRU + 可选 Valkey + 失效广播
│   ├── crypto/                           # [Go] SCRAM-SHA-256 校验值、AES-256-GCM 信封加密、JWKS / mTLS / API Key 校验
│   └── dockertest/                       # [Go 叶子库] 基于 Docker Engine API 的测试容器辅助
│
├── images/                               # 容器与扩展镜像构建（不污染 neon fork 源码）
│   ├── compute-node/                     # 复用 neon compute/compute-node.Dockerfile（EXTENSIONS 构建参数裁剪扩展集）
│   └── extension-repo/                   # 远程扩展包：{base}/{BUILD_TAG}/{arch}/{pg_major}/extensions/{ext}.tar.zst
│
├── deploy/                               # 单 Region 部署编排
│   ├── compose/                          # 本地一键开发栈（pigeon + neon + RustFS）
│   └── helm/
│       ├── pigeon/                       # pigeon 控制面 Chart（api + worker + 迁移 Job；MetaDB/Valkey 外置）
│       └── neon/                         # 单 Region Neon 数据面 Chart（pageserver/safekeeper/broker/sc/proxy/
│                                         #   endpoint_storage；NeonVM/autoscaling 使用上游渲染清单）
│
├── tools/
│   └── nx-go/                            # 本地 Nx 插件：自动从 go.mod 推断 Go 模块项目与任务图
│
└── docs/                                 # 双语架构、路线图与 Neon 参考文档
```

### 3.1 依赖方向

由 `.golangci.yml` 中的 `depguard` 强制执行：

```text
apps/server ──▶ control ──▶ computeplan / pgident / core
     │             │
     │             └──▶ core ──▶ computeplan / pgident
     ├──▶ neon / runtime/{neonvm,docker} / store / jobs / metering / webhooks / cache / crypto ──▶ core
     └──▶ proto
```

- `computeplan` 与 `pgident` 为纯函数库，不包含任何 I/O。
- `core` 定义领域模型与端口接口，绝不导入基础设施库。
- 基础设施库（`neon`、`runtime/*`、`store`、`jobs`、`metering`、`webhooks`、`cache`、`crypto`）实现 `core` 端口，彼此互不依赖。
- 只有 `apps/server` 将具体实现装配进 `control`。

---

## 4. 核心领域模型

本节约束来自 [Neon 官方文档总结](neon/postgres/README.zh-CN.md)，这些语义一旦落进 schema 与 proto 后很难修改，必须在 Phase 1 定型。

### 4.1 资源层级：Project / Branch / Timeline / Endpoint

```text
Project (1:1 Neon Tenant, pg_version 创建后不可变且当前只接受 19, region 不可变)
 ├── Branch (稳定 branch_id / 名称 / 连接串)  ──current_timeline_id──▶ Timeline (不可变存储对象)
 │    ├── Endpoint read_write (≤1)  ─┐
 │    ├── Endpoint read_only  (≤N)  ─┴─ 由 ComputeRuntime 实例化为 NeonVM
 │    ├── Role (分支级, 子分支继承)
 │    └── Database (分支级)
 └── Operation (所有异步变更)
```

- **Branch ≠ Timeline**：Neon 的 Instant Restore 与 Reset from Parent 要求分支 ID、名称、Compute 与连接串**保持不变**，数据被替换为另一个时间点的状态。存储层 Timeline 不可变，且 Neon 存储层**没有 restore/swap API**（已对照源码确认），因此 Restore 完全由 Pigeon 编排：在源 Timeline 的目标 LSN 上以 Branch 模式新建 Timeline（`POST /v1/tenant/:id/timeline`，`ancestor_timeline_id` + `ancestor_start_lsn`）→ 原子切换 `branches.current_timeline_id` → 重启 Compute 使其加载新 Timeline 的 ComputeSpec → 旧 Timeline 挂到新建的备份分支（`{name}_old_{head_timestamp}`）。`branches` 与 `timelines` 必须分表。
- **统一 Restore 原语**：Neon API 用同一个 `restore`（`source_branch_id` + 可选 `source_timestamp`/`source_lsn` + `preserve_under_name`）同时表达“恢复到自身历史”“恢复到其他分支”“Reset from Parent（源 = 父分支 HEAD）”。Pigeon proto 只暴露一个 `RestoreBranch` RPC，Reset from Parent 作为其便捷封装。
- **Restore 规则**（写入状态机）：
  - 恢复到自身历史、或分支有子分支时，`preserve_under_name` 必填；子分支随之迁移到备份分支，备份分支默认不带 Compute。
  - 根分支从其他分支恢复后变为子分支（失去快照/备份计划资格）；备份分支成为新根分支。
  - 恢复会删除该分支上的所有复制槽，且不自动重建；子分支启动前清除继承的 `pg_subscription`（创建、重置、恢复均适用）。
  - 从快照恢复的分支在恢复完成前不支持 PITR；其子分支 24 小时内不能 Reset from Parent。
  - 时间戳 → LSN：经 `storage_controller` 透传调用 pageserver `GET /v1/tenant/:id/timeline/:tl/get_lsn_by_timestamp?timestamp=<RFC3339>&with_lease=true`（只走 shard 0），返回 `{lsn, kind: present|future|past|nodata}`；`kind=past`/`nodata` 映射为“超出历史窗口”错误，`with_lease` 在建 Timeline 前为该 LSN 加租约防止被 GC。
  - 根分支从其他分支恢复后需要成为独立根 Timeline 时，调用 `PUT .../detach_ancestor`（开销大、可能超时需重试；v1 行为要求祖先为根 Timeline），因此放在 Operation 的独立可重入步骤中。
  - 2026-12-08 状态：`RestoreBranch`（`POST /v1/projects/{project_id}/branches/{branch_id}/restore`）与 `ResetBranch`（`.../reset`，即从父分支 HEAD 恢复）已支持所有来源：分支自身（恢复到自身历史，需要 `source_lsn` 或 `source_timestamp`，以及 `preserve_under_name`）、其父分支（Reset from Parent，HEAD、`source_lsn` 或 `source_timestamp`）以及项目中的任意其他分支（HEAD、LSN 或时间戳），根分支还有 `detach_ancestor` 步骤（见下文）。继承的订阅会被删除（见下文）；删除复制槽与快照恢复冷却期尚未实现。根分支不能重置（没有父分支），Schema-only 分支不能恢复，受保护分支不能从父分支重置（路线图：受保护分支禁止重置）；受保护分支恢复到自身历史是允许的，因为它总会保留备份。
    - 请求在项目锁下的一个事务中记录新 Timeline（`creating`，祖先为来源分支的当前 Timeline，`ancestor_lsn` 为 `source_lsn`，HEAD 时为 0）与一行 `branch_restores`（`libs/store/schema/schema.sql`：Operation、新旧 Timeline、来源分支，以及保留备份时的备份分支 ID 与名称），并按顺序调度 `restore_branch`（分支 X 锁、来源分支 S 锁）、分支每个端点的 `restart_compute`（各端点 X 锁），以及不保留备份时的 `delete_timeline`（分支 X 锁）。`restart_compute` 与 `delete_timeline` 依赖 `restore_branch`（`operations.depends_on`，§4.3）。有冲突的未结束 Operation 时返回 `ABORTED`；`Idempotency-Key` 重放返回存储的响应。响应中的分支是切换前的状态。
    - `restore_branch`（`control.StorageOps.handleRestoreBranch`）在存储中创建该 Timeline（Branch 模式，同 `create_timeline`）并记录存储选定的 LSN，然后在项目锁下的一个事务中：若保留备份，则创建备份分支（类型 `backup`，无端点，位于旧 Timeline，挂在分支原来的父分支下，复制其角色与数据库）并把分支的未删除子分支迁移到备份分支；随后以旧 Timeline 为比较值 compare-and-set 切换 `branches.current_timeline_id`（`SwapBranchTimeline`），并按 `ttl_interval_seconds` 重算 `expires_at`（`Branch.RenewExpiry`）。恢复到自身历史时，备份分支成为该分支的父分支，因为新 Timeline 从旧 Timeline 分叉。切换只在存储已有该 Timeline 后发生，因此期间启动的 Compute 仍拿到旧 Timeline，之后启动的拿到新 Timeline。重复执行时发现分支已在新 Timeline 上，什么也不做。若存储拒绝该 Timeline（例如 LSN 超出历史窗口），分支保留旧 Timeline，新 Timeline 标记为已删除，Operation 失败；随后作业执行器跳过依赖它的 `restart_compute` 与 `delete_timeline`（2026-12-08 状态），Compute 继续在未变的数据上运行。若备份名称在请求后被占用，备份分支使用 Neon 的默认名称 `{name}_old_{time}`。
    - `restart_compute` 替换运行中的 Compute，新 Compute 拉取带新 Timeline 的 spec（§4.4）；空闲端点在下次启动时拿到。`delete_timeline` 删除该分支的孤儿 Timeline（见下文“孤儿 Timeline”），其中包括没有备份保留时被恢复替换下来的 Timeline；它排在重启之后，因此不再有 Compute 读取这些 Timeline。
    - 时间戳（2026-12-08，于 `neon` @ `fa504217c` 核对）：`source_timestamp` 在 API 请求中、调度任何东西之前解析，因为只有在这里其结果才能成为清晰的错误。先做 `Idempotency-Key` 重放检查（重放从不访问存储），然后 Pigeon 读取来源分支的当前 Timeline（必须为 `ready`），经 `core.HistoryReader` 端口（`libs/neon/storcon` `Storage.LsnByTimestamp`）通过 storcon 的租户透传对其调用 `get_lsn_by_timestamp?with_lease=true`（`storage_controller/src/http.rs`：`GET /v1/tenant/:tenant_id/*` 进入 `handle_tenant_timeline_passthrough`，路由到 shard 0 所在的 pageserver，需要 `pageserverapi` scope；pageserver 只在 shard 0 上应答，`pageserver/src/http/routes.rs` `get_lsn_by_timestamp_handler`）。pageserver 只搜索该 Timeline 自身的历史，范围从 `max(GC cutoff, ancestor_lsn)` 到其最后一条记录（`pageserver/src/pgdatadir_mapping.rs` `find_lsn_for_timestamp`）。结果：`present`（该时间前后都有提交）与 `future`（所有提交都更早）都给出该时间点或之前的最后一次提交，作为恢复的 `ancestor_lsn`；`past`（早于保留的历史）返回 `INVALID_ARGUMENT` 并给出最早可恢复的 LSN；`nodata`（该历史中没有提交）返回 `FAILED_PRECONDITION`，并提示改用 `source_lsn`。晚于请求时钟的时间不访问存储，直接返回 `INVALID_ARGUMENT`；同时设置 `source_lsn` 与 `source_timestamp` 同样如此（protovalidate）。存储错误：`404` 为 `NOT_FOUND`，`400` 为 `FAILED_PRECONDITION`，其余为 `UNAVAILABLE`。调度恢复的事务会检查来源分支是否仍在解析 LSN 时的 Timeline 上（否则返回 `ABORTED`）。`api` 角色为此调用 storcon（超时 30 s）；没有 `--storcon-url`（静态拓扑）时此类恢复返回 `FAILED_PRECONDITION`。该租约只覆盖 shard 0，持续 `lsn_lease_length_for_ts`（默认 1 分钟，`LsnLease::DEFAULT_LENGTH_FOR_TS`），且不续期；任务在需要时自行获取租约（见下文“分支点租约”）。时间戳本身不存储：恢复只记录 LSN。
    - 子 Timeline（于 `neon` @ `fa504217c` 核对）：pageserver 拒绝删除仍有子 Timeline 的 Timeline，返回 `412`，且在改动任何内容之前拒绝（`pageserver/src/tenant/timeline/delete.rs` `make_timeline_delete_guard`、`routes.rs` `From<DeleteTimelineError>`）；子 Timeline 在其自身删除完成之前一直留在租户的 Timeline 表中。storcon 的 `tenant_timeline_delete`（`storage_controller/src/service.rs`）只透传 `409`、`503` 与迁移中租户的 `412`，因此该 `412` 以携带 pageserver 消息的 `500` 到达 Pigeon。Pigeon 只在元数据显示某 Timeline 没有未删除子分支时才删除它（`DeleteBranch` 拒绝删除父分支；恢复到自身历史时备份分支是该分支的父分支），所以这种拒绝说明某个子 Timeline 的存储删除仍在进行，例如子分支刚好在父分支之前被删除。因此 `storcon.Storage.DeleteTimeline` 写明原因并保持该错误可重试；`delete_timeline` 任务按退避重试（10 次，约 8 分钟），之后失败，孤儿扫描稍后会再次调度它。元数据中仍有未删除子 Timeline 的 Timeline（不保留备份地恢复到分支自身历史时，被替换的 Timeline 是新 Timeline 的祖先）不是孤儿，因此 `delete_timeline` 在子 Timeline 消失之前不会处理它。
    - 分支点租约（2026-12-08，于 `neon` @ `fa504217c` 核对）：`create_timeline` 或 `restore_branch` 在已记录的 `ancestor_lsn` 处创建 Timeline 之前（从 HEAD 建分支时不需要），任务经 storcon 的 `POST /v1/tenant/:tenant_id/timeline/:timeline_id/lsn_lease` 在祖先 Timeline 上为该 LSN 获取租约（`storage_controller/src/http.rs` `handle_tenant_timeline_lsn_lease`，`pageserverapi` scope；`core.Storage.LeaseLsn`）。storcon 将其分发到每个 shard（`service.rs` `tenant_timeline_lsn_lease`），每个 pageserver 持有 `lsn_lease_length`（默认 10 分钟，`LsnLease::DEFAULT_LENGTH`；`pageserver/src/http/routes.rs` `lsn_lease_handler`）。它取代了为查询所得租约续期的做法：那个租约只覆盖 shard 0、持续 1 分钟，而任务可能在队列中等待更久；从 API 进程续期则需要每次恢复一个后台任务。在任务中获取租约覆盖每个 shard，从创建开始时起算，只需一次调用。pageserver 对已有租约不做检查直接延长，对新租约若低于已应用或计划中的 GC cutoff 则拒绝（`pageserver/src/tenant/timeline.rs` `make_lsn_lease`）；租约存在时，分支创建跳过自身的 GC cutoff 检查（`pageserver/src/tenant.rs` `branch_timeline_impl`、`lsn_covered_by_lease`）。租约被拒绝（storcon 把 pageserver 的 `500` 以 `409` 透传，`passthrough_api_error`）或祖先不存在本身不会使任务失败，而由创建来判断：先前的尝试可能已在崩溃前创建了该 Timeline，幂等的创建会返回它；否则存储拒绝该分支点（`406`，`invalid branch start lsn`），Operation 失败并把该 Timeline 标记为已删除。其他租约错误会重试。shard 0 上查询所得的租约使用同一张表，因此键相同时任务的租约会延长查询的租约。
    - 孤儿 Timeline（2026-12-08）：孤儿 Timeline 指可能仍存在于存储中、但已无任何用途的 Timeline：未删除、所属项目未删除、没有未删除分支在其上、没有未删除的 Timeline 从它分出，且不是未结束恢复所创建的 Timeline（`core.OrphanedTimeline`）。每个孤儿都有一个所属分支：它曾作为当前 Timeline 的已删除分支，或者恢复在其上替换掉它、或为其创建它的分支（`branch_restores`）。`delete_timeline` 删除其分支拥有的所有孤儿，先子 Timeline 后祖先，然后删除已删除分支的当前 Timeline（`ListBranchOrphanedTimelines`）。孤儿来自：存储已创建 Timeline 之后失败的恢复（创建被拒绝的恢复会立即把其 Timeline 标记为已删除）、重试次数耗尽的 `delete_timeline`，以及子 Timeline 后来才被删除的被替换 Timeline。Timeline 行只有在存储删除它之后、租户清理之后、或存储拒绝创建它之后才会写入 `deleted_at`，因此带 `deleted_at` 的行无需对账。周期任务 `timeline_reaper`（`control.Sweeper.ReapTimelines`，`--timeline-reap-interval`，默认 1 小时，0 表示关闭）按创建时间从早到晚读取至多 10000 个创建时间早于 `--timeline-grace`（默认 1 小时）的孤儿（`ListOrphanedTimelines`，索引 `timelines_live_idx`、`branches_timeline_idx`、`branch_restores_old_timeline_idx`），并经冲突检查为每个所属分支调度一个 `delete_timeline`；这在项目锁下的一个事务中完成，事务先确认该分支仍拥有这样的孤儿。分支上冲突的未结束 Operation（包括从该分支读取的恢复）会使该分支留待下一轮，因此扫描绝不会删除仍被 Operation 使用的 Timeline；宽限期让扫描避开 Operation 刚被调度的 Timeline。存储删除是幂等的（`404` 视为完成），对存储从未创建的 Timeline 同样如此。已删除项目的孤儿留给清理处理。若存储持续拒绝，每轮都会在该分支的 Operation 中增加一个失败的 `delete_timeline`，这就是给运维的可见信号。扫描不会逐租户列出 storcon 的 Timeline 来查找没有对应行的 Timeline：Pigeon 在任何存储创建之前写入行，且除租户清理外从不删除 Timeline 行，因此其自身流程不会留下这样的 Timeline；列举需要每轮每个租户一次 storcon 调用；并且每当元数据库被恢复到更早的时间点、或有人在 Pigeon 之外创建了 Timeline 时，它都会删除客户数据。这类 Timeline 应由运维决定，而不是由扫描决定。
    - 其他来源与根分支（2026-12-08，核对 `neon` @ `fa504217c`）：从分支自身和父分支以外的分支恢复时，源分支成为该分支的父分支，因为新 Timeline 从源分支的 Timeline 分出；Neon 关于根分支的表格也是如此（根分支从其他分支恢复后成为子分支，其备份成为根分支）。会过期的源分支被拒绝（会过期的分支不能成为父分支）；受保护分支只有提供 `preserve_under_name` 时才能从其他分支恢复。源分支位于该分支自身子树中时不会形成环：它只能经由子分支成为后代，而有子分支的分支必须保留备份，子分支随之移到备份下。根分支恢复到自身历史后仍是根分支，与 Neon 的表格一致：`restore_branch` 创建 Timeline 后调用 storcon 的 `PUT /v1/tenant/:tenant_id/timeline/:timeline_id/detach_ancestor?detach_behavior=v2`（`storage_controller/src/http.rs` `handle_tenant_timeline_detach_ancestor`，作用于每个 shard；`core.Storage.DetachAncestor`），在切换事务中清除新 Timeline 在元数据中的祖先（`Tx.DetachTimeline`），且不给分支设父分支；备份成为另一个没有子分支的根分支，因而可以删除。选用 `v2`（`multi_level_and_no_reparent`），因为默认的 `v1` 会把祖先在恢复点及之前分出的其他子 Timeline 改挂到被分离的 Timeline 上（`pageserver/src/tenant/timeline/detach_ancestor.rs` `reparentable_timelines`），从而把备份在存储中的子 Timeline 挪到被恢复的分支下，与元数据不符。对已分离的 Timeline 重复调用返回 `200`（`prepare` 根据 index 中的 lineage 返回 `Progress::Done`）；`400`（祖先无法展平）和 `409`（没有祖先）包装为 `core.ErrStorageRejected`，此时备份继续作为该分支的父分支，并在日志中记录警告；`500` 与其他失败会重试，页服务器会继续被中断的分离。分离要复制恢复点以下的历史，大的根分支会很慢；它在 `restore_branch` 作业内、切换之前执行，所以在它完成前各 Compute 仍使用旧数据。子分支恢复到自身历史时，备份仍是其父分支：`v1` 拒绝自身还有祖先的祖先，`v2` 只在分支点重合时才展平。
    - 订阅与复制槽（2026-12-08，核对 `neon` @ `fa504217c`）：若主 Compute 的 Timeline 含有从其他 Timeline 复制来的数据（分支，或恢复，包括事后被分离的根分支；`ComputeConfig.InheritedData`，依据 Timeline 的祖先或把它记为新 Timeline 的 `branch_restores` 行），其 spec 带 `drop_subscriptions_before_start`。`compute_ctl` 于是在启动前删除所有订阅，并把该 Timeline 记入 `neon.drop_subscriptions_done`，因此每个 Timeline 只做一次，之后新建的订阅在重启后仍保留（`compute_tools/src/spec_apply.rs`）；在此之前 `neon.disable_logical_replication_subscribers` 让订阅 worker 不运行（`compute_tools/src/config.rs`）。只读副本从不带此标志。逻辑复制槽同样随 Timeline 继承（`pg_replslot` 下的 aux 文件，由 basebackup 恢复，`pageserver/src/basebackup.rs`），但 `compute_ctl` 和 spec 都无法删除它们：`neon` 扩展的监控只删除 restart LSN 落后于其截止点的复制槽（`pgxn/neon/logical_replication_monitor.c`）。恢复时删除它们需要在 Compute 启动后执行 SQL，Pigeon 目前还不做；在此之前，继承的复制槽会保留 WAL，直到该监控将其删除。
    - 决定：只有提供 `preserve_under_name` 时才创建备份分支（与 Neon API 一致），而不是像上面的流程那样每次恢复都创建；未提供时删除旧 Timeline。分支在元数据中保留其角色与数据库：Compute 启动时由 `compute_ctl` 在新数据中对齐它们。
- **分支类型与约束**：根分支、默认分支、受保护分支、Schema-only 分支（独立根 Timeline，无父分支，不可 Reset；存储层无原生支持，由 Pigeon 以 Bootstrap 模式建 Timeline + `pg_dump --schema-only` / 恢复编排）、备份分支、过期分支。TTL 不能设在受保护分支、默认分支与有子分支的分支上；过期分支不能作为父分支；`expires_at` 最长 30 天，并保存只读的 `ttl_interval_seconds`，Reset 后按其重算。
  - 实现（2026-12-08，Schema-only；在 `neon` @ `fa504217c` 核对，`default/v19` 上除 PG 19 移植外未变）：`CreateBranch` 接受 `init_source = INIT_SOURCE_SCHEMA_ONLY`（`parent_id` 指定源分支，`parent_lsn` 必须为空；计入 `max_root_branches`）。在项目锁下的同一事务中记录一个无父分支、类型为 `schema_only`、位于无祖先新 Timeline 上的分支，以及一行 `schema_branch_copies`（`libs/store/schema/schema.sql`：Operation、源分支，之后再记录固定的源 LSN、两个临时 compute ID 和恢复角色的 SCRAM verifier），并依次调度 `create_timeline`（Bootstrap 模式；分支 X 锁）、`create_schema_only_branch`（分支 X 锁，源分支 S 锁，期间源分支不能被删除或恢复），如请求了 endpoint 再调度 `start_compute`。
    - `create_schema_only_branch`（`control.Computes.handleCreateSchemaBranch`，`libs/control/schemabranch.go`）固定源分支的 HEAD（`ReadableLsns`，必要时先解除源分支归档），然后在 endpoint 表之外启动两个临时 compute（运行时键 `ep-schema-<id>-src`/`-dst`，不会挂起）：源分支上的只读 `Static(lsn)` compute，和新 Timeline 上的主 compute。目标 compute 的 spec 多带一个角色 `pigeon_schema_restore`，每次尝试使用新的随机密码并带 `SUPERUSER` 选项：`compute_ctl` 以 `cloud_admin` 创建 spec 中的角色，并原样拼接选项（`compute_tools/src/spec_apply.rs`、`pg_helpers.rs` `to_pg_option`）。只存储其 SCRAM verifier，复制结束时清除；密码只在 worker 内存中，从不写日志。
    - 对源分支的每个数据库（Pigeon 元数据，按名称排序），worker 从源 `compute_ctl` 拉取 `GET /database_schema?database=`（`compute_tools/src/http/routes/database_schema.rs`、`catalog.rs` `get_database_schema`：以 `cloud_admin` 流式执行 `pg_dump --schema-only`；数据库不存在时返回 404，跳过）。输出开始后 `compute_ctl` 不再检查 `pg_dump` 的退出状态，所以加载器（`libs/neon/schemaload`）要求结尾有 `-- PostgreSQL database dump complete`，且 dump 不超过 256 MiB。它按 psql 词法规则（引号、美元引号、注释、括号、`BEGIN ATOMIC` 函数体）把 dump 切成 TOC 条目，函数体内的文本不会开始新条目；再以 `pigeon_schema_restore` 在目标上执行，同一数据库在一个事务中完成，每个条目一个 savepoint。所有权：属于 Pigeon 管理角色的条目保持原属主；分支上不存在的属主改为数据库属主；属于目标超级用户（如 `cloud_admin`）的条目、订阅和统计数据被跳过；引用缺失角色的 `ACL`/`DEFAULT ACL` 条目容忍（`42704`）。扩展先以数据库属主创建（可信扩展），否则以超级用户创建。事件触发器在 `SET ROLE <owner>` 下创建：`neon_ddl_handler.c` `ProcessCreateEventTrigger` 拒绝特权角色在他人拥有的函数上创建事件触发器，而 `neon_fmgr_hook` 让用户事件触发器在超级用户会话中不执行，因此加载期间它们不会触发。加载最后执行 `REASSIGN OWNED BY CURRENT_USER` 到数据库属主；随后封存该角色（`NOLOGIN`、无密码），下一份 spec 删除它（`delete_role`）。
    - 之后 worker 停止两个临时 compute 并把复制标记为完成，`start_compute` 再启动 endpoint。失败或取消的复制以同样方式清理（唤醒路径和孤儿清扫也会清理，清扫只保留进行中复制的 compute），分支在删除前保持禁用：认领闸门拒绝在复制仍在进行或未加载成功的分支上启动 compute。可能自行恢复的错误（存储或 compute 启动）会重试；dump 或加载错误使 Operation 失败。
    - 存储上限：`max_schema_only_branch_bytes` 在该分支的每份 spec 中设置 `neon.max_cluster_size`（单位 MB，向上取整；`libpagestore.c`，由 `pagestore_smgr.c` 强制）。从下一次 compute 启动起生效。
    - 已验证：基于 `controltest` fake 的单元测试；`schemaload` 在 PostgreSQL 17 上用 `pg_dump` 19 样例的测试（`PIGEON_TEST_DOCKER=1`）；以及在 `deploy/compose` 上的 `apps/server/e2e` `TestSchemaOnly`（Schema、带 `BEGIN ATOMIC` 的函数、视图、枚举和注释被复制且没有数据，属主保持，恢复角色已删除，`neon.max_cluster_size` 已设置）。
    - 未完成：Pigeon 不管理的角色和数据库（包括属于 `cloud_admin` 的对象）不复制；订阅和统计被跳过；经超级用户回退创建的扩展，其对象属于数据库属主；部分数据库已提交后加载失败会使分支保持禁用（需删除）；API 不返回 Schema-only 分支的源分支；事件触发器路径只在原版 PostgreSQL 上测试过。
  - 2026-12-08 状态（过期）：周期任务 `branch_expiry`（`control.Sweeper.ExpireBranches`，`--branch-expiry-interval`，默认 1 分钟，0 表示关闭）按过期时间从早到晚读取至多 10000 个 `expires_at` 已过的未删除分支（`ListExpiredBranches`，部分索引 `branches_expiry_idx`）。查询跳过已删除项目的分支、默认分支、受保护分支以及有未删除子分支的分支：`UpdateBranch`/`CreateBranch` 已拒绝在这些分支上设置 TTL，schema 也拒绝在默认与受保护分支上设置，但即使某行违反规则，扫描也不会删除它。每个分支都经与 `DeleteBranch` 相同的代码删除，在项目锁下的一个事务中完成：为其每个端点调度 `suspend_compute`，然后调度 `delete_timeline`，端点与分支写入 `deleted_at`；随后发布 `ProjectChanged`。扫描在该事务中重新读取分支，若分支已不存在、过期时间被清除或推后、或已不可删除则跳过；遇到冲突的未结束 Operation（`ABORTED`）则留待下一轮。已删除的分支不再匹配查询，因此重复的扫描不会产生任何效果；两次重叠的运行（River 每个间隔至多入队一次周期任务，但较慢的一次运行可能超过间隔）在项目锁上串行，后一次会发现分支已删除。
- **历史窗口**：`history_retention_seconds` 必须在创建 Tenant 时及每次修改时经 `PATCH /v1/tenant/config` 显式下发为 `pitr_interval`——pageserver 默认值是 **7 天**，不下发会导致超额保留 WAL 与存储计费偏差。
- **归档**：`PUT .../archival_config {"state":"Archived"|"Unarchived"}`；已归档且无子 Timeline 的 Timeline 由 pageserver 自动卸载（offload）到对象存储，Pigeon 只需维护归档状态与解档延迟语义。
  - 状态 2026-12-08：周期任务 `branch_archiver`（`control.Sweeper.ArchiveBranches`，`--branch-archive-interval`，默认 1 小时，0 表示关闭）为每个创建超过 `--branch-archive-age`（14 天）、且分支本身及其端点在 `--branch-archive-idle`（24 小时）内都没有变化的分支调度 `archive_timeline`：分支存活、非受保护、所在 Timeline 已就绪且没有未归档的存活子 Timeline、每个端点处于 `init`、`idle` 或 `failed`、没有 Time Travel Compute（`ListArchivableBranches`）。该 Operation 在项目锁下复查这些条件，持锁期间在存储中归档当前 Timeline，并在 Timeline 和分支上记录 `archived`；此后被使用过的分支，或存储拒绝归档的分支（412，有未归档的子 Timeline），Operation 跳过。唤醒在同一把锁下认领端点并在锁内重读分支，因此要么看到分支已归档，要么使 Operation 跳过。使用已归档的分支时，会自根向下解档其 Timeline 及每个已归档的祖先（祖先已归档时存储拒绝解档，见 `pageserver/src/tenant.rs` `apply_timeline_archival_config`，核对于 `neon` @ `fa504217c`）：唤醒或 `start_compute`（同步进行，经 `ComputesConfig.Archiver`）、Time Travel 连接，以及 `create_timeline` 和 `restore_branch` 对其分叉来源的 Timeline。与 Neon 的差异：创建角色或数据库、把分支设为受保护、或通过 API 读取分支都不会解档（这些都不需要存储）；达到 `max_unarchived_branches` 时拒绝新建分支，而不是立即归档。
- **快照与定时备份**（2026-12-08，核对于 `neon` @ `fa504217c`；检出的 `default/v19` @ `a94a20d10` 在这些文件上除 PG 19 移植外没有改动）：快照是**根**分支（`core.CanSnapshot`：非 schema-only、无父分支）上一个命名的只读时间点，生命周期长于分支本身；Neon 的快照 API（创建、列出、重命名、删除、恢复到新分支或恢复到已有分支，按天/周/月的定时计划及各自的保留期）对应 `pigeon.snapshot.v1.SnapshotService`（`libs/proto/pigeon/snapshot/v1/snapshot.proto`，REST 路径在 `/v1/projects/{project_id}/snapshots` 与 `.../branches/{branch_id}/snapshots|backup_schedule` 下）。
  - 数据面：存储没有快照对象，因此快照是源 Timeline T 在快照 LSN（或 T 的头部）处的一个独立**子 Timeline** S，以 Branch 模式 `create_timeline` 创建后归档。子 Timeline 会让 T 上的分叉点免于 GC 与 compaction：`GcInfo.retain_lsns`（`pageserver/src/tenant/timeline.rs`，GC 规则 "3. Is it needed by a child branch?"），已卸载的子 Timeline 同样计入（`pageserver/src/tenant.rs` `refresh_gc_info_internal`，`MaybeOffloaded::Yes`；`OffloadedTimeline::from_timeline`），`compaction.rs` 也遵守（`retain_lsns_below_horizon`）；只要 S 存在，pageserver 就拒绝删除 T（`timeline/delete.rs`，`HasChildren`）。放弃了 LSN lease：它只在内存中，时长 `LsnLease::DEFAULT_LENGTH`（10 分钟，`libs/pageserver_api/src/models.rs`；`pageserver/src/config.rs` 的 `lsn_lease_length`），且 `make_lsn_lease` 拒绝低于 GC cutoff 的 LSN，无法把一个时间点保留数天。S 不需要 Compute，归档且无子 Timeline 时会被卸载到对象存储。
  - 恢复到新分支（`RestoreSnapshot` 不带 `target_branch_id`）：在 Timeline R 上建一个新的**根**分支，R 是 S 在其头部的子 Timeline，随后对 R 执行 `detach_ancestor`。Detach v2（`pageserver/src/tenant/timeline/detach_ancestor.rs`）会穿过分叉点与子 Timeline 相同的祖先重新挂接，因此 R 最终成为真正的根 Timeline（由 `apps/server/e2e` `TestSnapshots` 验证）；若存储拒绝（`AncestorNotEmpty`、`TooManyAncestors`），该 Operation 跳过，R 继续经由 S 读取，删除快照时会保留 S（见下）。角色与数据库取自源分支的元数据；之后再次归档 S（尽力而为）。恢复到已有分支即上文 §4.1 的恢复，以快照为来源（对 S 执行 `restore_branch`，同一任务内 `detach_ancestor`，再 `restart_compute`）；总会保留备份分支（`preserve_under_name` 或 `{name}_old_{timestamp}`），拒绝 schema-only 目标，目标分支保持为根。
  - Operation：`create_snapshot` 与 `delete_snapshot` 对源分支加 Shared 锁（对它的恢复或删除需要等待，但建分支和其他快照不受影响）；`create_snapshot` 先解档 T 及其祖先，显式 LSN 时与 `create_timeline` 一样租用分叉点，存储永久失败时把 S 标记为已删除，快照显示为 `failed`。时间戳在请求中解析为 LSN（`lsnAtTime`，与恢复相同）。`delete_snapshot` 从存储删除 S，除非它仍有子 Timeline（detach 被拒绝的恢复），此时由孤儿清理稍后删除；已删除分支的 Timeline 若仍有快照子 Timeline 则保留（`delete_timeline` 跳过它），并随其最后一个快照一起删除。删除分支会删除其定时备份计划；删除项目时随 Tenant 一起清除其快照与计划。
  - 计划与限额：`UpdateBackupSchedule` 替换根分支的定时计划（每种频率至多一个；小时 0–23 UTC，每周计划的星期 1–7，每月计划的日期 1–28；保留期 1 小时–366 天）。周期任务 `snapshot_scheduler`（`control.Sweeper.Snapshots`，`--snapshot-interval`，默认 5 分钟，0 表示关闭）为每个到期计划拍摄快照（命名为 `{branch}-{frequency}-{UTC 时间}`，`expires_at` = 当前时间 + 保留期），把 `next_at` 推到当前时间之后的下一个时间槽（错过的时间槽直接跳过，不补拍），并删除 `expires_at` 已过的快照；无法拍摄快照的计划（达到限额、分支不再是根）跳到下一个时间槽，分支被锁住时在下一轮重试。`ProjectLimits.max_snapshots`（0 表示不限）统计项目所有存活快照，包括手动与定时快照。
  - 计量：快照 Timeline 能解析到项目但不对应分支，上报的 `child_storage_bytes` 接近 0（它没有写入）。快照真正的成本是 T 上超出历史窗口而被保留的 layer，pageserver 的逐 Timeline 指标无法把它单独区分出来。待办：`snapshot_storage_bytes` 指标（例如基于 Tenant 的 synthetic size）、非根分支快照（Neon 同样不支持）、快照恢复后的 PITR 与 Reset from Parent 冷却期（见上文规则），以及 `operation.status` webhook 中 Operation 之外的快照元数据。
- **软删除**：项目删除后保留 7 天可恢复（`deleted_at` + 延迟清理任务）；期间已过期的分支不随项目恢复。
  - 2026-12-08 状态：`DeleteProject` 设置 `deleted_at` 并调度 `suspend_project`，立即停止项目的 Compute。周期任务 `project_purge`（`control.Sweeper.Purge`，`--purge-interval`，默认 1 小时）挑出删除已超过 7 天且 `purged_at` 仍为空的项目，在同一事务中依次调度 `suspend_project` 与 `delete_tenant`；二者都持有项目的 X 锁，因此 job runner 按 ID 顺序执行，有未结束 Operation 的项目留待下一轮。`delete_tenant` 拒绝处理未删除的项目，在任一端点不处于 `idle`/`init` 时重试，并把 storcon 对先前尝试已删除的租户返回的 `404` 视为成功（`storage_controller/src/http.rs` `handle_tenant_delete`，2026-12-08 于 `neon` @ `d7905b12f` 核对）。随后在一个事务中清理元数据（`Tx.PurgeProject`）：设置 `projects.purged_at`，每个 timeline、分支与端点写入 `deleted_at` 并保留为墓碑，角色（SCRAM verifier）、数据库与 IP 白名单被删除，确保没有凭据比租户活得更久。Operation 与 `compute_events` 作为审计日志与计量历史保留。已清理的项目会被重复的 `delete_tenant` 与清理扫描跳过，且不再可恢复。失败的 `delete_tenant` 由下一轮扫描重新调度。
  - 2026-12-08 状态（恢复）：`RecoverProject`（`POST /v1/projects/{project_id}/recover`）在项目行锁下清除 `deleted_at`，仅限 7 天内且 `purged_at` 为空时。删除从未改动子行，因此分支、端点、角色、数据库与 IP 白名单原样恢复；在项目之前被单独删除的分支仍保持删除。恢复不调度 Operation，也不恢复任何 Compute：`suspend_project` 已把端点置为 `idle`，下一次 Proxy 唤醒会把它们拉起。恢复一个未删除的项目会原样返回该项目，因此调用是幂等的（`Idempotency-Key` 重放返回存储的响应）。项目有未结束的 Operation（通常是删除时的 `suspend_project`）时返回 `ABORTED`，避免该挂起停掉恢复后被唤醒的 Compute。与清理的关系：`project_purge` 只在 7 天后调度 `delete_tenant`，此时项目已不可恢复；若有未结束的 `delete_tenant`，恢复同样返回 `NOT_FOUND`；两条路径都持有项目行锁，而 `schedulePurge` 跳过、`delete_tenant` 拒绝未删除的项目，所以清理不会越过恢复。提交后 Pigeon 发布 `ProjectChanged`，因为 Proxy 把已删除项目的端点缓存为禁用。分支过期扫描跳过已删除的项目，因此其分支保持原样；恢复后，扫描的下一轮会删除窗口期内已过期的分支，即上面的规则；若项目被清理，这些分支随项目一起清除。

### 4.2 配置三层：Limits / Defaults / Endpoint Settings

| 层级 | 归属 | 作用 |
| :--- | :--- | :--- |
| **`ProjectLimits`** | 上层平台下发（套餐翻译结果） | 硬上限，Pigeon 在所有写路径强制校验（见 §5.2）。 |
| **`ProjectDefaults`**（对应 Neon `default_endpoint_settings`） | 项目所有者可改 | 仅对**新建** Compute 生效，不回写已有 Compute。 |
| **`EndpointSettings`** | 每个 Compute | 实际生效值：`min_cu`、`max_cu`、`suspend_timeout_seconds`、`pg_settings` 白名单等。 |

`libs/computeplan` 以纯函数实现以下规则与公式（数值取自 Neon 文档，作为默认值，可按运维配置覆盖）：

| 项 | 规则 |
| :--- | :--- |
| CU 范围 | 自动扩缩容 0.25–16 CU；`max_cu - min_cu ≤ 8`；1 CU = 1 vCPU + 4 GiB RAM（该定义须与 autoscaler-agent 的 `scaling.computeUnit` 配置一致）。> 16 CU 为固定规格（不扩缩容）。 |
| `suspend_timeout_seconds` | `0` = 使用默认值（300）；`-1` = 禁用；有效范围 60–604800；> 16 CU 的 Compute 必须为 `-1`。 |
| `max_connections` | 按 Neon 公式：`compute_size = min(max_cu, 8 × min_cu)`，`max_connections = clamp(floor(compute_size × 450.61), 100, 4000)`，其中 7 个预留给系统角色（`superuser_reserved_connections`）。同时按 Neon 公式计算 `max_worker_processes = 13 + 2 × floor(max_cu)`、`shared_buffers = max(128 MB, (1023 + (1 + max_connections + max_worker_processes) × 256) / 1024 MB)`、`maintenance_work_mem`（按 `min_cu` 内存）。`compute_ctl` 与镜像都**不计算**这些值（镜像默认 `max_connections=100`），必须由 `computeplan` 写入 ComputeSpec 的 `cluster.settings`。均为**需重启参数**，按 CU 上下限静态计算，不随在线扩缩容变化。 |
| PgBouncer | 镜像内置，监听 `6432`；`pool_mode=transaction`、`max_client_conn=10000`、`default_pool_size = 0.9 × max_connections`、`max_prepared_statements=1000`、`query_wait_timeout=120`。镜像默认值（`default_pool_size=64`、`max_prepared_statements=0`）必须经 ComputeSpec `pgbouncer_settings` 覆盖。 |
| 缓存 | ≤ 16 CU：LFC 上限由 ComputeSpec 中 `neon.max_file_cache_size` 给出，实际大小由 vm-monitor 随扩缩容设置为 `min(0.75 × 内存, (内存 − 256 MiB) / 1.1)`；≥ 18 CU 固定规格：关闭 LFC（`disable_lfc_resizing`），`shared_buffers` = 75% 内存并使用大页。 |
| 临时盘 | `max(20 GiB, 15 GiB × max_cu)`，用于 NeonVM 磁盘规格。 |
| 只读副本 | `max_connections`、`max_prepared_transactions`、`max_locks_per_transaction`、`max_wal_senders`、`max_worker_processes` 不得低于主节点；副本启动时从主节点同步（`computeplan.ApplyReplicaFloor`，只升不降），主节点变更改动其中任一参数时副本重启（2026-12-08）。 |
| 逻辑复制 | `max_wal_senders=10`、`max_replication_slots=10`、`wal_sender_timeout=10s`、`wal_receiver_timeout=1m`（运维可调）。`idle_replication_slot_timeout=40h`（PG 18+，由 Pigeon 的 v19 默认参数设置，2026-12-08）：检查点会使 40 小时无消费者的复制槽失效。与 Neon 的规则（`flush_lsn` 无进展）不同，已连接却从不确认的消费者会保住其槽，且 Compute 重启会重置计时（`RestoreSlotFromDisk` 把 `inactive_since` 设为加载时刻，`neon-postgres` @ `87813545662`），因此在挂起间隔短于 40 小时的 Compute 上，空闲的槽不会失效。 |

`computeplan` 需显式区分“可 `SIGHUP` 热加载”与“需重启”的参数：后者变更时由 `control` 生成一个滚动重启 Operation（主节点 `max_cu` 变化时同时重启其只读副本）。

2026-12-08 状态：`UpdateEndpoint` 比较变更前后由 CU 推导的参数。若某个 `computeplan.RequiresRestart` 参数不同（例如 CU 范围变化导致 `shared_buffers` 改变，或 `max_connections`），它在同一事务中调度 `restart_compute`；否则调度 `apply_config`。主节点的副本下限参数变化时，还会为其分支的每个只读副本调度 `restart_compute`。因此更新无需额外调用即可生效，端点上没有“待重启”状态。我们选择这种方式而不是待重启标志，因为需重启的参数无法以其他方式进入运行中的 Compute（`/configure` 不会修改 postmaster 参数），而标志需要独立的状态、API 字段和后续触发，期间 Compute 会以与端点不符的设置继续运行。想自行选择时机的客户端可以稍后调用 `RestartEndpoint`；重启会断开会话（§4.4）。`apply_config` 在推送参数之前还会把新的上下限交给运行中的 Compute（`ComputeRuntime.ResizeCompute`，2026-12-08），运行时无法在线接受时改为重启 Compute（§5.1 第 5 项）。由于 `neon.max_file_cache_size` 随 `max_cu` 变化，每次 `max_cu` 变更都会重启；在线调整只适用于不改变需重启参数的 `min_cu` 变更。

### 4.3 Operation 与并发控制

- 所有异步变更（创建分支、启动/挂起 Compute、Restore、归档/解档、应用配置、删除租户等）均生成一条 `Operation`，字段至少包括：`id`、`project_id`、`branch_id`、`endpoint_id`、`action`、`status`、`error`、`depends_on`、`created_at`、`updated_at`。终态：成功 `finished`/`skipped`，失败 `failed`/`cancelled`。`error` 表示某次尝试失败，作业执行器会重试（`error → running`）或放弃（`error → failed`）；它与 `scheduling`、`running`、`cancelling` 一样属于未完成状态，继续持有 Operation 的锁。
- 写 RPC 同步返回资源当前视图及其触发的 Operation 列表（与 Neon `operations` 字段对齐），上层平台可轮询或订阅 Operation webhook。
- **资源锁**：同一项目/分支上存在未结束的冲突 Operation 时，新的冲突写请求返回 `ABORTED`（REST 下为 HTTP `409 Conflict`，即 Vanguard 的映射），客户端指数退避重试；锁粒度与冲突矩阵在 `control` 中集中定义。
- `Idempotency-Key` 负责请求级去重，Operation 负责执行级状态；二者都写在同一 PG 事务中，River 任务以 Operation ID 作为唯一键。
- Operation 同时充当系统审计日志（对应 Neon Console 的 System operations），保留期可配置。
- **依赖**（2026-12-08）：Operation 可以在 `depends_on` 中指明同一请求中更早的一个 Operation（`core.Operation.DependsOn`，API 中可见）。作业执行器（`libs/jobs` `runner.begin`）在该 Operation 未结束时等待；若它 `failed` 或被 `cancelled`，则把依赖方转为 `skipped`，并在 `error` 中写明原因；它 `finished` 或 `skipped` 后依赖方照常执行。恢复用它避免 `restore_branch` 失败后白白重启 Compute 或删除 Timeline。它是对“处理器自行检查所需状态”规则的补充而非替代：何时可以执行仍由排序组决定。
- **卡住的 Operation**：未结束的 Operation 在到达终态前一直持有锁，River 任务已消失的 Operation 会永远阻塞其项目。2026-12-08 状态：周期任务 `stuck_operations`（`jobs.Client.FailStuckOperations`，`--stuck-operation-interval`，默认 5 分钟）读取在 `--stuck-operation-after`（默认 30 分钟；部分索引 `operations_stale_idx`）内未变化的未结束 Operation（`scheduling`、`running`、`error`、`cancelling`），并按 `args @> {"operation_id"}`（River 在 `args` 上的 GIN 索引）查找每个 Operation 最新的 River 任务。若 River 中没有它的任务，或任务处于 `completed`、`cancelled`、`discarded`，该 Operation 转为 `failed`，错误信息写明原状态与任务状态；任务处于 `available`、`scheduled`、`retryable`、`pending` 或 `running` 时不处理，无论运行多久。查询与状态的比较并交换在同一事务中，期间由任务自身完成结算的 Operation 以任务为准。与 Compute 扫描一样，它是由选举出的 leader 入队的 River 周期任务，按任务与周期唯一，只尝试一次。

### 4.4 Compute 生命周期

- **状态**：`init → starting → active → suspending → idle`，以及 `restarting`、`failed`；每次状态迁移递增 `generation`，ComputeSpec 下发、挂起、唤醒都携带 generation 以防并发竞态（例如挂起与 Proxy 唤醒交错）。每次启动生成新的 `compute_id`，旧 `compute_id` 的 Spec 请求与回调一律拒绝。`failed` 状态的 Endpoint 保留 `compute_id`，因为其 NeonVM 可能仍在：由后台 worker 经部分索引 `endpoints_failed_idx` 扫描并回收（`failed → suspending → idle`），不等下次唤醒。
- **Spec 下发**：NeonVM 内的 `compute_ctl` 以 `--control-plane-uri` + `--compute-id` 启动，主动拉取 `GET /compute/api/v2/computes/{compute_id}/spec`（Bearer 令牌），Pigeon 返回 `{spec, status: "attached", compute_ctl_config: {jwks, tls}}`。该 Bearer 是每次启动签发的 EdDSA JWT `{compute_id, aud: ["pigeon-compute-spec"], exp}`，放在计算节点环境变量 `NEON_CONTROL_PLANE_TOKEN` 中；其 audience 与 Pigeon → `compute_ctl` 调用的 `compute` 不同，两个方向的令牌不能互相重放。`compute_ctl` 只重试 `502`/`503`（共 3 次、间隔 100 ms；`compute_tools/src/spec.rs`，2026-12-07 于 `neon` @ `9df141174` 核对），因此 Pigeon 对无效令牌返回 `401`，对不是端点当前计算节点的请求返回 `404`（该节点随即退出），对暂时性故障返回 `503`；运行中的变更通过 `POST /configure {spec}` 推送。`/configure` **只做 reload**，任何需重启参数都必须走 Pigeon 的重启 Operation。
  - 2026-12-08 状态（于 `neon` @ `9df141174` 核对：`compute_tools/src/http/routes/configure.rs`、`compute_tools/src/compute.rs` `reconfigure`）：`apply_config` Operation（`libs/control/operations.go`）在执行时读取端点的当前配置，并以 `POST /configure {spec, compute_ctl_config: {jwks}}` 推送（`apps/server/internal/app` `ComputeCtlConfigurer`），因此旧任务不会撤销较新的变更。`compute_ctl` 只在 `Empty` 或 `Running` 状态下接受 `/configure`（否则返回 `412`），且只在主节点上应用角色与数据库，因此该 Operation 只为分支的 `read_write` 端点、且仅在其处于 `starting`、`active` 或 `restarting` 时调度；只读副本经 WAL 获得角色。`starting`/`restarting` 的端点会重试直到 `active`（其 Compute 可能在变更提交前就已拉取 spec）；其他状态的端点，或运行时 Compute 缺失、已被替换、未在运行的端点会被跳过，因为下一个 Compute 会拉取当前 spec。重新配置失败（`500`，或 `412` 且 `/status` 报告 `failed`）会让 Compute 停在失败状态，`compute_ctl` 把它交给控制面处理：Pigeon 把端点标记为 `failed`，由回收器替换 Compute。`restart_compute` Operation 把 `active` 端点迁移到 `restarting` 并分配新的 `compute_id`，尽力 terminate 旧 Compute，然后启动并等待新 Compute；其他状态的端点被跳过（`starting` 重试直到 `active`），因为其下一次启动会拉取当前 spec。`UpdateEndpoint` 在需重启的参数变化时调度它，`RestartEndpoint`（`POST /v1/projects/{project_id}/endpoints/{endpoint_id}/restart`，2026-12-08）按请求调度它，例如在 Compute 镜像更新之后。两种 Operation 都对端点加 X 锁，存在冲突且未结束的 Operation 时返回 `ABORTED`。因此 `worker` 也需要存储拓扑（`--topology` 及 `--pageserver-url`、`--safekeepers`）。`storage_controller` 上报的 pageserver 迁移也会调度 `apply_config`，包括只读副本（§5.1 第 2 项）。
- **唤醒路径必须同步**：Proxy `wake_compute` 不经 River 队列，由 API 进程直接调用 `ComputeRuntime`，并按 `endpoint_id` 做 singleflight 合并；目标是数百毫秒级冷启动。Proxy 自身对唤醒失败最多重试 8 次（100 ms 起、指数 1.6），Pigeon 在 Compute 仍在启动时应阻塞等待就绪而非过早返回地址。返回地址使用 NeonVM `status.extraNetIP`（`-pooler` 端点返回 `:6432`，否则 `:5432`）。唤醒后立即以 `min_cu` 起步。
  - 2026-12-08 状态（并发）：singleflight 只合并同一 `api` 副本内的调用；跨副本由端点的 generation 比较并交换决定。第一个唤醒在项目锁下把端点从 `idle` 迁移到 `starting` 并分配新的 `compute_id`；交换失败的副本读到 `starting`，用同一 `compute_id` 调用 `StartCompute`，运行时把它当作同一个 Compute：Docker 运行时在 inspect 与 create 之间遇到另一副本已创建的容器（名称冲突 `409`）时返回该容器而不是报错。唤醒 `suspending` 的端点返回 `409 RUNNING_OPERATIONS`（由 Proxy 重试），不启动任何 Compute。唤醒 `restarting` 的端点时，只要旧 Compute 仍在运行就等待：`restart_compute` 会先干净地终止旧 Compute 再启动新的，若先启动新的，会替换旧 Compute 并跳过其关闭流程；旧 Compute 消失后唤醒才加入启动，因此在 terminate 之后中断的 `restart_compute` 不会让端点卡住。挂起路径用运行时中那个 Compute 自己的 `compute_id` 签发的 token 去终止它（`compute_ctl` 会校验该声明），与端点行记录的 ID 无关。测试：`TestConcurrentWakeAcrossReplicas`（`apps/server/internal/app`）向三个共享同一数据库与缓存总线（设置了 `PIGEON_TEST_VALKEY_URL` 时用 Valkey，否则用 PostgreSQL）的 `api` 副本并发发出 60 个 `wake_compute` 调用，后端是挂在假 `compute_ctl` 后面的假运行时；它检查每轮只创建一个 Compute、所有调用方拿到相同地址，以及 `suspend_compute` 进行中时返回 `409` 且不启动。`libs/control` 中的 `testing/synctest` 测试（`race_test.go`、`wake_restart_test.go`）覆盖：缩容到零扫描期间 Compute 被唤醒或重启替换、挂起期间的唤醒、重启与唤醒竞争，以及 terminate 的 `compute_id` 与端点行不一致。在 compose 上，`apps/server/e2e` 向已挂起的 Endpoint 并发打开 20 个 Proxy 连接，检查它们背后只有一个 PostgreSQL 实例，且 Docker 事件中 Compute 容器只创建一次、启动一次（2026-12-08 通过，单个 `api` 副本）。
- **挂起判定**：`compute_ctl` 每 500 ms 更新一次 `last_active`（已内置豁免：客户端连接、`application_name != 'walproposer'` 的 walsender、活跃订阅、autovacuum worker），Pigeon 只需轮询 `GET /status` 并比较 `last_active` 与 `suspend_timeout_seconds`。`compute_ctl` **不会自行挂起**，判定与执行均由 Pigeon 负责：`POST /terminate?mode=fast`（返回最终 LSN）→ 删除 NeonVM → 递增 generation。
  - 2026-12-07 状态（于 `neon` @ `9df141174` 核对：`compute_tools/src/monitor.rs` `MONITOR_CHECK_INTERVAL`、`libs/compute_api/src/responses.rs` `ComputeStatusResponse.last_active`，首次活动前为 `null`）：`worker`/`all` 角色在 `control.Sweeper`（`libs/control/sweep.go`）之上运行两个 River 周期任务（`libs/jobs` `PeriodicTask`；由 River 选出的 leader 入队，按任务与周期去重）。**缩容到零**（`--scale-to-zero-interval`，默认 15 s）对每个 `active` 且运行时中 Compute 以相同 `compute_id` 运行的端点读取 `last_active`（尚无活动时取 `start_time`），空闲达到其解析后的挂起超时即挂起。**回收器**（`--reaper-interval`，默认 1 min）接管 `failed` 端点、Compute 已消失、被替换或已退出的 `active` 端点，以及超过 `--compute-stale-after`（默认 5 min，必须大于 `--wake-timeout`，以免干扰进行中的唤醒）未变化的 `starting`/`restarting`/`suspending` 端点；它还会停止端点已删除或未知的运行时 Compute。两种扫描都经过冲突矩阵：在同一事务中调度 `suspend_compute` Operation 并把端点迁移到 `suspending`（generation 比较并交换），使唤醒看到端点忙碌而不是与 Operation 竞争；存在冲突未完成 Operation 的端点留到下次扫描。`suspend_compute` 处理器执行 terminate、停止 Compute 并落到 `idle`，下次唤醒启动新的 Compute。**Compute 事件日志**（`compute_events`）由存储层在每次端点迁移的同一事务中写入：新 `compute_id` 接管时写 `start`（按 `min_cu`），放弃一个 `compute_id`（进入 idle，或被唤醒、重启替换）时写 `suspend`。`cu_change` 随 autoscaler 集成（Phase 1b）加入。每次扫描每组状态最多读取 10 000 个端点，按 `updated_at` 从旧到新。
- **热迁移**：节点饱和时由 autoscale-scheduler 发起 `VirtualMachineMigration`；迁移后 Pod IP 改变而 `extraNetIP` 不变，这正是唤醒地址必须使用 `extraNetIP` 的原因。
- **Time Travel 查询**：Proxy 将连接参数 `neon_lsn` / `neon_timestamp` 透传为 `wake_compute` 的 `options[lsn|timestamp]`，Pigeon 据此启动一个 `ComputeMode::Static(lsn)` 的临时只读 Compute（`compute_ctl` 自动续租该 LSN），不计入 `max_active_computes`，空闲即回收。
  - 实现（2026-12-08）：`control.Computes.WakeTimeTravel`。hook 读取 `options[lsn]`（`X/X`）或 `options[timestamp]`（RFC 3339）；两者同时给出、格式错误、时间戳在未来、时间戳早于保留的历史（`get_lsn_by_timestamp` 的 kind 为 `past` 或 `nodata`），或 LSN 不在分支当前 Timeline 的 `[min_readable_lsn, last_record_lsn]` 内（经 storcon 取 pageserver 的 timeline 信息，`HistoryReader.ReadableLsns`），都答复 `400 WRONG_LSN_OR_TIMESTAMP`；存储故障答复可重试的 `503`。不创建分支：Compute 直接按该 LSN 读取端点所在分支的 Timeline。每个端点、Timeline、LSN 至多一个 Compute（`time_travel_computes`，随端点、项目、分支和 Timeline 级联删除），以固定 0.5 CU、runtime key `<endpoint>-tt-<sha256(timeline/LSN) 的 12 位十六进制>` 与端点自己的 Compute 并行运行，从不改动端点状态；同一时间点的并发唤醒共享一次启动，启动失败会删除该 Compute 及其行。拉取 spec 时按 compute ID 找到它，得到该 Timeline 上的 `Static(lsn)`，不预热、不删除订阅、不自行挂起。周期任务 `time_travel_reaper`（`control.Sweeper.ReapTimeTravel`，`--time-travel-reap-interval`，默认 15 秒）停止空闲达 `--time-travel-idle`（默认 30 秒，依据 compute_ctl 的 `last_active`）的 Compute、已退出或在 `--compute-stale-after` 内未就绪的 Compute，以及端点或项目已不再接受连接的 Compute，然后删除其行；孤儿扫描不动有对应行的 Compute。待办：这些 Compute 尚未计入 CU 计量，计费注解里是 runtime key；也没有按项目的数量上限。
- **准入控制**：并发活跃 Compute 数（只计非默认分支上的 Compute；默认分支与已挂起的 Compute 不计入）超过 `max_active_computes` 时，新 Compute 保持挂起并返回明确错误。
- **镜像更新与维护**：Compute 镜像（含 PG 小版本与安全补丁）只在 Compute 重启时生效。Pigeon 记录每个 Compute 的镜像版本与连续运行时长，在项目的 `maintenance_window`（星期 + UTC 时段）内对超过阈值（默认 28 天）未重启的 Compute 发起滚动重启，并提前发出 `maintenance_scheduled` 事件。重启与挂起后的缓存预热依赖 `endpoint_storage` 组件：ComputeSpec 设置 `endpoint_storage_addr`/`endpoint_storage_token`、`offload_lfc_interval_seconds` 与 `autoprewarm`，`compute_ctl` 会周期性将 LFC 状态卸载到 `{tenant}/{timeline}/{endpoint}/lfc_state` 并在启动时预热。不缩容的 Compute（含 > 16 CU 固定规格）必须依赖此机制才能拿到更新。
  - 实现（2026-12-08）：`libs/control/maintenance.go`。每次 Compute 启动（唤醒、`start_compute`）和 `restart_compute` 都把它所用的镜像记为 `endpoints.image_version`（即配置的 `--compute-image`，以 `ComputeLaunch.Image` 传给运行时），并与 `last_start_time` 一起出现在 `Endpoint` API 消息中。项目的 `maintenance_window`（`pigeon.project.v1.MaintenanceWindow`：ISO `weekdays` 1–7，周一为 1；`start_time` 与 `end_time` 为同一天内的 UTC `HH:MM`，至少 1 小时，由 protovalidate 与 `core.MaintenanceWindow.Validate` 校验）可在 `CreateProject`/`UpdateProject` 中设置；未设置时使用服务端默认值 `--maintenance-window`（`"<weekdays> <HH:MM>-<HH:MM>"`，星期可写列表或区间，默认 `1-7 03:00-04:00`）。修改窗口会清除尚未执行的计划。`maintenance` 周期任务（`control.Sweeper.Maintain`，`--maintenance-interval`，默认 5 分钟；需要有可比较的 Compute 镜像）检查有计划或有到期端点的项目。到期端点指：`active`、`max_cu` ≤ 16、`image_version` 与当前镜像不同（未记录也算不同）、在窗口开始前已运行至少 `--maintenance-after`（默认 28 天），且没有未结束的 `restart_compute` 或 `suspend_compute`。它在项目锁下把只读字段 `maintenance_scheduled_for` 设为距今至少 `--maintenance-notice`（默认 24 小时）的第一个窗口，并在同一事务中排入 `maintenance.scheduled` webhook（`pigeon.metering.v1.MaintenanceScheduled`：项目、窗口起止时间、端点 ID；仅在设置 `--webhook-url` 时发送）。到了该窗口内，它对每个到期端点按 `RestartEndpoint` 的方式调度 `restart_compute`，冲突检查相同：被其他 Operation 占用的端点等到窗口内的下一次运行。全部调度后清除计划。窗口错过（worker 停机）时重新调度并重新通知；已无到期端点（Compute 已挂起，或因其他原因重启而记录了当前镜像）时清除计划。与 Neon 不同，已在当前镜像上的 Compute 不会被重启。重启后的预热沿用已配置的 `endpoint_storage` 路径。尚未完成：窗口外的紧急维护、对 16 CU 以上 Compute 的逐个通知，以及撤销计划时的通知。
- **会话状态**：挂起/重启会丢失临时表、预备语句、内存统计与 `pg_stat_statements` 数据，这是产品语义，需在 API 文档中说明。

### 4.5 角色与凭据

- 角色、数据库均为**分支级**资源，创建子分支时继承父分支的角色与密码（受保护分支可配置为重新生成密码。状态 2026-12-08：`Project.protected_child_passwords`（由 `UpdateProject` 设置）使受保护分支的子分支继承的每个角色在建分支的同一事务中获得新 verifier；`CreateBranchResponse.role_passwords` 返回一次密码（幂等重放时不返回），子分支的 Compute 启动时 spec 带着新 verifier，由 `compute_ctl` 设置密码）；每分支最多 500 个角色。
- 经 API 创建的角色加入 `neon_superuser`；保留名称：`pg_*`、`neon_superuser`、`cloud_admin`、`zenith_admin`、`public`、`none`、`web_access`、`token_roles`；保留数据库名：`postgres`、`template0`、`template1`。
- Pigeon 只持久化 SCRAM-SHA-256 校验值（`SCRAM-SHA-256$<iter>:<salt>$<StoredKey>:<ServerKey>`）：Proxy 从 `get_endpoint_access_control.role_secret` 取得它，ComputeSpec `cluster.roles[].encrypted_password` 以 `SCRAM-SHA-256` 开头时 `compute_ctl` 原样写入，二者共用同一份数据。
- 逻辑复制开关为**单向**操作：开启后 `wal_level=logical` 不可回退，并触发项目内所有 Compute 的滚动重启 Operation。状态 2026-12-08：已实现为 `UpdateProjectRequest.enable_logical_replication` → `Project.logical_replication`；`loadConfig` 在 spec 设置中加入 `wal_level=logical`，项目未处于 Suspended 时，更新为每个端点调度一个 `restart_compute`。
- 2026-12-08 状态：`AccessService`（`libs/proto/pigeon/access/v1`、`libs/control/access.go`）提供角色的创建、列举、删除与重置密码，数据库的创建、列举与删除（须指定已存在的 owner 角色），以及项目 IP 白名单的读取与整体替换。
  - 密码由服务端生成（`RoleSecret`，在 `apps/server` 中装配），只在创建或重置调用本身的响应中返回；只存储校验值，因此重放的幂等请求不返回密码。拥有数据库的角色不能删除（`FAILED_PRECONDITION`）。设置了 `ProjectLimits.max_roles_per_branch` 时，500 个角色的上限取该值。
  - 删除的角色与数据库保留墓碑行（`deleted_at`），子分支继承墓碑，重新创建同名对象时清除。每份 spec（无论拉取还是推送）都把墓碑作为 ComputeSpec `delta_operations` 携带（先 `delete_db`，后 `delete_role`），因此错过删除的 Compute 仍会删掉它们。两者在 `compute_ctl` 中都是幂等的：`DROP DATABASE IF EXISTS … WITH (FORCE)`，以及在把角色的对象转给各数据库 owner 之后执行 `DROP ROLE IF EXISTS`（`compute_tools/src/spec_apply.rs`、`libs/compute_api/src/spec.rs` `DeltaOp`，2026-12-08 于 `neon` @ `9df141174` 核对）。已知限制：若在删除到达运行中的 Compute 之前重新创建同名数据库，会沿用旧数据库及其数据。
  - 当分支的 `read_write` 端点有 Compute 时，角色、数据库与白名单的变更与一个 `apply_config` Operation 在同一事务中提交（§5.1）。提交之后，角色变更发布 `/role_setting_update`，白名单变更发布 `/project_settings_update`。
  - IP 白名单为项目级（最多 100 条，可选 `protected_branches_only`）。每条为单个 IP、`a-b` 范围或 CIDR，用 `pgident.ParseIPPattern` 校验，与 Proxy 的 `parse_ip_pattern`（`proxy/src/auth/credentials.rs`）一致；Proxy 会跳过无法解析的条目，并把空列表视为全部放行。Proxy 对其在 `allowed_ips` 中收到的列表执行校验；尚无端点级白名单。
  - `CreateProject` 同时创建默认分支的 owner 角色与数据库，与 Neon 一致：默认由 `neondb_owner` 拥有 `neondb`，请求可用 `database_name`、`role_name` 指定（角色默认为 `<database>_owner`）。生成的密码在 `CreateProjectResponse.password` 中返回一次，规则与 `CreateRole` 相同。设置 `--proxy-domain` 时，响应还携带 `connection_uris`：直连与连接池两种 `postgresql://<role>:<password>@<endpoint_id>[-pooler].<domain>/<database>?sslmode=require`（`pgident.ConnString`）。第一个 Compute 会随 spec 拉取二者，因此不调度 `apply_config`。2026-12-08 状态。

### 4.6 可观测性的两条管线

1. **控制面自身遥测**：Pigeon 进程的 OTel trace/log/metric，指标保持低基数。
2. **租户遥测**：Compute 镜像内置 `sql_exporter`（`:9399`，另有供 autoscaling 使用的 `:9499`）、`postgres_exporter` 与 `pgbouncer_exporter`，**没有 node_exporter**，主机级指标需由 NeonVM/autoscaler-agent 侧补齐或在镜像中追加；Postgres 日志由 ComputeSpec `logs_export_host` 指定 rsyslog 目标导出。上述数据按 `project_id`、`endpoint_id`、`branch_id`、`compute_role` 打标签，经独立的 Collector 按项目路由到 OTLP/Prometheus 远端或上层平台。挂起期间与 Time Travel 等临时 Compute 不产生租户遥测。

两条管线物理隔离，避免租户高基数标签进入控制面指标存储。

2026-12-08 状态（控制面遥测）：trace、metric 与日志均已装配。

- **初始化。** `apps/server/internal/telemetry` 是唯一构建 OTel SDK 的包，其余代码都从它取得 provider。它通过 `autoexport` 读取标准 `OTEL_*` 环境变量。当 `OTEL_TRACES_EXPORTER` / `OTEL_METRICS_EXPORTER` / `OTEL_LOGS_EXPORTER` 指定了导出器（`otlp`、`console`，metric 还可用 `prometheus`），或设置了 OTLP 端点（`OTEL_EXPORTER_OTLP_ENDPOINT`，或该信号自己的 `_TRACES_ENDPOINT` / `_METRICS_ENDPOINT` / `_LOGS_ENDPOINT`）时，该信号才会导出。两者都没有，或设置了 `OTEL_SDK_DISABLED=true` 时，该信号使用 no-op provider。OTLP 协议、采样器（`OTEL_TRACES_SAMPLER`，默认 parent-based always-on）、批处理与导出间隔也由这些变量决定。资源属性包含 `service.name`（默认 `pigeon`，可由 `OTEL_SERVICE_NAME` 覆盖）、`service.version` 与 `pigeon.role`。这些 provider 同时设为全局 provider，Docker 客户端自带的 `otelhttp` 使用它们。
- **API。** `otelconnect` 是每个 Connect 处理器最外层的拦截器，因此 Connect、gRPC、gRPC-Web 与 REST 调用（Vanguard 调用同一组处理器）都有服务端 span 与 `rpc.server.*` 指标，被拒绝的调用也不例外。调用方的 W3C trace context 成为 span link 而非父 span（`otelconnect` 的默认行为；调用方位于 Pigeon 之外）。
- **Hook。** `telemetry.HTTPMiddleware`（`otelhttp`）在注册处包装每个数据面 hook：Proxy `cplane-v1` 路由、`compute_ctl` 的 spec 拉取与 storcon 的 `notify-attach` 和 `notify-safekeepers`，位于鉴权之外，因此被拒绝的调用也计入。span 名称与 `http.route` 是路由模板（`GET /proxy/api/v1/endpoints/{endpoint_id}/jwks`），而不是原始路径；含端点与 Compute ID 的路径和查询只留在 span 上。`http.server.*` 指标只带方法、scheme、协议、状态码与路由。调用方的 W3C trace context 成为父 span，hook 发出的查询在其 span 下被追踪。
- **数据库。** `otelpgx` 追踪连接池：每条查询一个 span，带 SQL 文本但不带参数，且只在请求或任务的 trace 内创建，因此 River 的轮询与后台循环不产生 span。它还记录 `db.client.operation.duration` 与 `pgxpool.*` 连接池指标。
- **River。** `otelriver` 装在两个 River 客户端上（worker 的客户端与 api 角色的只插入客户端）：插入与执行 span，以及 `river.*` 指标。任务携带入队请求的 trace context，其执行 span 链接到该请求。
- **标签。** 一个 metric view 从所有指标中删除 `project_id`、`branch_id`、`endpoint_id`、`compute_id`、`operation_id`、`tenant_id`、`timeline_id`、`role_name` 与 `database_name`。`TestAssembleAndServe` 检查导出的数据点：没有任何数据点带这些键，也没有任何属性值包含已存储的项目、分支、端点、Operation、tenant 或 timeline ID。它事先以路径与查询中带已存储端点 ID 的方式调用两个 Proxy hook，并要求其 span 以路由模板命名，且存在 `http.server.*` 指标。
- **日志。** Pigeon 始终向 stderr 写 JSON 行（`log/slog`）。`app.Run` 用 `telemetry.Logger` 包装该 handler：在 span 内带 context 记录的日志获得 `trace_id` 与 `span_id`；导出日志时，同一条记录还经 `otelslog` 桥接（`go.opentelemetry.io/contrib/bridges/otelslog` v0.21.1，仅在 `apps/server` 中使用）进入 log provider，后者从记录的 context 取得 trace context。hook 处理器、Operation worker 与控制服务都用其请求或任务的 context 记录日志。日志记录保留全部属性，包括项目、分支与端点 ID；桥接不记录任何 metric，因此上述 metric view 不受影响。`TestLoggerExportsWithTrace` 检查两路输出。
- **关闭。** HTTP 服务器与 River 停止后，provider 在 5 秒内刷新并关闭；log provider 最后关闭。
- **未完成。** 主监听端口上的 `/metrics` 路由（`OTEL_METRICS_EXPORTER=prometheus` 会在自己的端口上提供，默认 9464）；Pigeon 自有的控制面指标，例如 Operation 结果。

---

## 5. 核心集成契约

### 5.1 Pigeon ↔ Neon 数据面边界

**兼容基线**：以下契约已对照源码核实，基线为 `neon` @ `fa504217c`（2026-08-31）与 `neon-autoscaling` @ `a4bce09e`（2025-09-23）。升级任一仓库时须重新核对本节，并以契约测试（录制的请求/响应样例）兜底。

Pigeon 通过 6 条接口与 Neon 数据面交互，无需改动 Neon 核心业务逻辑：

1. **Pigeon → `storage_controller`（EdDSA JWT；`/v1/...` 用 `pageserverapi` scope，`/control/v1/...` 用 `admin` scope）**：
   - Tenant 创建/删除与配置：`PATCH /v1/tenant/config`（`pitr_interval`、`gc_horizon`、`lsn_lease_length` 等，见 §4.1）。
   - Timeline：`POST /v1/tenant/:id/timeline` 的 Branch（`ancestor_timeline_id` + `ancestor_start_lsn`）、Bootstrap（`pg_version`）与 ImportPgdata 三种模式；`PUT .../archival_config`；`PUT .../detach_ancestor`。
   - 只读查询（`get_lsn_by_timestamp`、`lsn_lease` 等）经 storcon 透传到 pageserver。
   - 2026-12-07 状态（已对照 `neon` @ `9df141174` 核实）：`worker`/`all` 角色经 `core.Storage` 端口（`libs/control/storage.go`）执行 `create_timeline`、`delete_timeline`、`tenant_config` 与 `delete_tenant`，端口由 `libs/neon/storcon/storage.go` 基于 storcon 实现。根分支的 `create_timeline` 创建 Tenant（带 `pitr_interval`）与 Bootstrap timeline；子分支从祖先的指定 LSN 或 head 分叉。每个调用都可安全重复：storcon 的 Tenant 创建是幂等的（`storage_controller/src/service.rs` `do_tenant_create`）；Tenant 删除是同步的，`404` 表示已删除（`http.rs` `handle_tenant_delete`）；Timeline 删除在 pageserver 仍在删除时返回 `409`，完成后返回 `404`（`http.rs` `deletion_wrapper`）；Timeline 创建在请求与幂等键一致时返回已有 timeline，否则返回 `409`（`pageserver/src/tenant.rs` `CreateTimelineIdempotency`）。该幂等键保存的是解析后的起始 LSN，因此父分支前进后，重试“从 head 分叉”的创建可能冲突；遇到 `409` 时 Pigeon 读取该 timeline，若祖先（以及请求时指定的 LSN）或 Bootstrap 的 `pg_version` 一致则视为成功。`400`/`406`（例如分叉点超出历史窗口，`pageserver/src/http/routes.rs` `timeline_create_handler`）以及 Tenant 或祖先不存在会使 Operation 失败；其余错误重试。结果记录在 `timelines` 上：`state`（`creating` → `ready`）、pageserver 选定的分叉点 `ancestor_lsn`，以及 `deleted_at`。查询节点（`GET /control/v1/node/:id`）需要 `infra` scope。
2. **`storage_controller` → Pigeon（`--control-plane-url` + `--control-plane-jwt-token`，非开发模式必配）**：
   - `PUT notify-attach {tenant_id, preferred_az, stripe_size, shards:[{node_id, shard_number}]}`：Pigeon 将 `node_id` 映射为 pageserver 地址，更新该 Tenant 所有运行中 Compute 的 `pageserver_connection_info` 并 `/configure`。
   - `PUT notify-safekeepers {tenant_id, timeline_id, generation, safekeepers:[{id, hostname}]}`：更新 `safekeepers_generation` 与 `safekeeper_connstrings`。
   - `PUT import_complete {tenant_id, timeline_id, error}`：ImportPgdata 完成回调，推进对应 Operation。
   - 响应语义：`2xx` 已生效，storcon 不再发送相同请求；`423` 表示“已记录但暂未应用”：本次 reconcile 失败，storcon 稍后重发；`429` 让 storcon 退避 5 s；`502/503/504` 重试；`400/401/403` 视为致命；其他状态码与 `423` 一样使 reconcile 失败。
   - 2026-12-08 状态（于 `neon` @ `d7905b12f` 核对：`storage_controller/src/compute_hook.rs` `NotifyAttachRequest`、`ComputeHookTenant::maybe_send`、`do_notify_iteration`、`ComputeHook::new`；`storage_controller/src/main.rs` `Secrets`）：已实现 `notify-attach`。`notify-safekeepers` 也已实现（见下文）；`import_complete` 尚未实现。
     - 线上契约：storcon 发送 `PUT {control_plane_url}/notify-attach`，带 `Authorization: Bearer <control_plane_jwt_token>`，超时 10 s，最多 32 个并发请求。未分片 Tenant 的 `stripe_size` 为 `null`，只有分片 `0`；分片 Tenant 只在所有分片都已 attach 后才发送，并带 `stripe_size`。请求只用 `node_id` 指明 pageserver。storcon 记住上一次以 `2xx` 送达的请求并跳过相同请求，但任何失败之后都会重发，且重启后的 storcon 不记得已发送的内容，因此该回调必须幂等。
     - 服务方式：在 `--topology storcon` 下，`api`/`all` 角色提供 `PUT /storcon/notify-attach`（storcon 以 `--control-plane-url http://<pigeon>/storcon` 启动）。Pigeon 经 `GET /control/v1/node/:id`（`infra` scope，因此 `api` 角色也需要 `--storcon-url`）把每个 `node_id` 解析为 `postgres://no_user@<listen_pg_addr>:<listen_pg_port>`，即 storcon 自身 `neon_local` 通知所用的形式，再由 `control.Service.NotifyAttach` 把放置信息写入 `tenant_shards`（每个分片一行：分片数、stripe 大小、节点、pageserver URL、首选 AZ）。Compute spec 随后从中取得 `pageserver_connection_info`（`hook.StoredTopology`）；若设置了 `--pageserver-url`，它是 storcon 尚未上报的 Tenant 的回退，未设置时 spec 拉取返回 `503`，`apply_config` 重试。`--topology static`（默认，用于本地单 pageserver 环境）保留静态拓扑，不提供该回调。
   - 2026-12-08 状态（`notify-safekeepers`，于 `neon` @ `b4ca0cb8a` 核对，自 `fa504217c` 起未变：`storage_controller/src/compute_hook.rs` `NotifySafekeepersRequest`、`SafekeeperInfo`、`ComputeHookTimeline`；`storage_controller/src/service/safekeeper_service.rs` `cplane_notify_safekeepers`、`tenant_timeline_safekeeper_migrate`；`libs/pageserver_api/src/controller_api.rs` `SafekeeperDescribeResponse`）：已实现。
     - 线上契约：`PUT {control_plane_url}/notify-safekeepers`，bearer token、超时与状态码处理同 `notify-attach`，按 timeline 发送：`{tenant_id, timeline_id, generation, safekeepers: [{id, hostname}]}`。`generation` 是 safekeeper 成员配置的代数，为只增不减的 `u32`；`hostname` 仅供调试，可能为 `null`。storcon 只在迁移 timeline 的 safekeeper 时发送：改变成员配置之前先发送联合配置（新旧成员的并集），之后再以下一代发送新成员。它跳过代数已送达的请求，自身也忽略更旧的代数，但失败或重启后会重发。
     - 服务方式：与 `notify-attach` 并列，同样需要 `--topology storcon` 与同一 token。Pigeon 经 `GET /control/v1/safekeeper/:id`（`infra` scope）把每个 `id` 解析为 `<host>:<port>`，即 storcon 交给 Compute 的地址（`safekeeper.rs` `get_safekeeper_id`），再由 `control.Service.NotifySafekeepers` 把该集合写入 `timeline_safekeepers`（每个 safekeeper 一行，附代数）。代数不比已存储的更新时不做任何改变；更新的代数替换该集合，并在同一事务中、持有项目锁，为以该 timeline 为当前 timeline 的每个存活分支上处于 starting、active 或 restarting 的 Compute（包括只读 Compute）调度 `apply_config`。Compute spec 随后从中取得 `safekeeper_connstrings` 与 `safekeepers_generation`（`hook.StoredTopology`）；没有上报集合的 timeline 使用 `--safekeepers`，不带代数。`PurgeProject` 会清除该 Tenant 的集合。
     - 初始集合（2026-12-08，于 `neon` @ `b4ca0cb8a` 核对：`libs/pageserver_api/src/models.rs` `TimelineCreateResponseStorcon`、`SafekeepersInfo`、`SafekeeperInfo`；`storage_controller/src/service.rs` `tenant_timeline_create`；`storage_controller/src/service/safekeeper_service.rs` `tenant_timeline_create_safekeepers`、`tenant_timeline_locate`；`storage_controller/src/http.rs` `handle_tenant_timeline_locate`；`libs/safekeeper_api/src/models.rs` `TimelineLocateResponse`）：storcon 只在创建 timeline 的响应中报告其最初的 safekeeper，而不经过该回调。该响应是 pageserver 的 `TimelineInfo` 外加一个字段 `safekeepers: {tenant_id, timeline_id, generation, safekeepers: [{id, hostname}]}`；除非 storcon 带 `--timelines-onto-safekeepers` 运行（且创建既非只读也非导入），该字段为 `null`。storcon 先在 pageserver 上创建 timeline，遇到 pageserver 错误即停止，因此只有创建成功时才会执行 safekeeper 步骤。重复创建时，storcon 保留第一次存下的成员配置（及其代数，之后的迁移可能已提高它），但响应中返回的是重新挑选的列表，可能与之不同。因此 Pigeon 不采用响应中的列表：当 `safekeepers` 非空时，`storcon.Storage.CreateTimeline` 通过 `GET /debug/v1/tenant/:tenant_id/timeline/:timeline_id/locate`（`admin` scope；`{generation, sk_set, new_sk_set}`）读取已存的成员配置，迁移期间取 `sk_set` 与 `new_sk_set` 的并集（联合配置，与该回调发送的一致），并按上文解析每个成员。从 head 分支的重试若因祖先已前进而冲突，则以该 timeline 实际解析出的分支点重新创建，这与 pageserver 的幂等键一致，从而 safekeeper 步骤得以执行。`create_timeline`（项目与分支创建）和 `restore_branch` 在将 timeline 标记为 ready 的同一事务中、在项目锁下按同样的“更新代数”规则记录该集合，因此该回调已送达的更高代数集合会保留，之后的通知仍然优先。不调度 `apply_config`：尚未 ready 的 timeline 上没有运行中的 Compute。响应为 `null` 时不记录任何内容，Compute 回退到 `--safekeepers`。
     - `--timelines-onto-safekeepers`（2026-12-08）：Pigeon 已支持；2026-12-08 compose 端到端测试已在真实 storcon 上启用它并通过。部署前提：每个 safekeeper 都已在 storcon 注册（`POST /control/v1/safekeeper/:id`），且其调度策略设为 `active`（`neon_local` 两者都做：`control_plane/src/storage_controller.rs` `register_safekeepers`）；至少有 `--timeline-safekeeper-count`（默认 3）个位于不同 AZ 的 active safekeeper，因为 `safekeepers_for_new_timeline` 每个 AZ 选一个，否则创建失败，而 storcon 只在 `--dev` 下接受小于 3 的数量（`storage_controller/src/main.rs`）；`--control-plane-url` 指向 Pigeon 的 `/storcon`，且 Pigeon 以 `--topology storcon` 运行；`--safekeepers` 仍需配置，供开启该参数之前创建、storcon 不管理的 timeline 使用。storcon 在删除 timeline 与 tenant 时也会自行删除 safekeeper 上的数据（`tenant_timeline_delete_safekeepers`、`tenant_delete_safekeepers`）。compose 环境运行的就是这一配置（2026-12-08，`deploy/compose/compose.yaml`）：Pigeon 以 `--topology storcon` 运行；storcon 带 `--control-plane-url=http://pigeon:8080/storcon`、与 `PIGEON_STORCON_HOOK_TOKEN` 相同的 `CONTROL_PLANE_JWT_TOKEN` 以及 `--timelines-onto-safekeepers`；三个 safekeeper 分别位于 `local-1` 至 `local-3` 区域。一次性的 `storcon-init` 服务用上述两个调用注册它们并设为 active，在 storcon `/ready` 之前不断重试。自 2026-12-08 起 storcon 在其中以严格模式运行，不带 `--dev`，整个环境都校验由 Pigeon 密钥签发的 JWT（§5.1 第 4 项“存储鉴权”）；三个区域满足严格模式对 safekeeper 数量的要求。`compose.static.yaml` 恢复静态拓扑（只有 `safekeeper1` 交给 Compute），并保留严格鉴权与严格模式要求的 `--control-plane-url`（若缺少它，`--dev` 模式虽能启动，却会在第一次 Compute 通知时对缺失的 URL 执行 unwrap，`compute_hook.rs`）；在静态拓扑下 Pigeon 对这些回调返回 `404`。`apps/server/e2e` 在 storcon 拓扑下检查项目与分支的 Compute 是否使用 storcon 为其 timeline 报告的 safekeeper 与代数（`locate`），通过 `neon.safekeepers` 读回。两个文件都通过了 `docker compose config`；由于 `neon` 与 v19 Compute 镜像尚未构建，该环境尚未运行。
   - 2026-12-08 状态（`import_complete`，于 `neon` @ `b4ca0cb8a` 核对：`storage_controller/src/timeline_import.rs` `ImportCompleteRequest`、`UpcallClient::notify_import_complete`）：未提供。线上契约很简单（`PUT {control_plane_url}/import_complete {tenant_id, timeline_id, error}`，每秒重试直至 `2xx`），但它报告的是由控制面发起的 timeline 导入（timeline 创建的 `import_pgdata` 模式）的结束，而 Pigeon 不发起任何导入。在导入功能存在之前它保持未完成，届时也将确定它推进哪个 Operation。意外的调用得到 `404`，storcon 会记录并重试。
     - 推送变更：放置信息与已存储的不同（pageserver、分片数或 stripe 大小）时，同一事务为该 Tenant 所属项目中处于 `starting`、`active` 或 `restarting` 的每个端点（包括只读副本）调度 `apply_config`（`compute_ctl` `/configure`，同 §4.4），提交后 Pigeon 返回 `200`。因此向 Compute 的投递是异步但持久的：Operation 由 River 重试，而 Neon 的控制面是在应答前完成应用。这些 `apply_config` Operation 跳过冲突检查，所以回调不会因运行中的 Operation 返回 `423`：同一分支或整个项目上更早的 Operation 仍先执行（同一分支或无分支的更早 Operation 未结束时，任务执行器会让该 Operation 等待：`core.Tx.HasEarlierUnfinishedOperation`），且 `apply_config` 在执行时才读取端点。项目行锁让回调与 Compute 启动有序：要么启动先提交、端点处于 `starting`，要么新 Compute 拉取到新的放置信息。重复请求得到相同放置信息，不调度任何东西；仅首选 AZ 变化时只存储、不推送。没有项目或属于已删除项目的 Tenant 只存储、不做其他处理；清理（§4.1）删除该 Tenant 的行。状态码：`200` 已提交；`400` 格式错误或不完整（对 storcon 为致命）；`401` token 错误；节点查询失败或存储错误返回 `503`（storcon 重试）。
     - 鉴权缺口：storcon 把 `--control-plane-jwt-token`（或 `CONTROL_PLANE_JWT_TOKEN`）作为不透明的静态 bearer 发送，既不签发也不刷新。Pigeon 以常量时间与 `PIGEON_STORCON_HOOK_TOKEN` 比较，它与 Proxy 的 token 一样是共享密钥。它没有过期时间和 scope，轮换需要以新值重启 storcon 与 Pigeon；Pigeon 同一时间只接受一个 token。
3. **`proxy` → Pigeon（`cplane-v1` 协议，`--auth-backend control-plane --auth-endpoint <base>`，Bearer `NEON_PROXY_TO_CONTROLPLANE_TOKEN`）**：Pigeon 在 `<base>` = `http://<pigeon>/proxy/api/v1` 下提供该协议；不带结尾斜杠，因为 Proxy 会再追加一个路径段。
   - Endpoint ID 取自 SNI 首个标签、`options=endpoint=<id>` 或密码前缀 `endpoint=<id>;<pw>`；Proxy 内**没有** PgBouncer 逻辑，`endpointish` 以 `-pooler` 结尾时由 Pigeon 在 `wake_compute` 中返回 `6432` 端口。
   - `GET get_endpoint_access_control?endpointish&role&...` → `{role_secret, project_id, allowed_ips, allowed_vpc_endpoint_ids, block_public_connections, block_vpc_connections, rate_limits}`。响应里**没有“冻结”字段**，冻结只能以错误表达。
   - `GET wake_compute?endpointish&options[...]` → `{address: "host:port", aux: {endpoint_id, project_id, branch_id, compute_id, cold_start_info}}`。
   - `GET endpoints/{id}/jwks` → JWT 鉴权（pg_session_jwt / Data API）所需的 JWKS 列表。
   - 错误体：`{error, status: {code, message, details: {error_info: {reason}, retry_info: {retry_delay_ms}, user_facing_message: {message}}}}`。`reason` 决定 Proxy 行为：`ENDPOINT_NOT_FOUND`/`ENDPOINT_DISABLED`/`WRONG_LSN_OR_TIMESTAMP` 等为不可重试；`RUNNING_OPERATIONS`/`LOCK_ALREADY_TAKEN`/`ENDPOINT_IDLE`/`PROJECT_UNDER_MAINTENANCE` 或携带 `retry_info` 的为可重试；`*_QUOTA_EXCEEDED`/`ACTIVE_ENDPOINTS_LIMIT_EXCEEDED` 为配额错误。错误在 Proxy 缓存 30 s（或 `retry_delay_ms`）。Pigeon 的错误映射：端点不存在为 `404 ENDPOINT_NOT_FOUND`；项目冻结或已删除为 `406 ENDPOINT_DISABLED`；达到 `max_active_computes` 为 `423 ACTIVE_ENDPOINTS_LIMIT_EXCEEDED`；计算节点正在挂起为 `409 RUNNING_OPERATIONS` + `retry_info`；计算节点未及时就绪或其他暂时性故障为 `503` + `retry_info`。
   - **缓存与失效**：Proxy 缓存访问控制信息 4 分钟（按去掉 `-pooler` 的 Endpoint 归一化），唤醒结果按空闲 4 分钟缓存且仅在连接 Compute 失败时淘汰。改密、白名单变更、冻结必须由 Pigeon 向 Valkey 频道 `neondb-proxy-ws-updates` 发布 `{"topic": "/endpoint_settings_update" | "/project_settings_update" | "/role_setting_update" | "/account_settings_update", "data": "<json>"}`，Proxy 会在 20 s 后再失效一次以覆盖竞态。
     - 2026-12-07 状态（于 `neon` @ `9df141174` 核对：`proxy/src/redis/notifications.rs`、`proxy/src/util.rs` `deserialize_json_string`）：`data` 是序列化成字符串的 JSON 对象：`/project_settings_update` 为 `{"project_id"}`，`/endpoint_settings_update` 为 `{"endpoint_id"}`，`/role_setting_update` 为 `{"project_id", "role_name"}`（也接受复数形式的 `*_ids` 数组）。Proxy 只有以 `--redis-auth-type plain --redis-plain redis://…` 启动时才订阅（`proxy/src/binary/proxy.rs`）。`libs/cache` 通过 `core.CacheInvalidator` 发布这些消息，`control` 在事务提交之后调用它，绝不在事务内调用：过早发布会让 Proxy 从旧状态重新填充缓存。当前的触发点是 `UpdateProject`（冻结、限额）、`DeleteProject`、保护状态变化时的 `UpdateBranch`（它会过滤白名单）、`DeleteBranch`（项目级）、`DeleteEndpoint`（端点级）、`SetIPAllowlist`（项目级），以及 `CreateRole`、`ResetRolePassword` 与 `DeleteRole`（`/role_setting_update`）；数据库变更不发布任何消息，因为访问控制结果不依赖它们。投递至多一次：发布失败，或在提交与发布之间崩溃，只会记录日志，代价至多是 Proxy 的 4 分钟 TTL，因此没有引入 outbox 表。`api`/`all` 角色还在进程内用 LRU 缓存成功的 `get_endpoint_access_control` 结果（`--access-cache-size`，默认 10 000；`--access-cache-ttl`，默认 1 min；错误从不缓存）。每个副本订阅同一频道，并把同样的消息应用到自己的 LRU；每次（重新）建立订阅时清空 LRU；与失效竞争的查询结果不会写入。设置 `--valkey-url` 时总线为 Valkey；未设置时 `--cache-bus` 默认使用 PostgreSQL `LISTEN/NOTIFY`（频道 `pigeon_cache_invalidation`，只覆盖 Pigeon 副本），`none` 则只在本进程内失效。
4. **`compute_ctl` ↔ Pigeon**：
   - `compute_ctl` → Pigeon：启动时拉取 `GET /compute/api/v2/computes/{compute_id}/spec`（Bearer `NEON_CONTROL_PLANE_TOKEN`），见 §4.4。
   - Pigeon → `compute_ctl :3080`（外部端口，EdDSA JWT，claims `{compute_id, scope, audience}`）：`GET /status`（`status`、`last_active`、`error`）、`POST /configure`、`POST /terminate?mode=fast|immediate`（返回 LSN）、`/lfc/prewarm`、`/lfc/offload`、`/promote`（只读副本提升）、`/metrics`、`/insights`。`:3081` 为内部端口，不对 Pigeon 暴露。
   - ComputeSpec 关键字段：`cluster{roles, databases, settings}`、`pageserver_connection_info`、`safekeepers_generation`/`safekeeper_connstrings`、`mode`（Primary/Replica/Static(lsn)）、`pgbouncer_settings`、`drop_subscriptions_before_start`、`suspend_timeout_seconds`、`autoprewarm`/`offload_lfc_interval_seconds`/`endpoint_storage_addr`/`endpoint_storage_token`、`remote_extensions`、`logs_export_host`、`audit_log_level`、`storage_auth_token`。
   - 存储鉴权（2026-12-08，对照 `neon` @ `b4ca0cb8a` 核实）：存储服务校验 EdDSA JWT，其 claims 为 `{tenant_id, scope, exp?}`（`libs/utils/src/auth.rs` `Claims`、`Scope`；`exp` 仅在存在时校验，`endpoint_id` 属于 Pigeon 不签发的 `tenantendpoint` scope）。pageserver 接受针对本 tenant 的 `tenant` 与 `pageserverapi`（`pageserver/src/auth.rs`，对 `tenant` scope 会 unwrap `tenant_id`），safekeeper 接受针对本 tenant 的 `tenant` 与 `safekeeperdata`（`safekeeper/src/auth.rs`），storcon 接受路由本身的 scope 或 `admin`（`storage_controller/src/auth.rs`、`http.rs` `check_permissions`）。`compute_ctl` 从 spec 的 `storage_auth_token` 取得 Compute 的 token，以 `NEON_AUTH_TOKEN` 导出给 PostgreSQL（由 `pgxn/neon/libpagestore.c` 与 walproposer 读取），并在 basebackup 与 LSN lease 时用作 libpq 密码（`compute_tools/src/compute.rs`、`lsn_lease.rs`）。开启 `--storage-auth` 后，Pigeon 在其提供或推送的每个 spec 中放入该项目 tenant 的 `tenant` token（`hook.TenantTokens`）。其有效期为 `--storage-token-ttl`，默认不过期：PostgreSQL 只在启动时读取一次 `NEON_AUTH_TOKEN`，token 必须比 Compute 活得更久，而 Neon 自己的工具签发的 tenant token 也不带 `exp`（`control_plane/src/bin/neon_local.rs`）。吊销只能靠轮换签名密钥。`pigeon token` 以相同的 claims 签发存储服务自身的 token（`--scope`、`--tenant-id`、`--ttl`、`--out-dir`），`pigeon token public-key` 打印 storcon 的 `--public-key`、pageserver 的 `auth_validation_public_key_path` 与 safekeeper 的 `--pg-auth-public-key-path`/`--http-auth-public-key-path` 所需的 PEM。compose 环境把这些全部接好（`deploy/compose/compose.yaml`，仅做静态校验）：storcon 以严格模式运行，带 `PUBLIC_KEY`、`PAGESERVER_JWT_TOKEN`（`pageserverapi`）、`SAFEKEEPER_JWT_TOKEN`（`safekeeperdata`）与 `CONTROL_PLANE_JWT_TOKEN`（回调共享密钥）；pageserver 的 HTTP、libpq 与 gRPC 监听均为 `NeonJWT`，上行调用使用 `generations_api` 的 `control_plane_api_token`，访问 safekeeper 使用 `safekeeperdata` 的 `NEON_AUTH_TOKEN`；safekeeper 带两个公钥路径与 `--auth-token-path`（`safekeeperdata`，用于访问对等节点）；`storcon-init` 使用 `admin` token。
5. **Pigeon ↔ NeonVM / neon-autoscaling（Kubernetes API）**：VirtualMachine 必须带标签 `autoscaling.neon.tech/enabled="true"`、`neon/endpoint-id`、`neon/project-id`（可选 `autoscaling.neon.tech/auto-migration-enabled`），注解 `autoscaling.neon.tech/bounds`（CU 上下限）与 `autoscaling.neon.tech/billing-endpoint-id`（否则不计费），并设置 `spec.schedulerName: autoscale-scheduler`。`guest.cpus`/`memorySlots` 的 `min/max/use` 对应 CU；`targetRevision` → `status.currentRevision` 用于确认变更已生效；`status.phase` 与 `extraNetIP` 驱动状态机与路由。autoscaling 仓库**不含**缩容至零逻辑，这一层完全由 Pigeon 负责。
   - 2026-12-08 状态（对照 `neon-autoscaling` @ `618e9f5c` 核实）：`libs/runtime/neonvm` 通过 client-go Informer 读取 VM，范围限定在其命名空间和自己的标签 `pigeon.instance`；进程启动 Informer，等待首次 list 完成（30 秒）后才对外服务，关闭时停止它。写入（创建、删除、上下限 patch）走 API server。在 Informer 送达运行时自己对某个 VM 的写入（写入的 resource version、更新的版本或删除）之前，对该 VM 的读取走 API server；缓存中没有的 VM（可能刚被另一个副本创建）也走 API server；一直未出现的待定写入一分钟后失效。上下限 patch 是以运行时检查过的 resource version 为条件的 merge patch，因此缓存过期会导致冲突，并在新副本上重试。在线调整：webhook 不允许修改 `spec.guest.cpus`/`memorySlots` 的 `min`/`max`（`neonvm/apis/neonvm/v1/virtualmachine_webhook.go`），而 agent 在 `bounds` 注解的范围内伸缩，并在每次 VM 更新时重新读取它（`pkg/api/vminfo.go`、`pkg/agent/watch.go`）。因此 `ResizeCompute` 只在 VM 创建时的范围内改写该注解；超出该范围或固定规格 VM（无 autoscaling 标签，无 vm-monitor）返回 `ErrRestartRequired`，`apply_config` 随即重启计算。`spec.targetRevision` 属于 agent，它与 `cpus.use`/`memorySlots.use` 一起写入，且由 agent 自行编号（`pkg/agent/runner.go` `doNeonVMRequest`、`pkg/agent/core/revsource`），所以 Pigeon 从不写它；VM 回到 `Running` 后，控制器把它复制到 `status.currentRevision`（`pkg/neonvm/controllers/vm_controller.go` `propagateRevision`）。当计算处于 `Scaling`、实际使用的资源超出上下限，或 `status.currentRevision` 与 `spec.targetRevision` 不同时，Pigeon 报告其为 `Resizing`。`Scaling` 与 `PreMigrating` 视为运行中。arm64 上 QEMU 无法热插拔 CPU，VM 需要 `cpuScalingMode: SysfsScaling`（`neonvm.Config.CPUScalingMode`，或控制器的 `--default-cpu-scaling-mode`）；使用 `QmpScaling` 时控制器永远不会记录 VM 所在节点，agent 也就忽略它（`pkg/agent/globalstate.go` `vmIsOurResponsibility`）。
6. **计量推送 → Pigeon**：三个来源均 POST `{"events": [...]}`（consumption_metrics 格式），失败批次会被**直接丢弃**，因此接收端必须幂等且在重复事件上返回 `2xx`（pageserver 将 `4xx` 视为永久失败），并建议同时开启各组件的对象存储备份用于对账：
   - **pageserver**（`metric_collection_endpoint`，默认 10 分钟）：每 Timeline 的 `written_size`、`written_data_bytes_delta`、`written_size_since_parent`、`pitr_history_size_since_parent`、`timeline_logical_size`，以及每 Tenant 的 `remote_storage_size`、`synthetic_storage_size`；带 `idempotency_key`。
   - **proxy**（`--metric-collection-endpoint`）：增量事件 `proxy_io_bytes_per_client`，带 `endpoint_id`、`branch_id`、`direction`（egress/ingress），**不带** `project_id`，且**不带鉴权头**，接收端点必须靠网络策略隔离。
   - **autoscaler-agent**（`<url>/usage_events`）：增量事件 `effective_compute_seconds`（已分配 vCPU 秒，按区间最小值计，偏向少计）与 `active_time_seconds`，按 `endpoint_id` 归属。safekeeper 与 storcon 不推送计量。

   实现状态 2026-12-08（接收）：设置 `--metering-addr` 后，api 角色在单独的监听地址上提供 `POST /metering/v1/pageserver`、`/metering/v1/proxy` 和 `/metering/v1/autoscaler/usage_events`（`libs/metering` `Ingester`），因为三路来源都不带凭据（核对于 `neon` @ `fa504217c`：`pageserver/src/consumption_metrics/upload.rs` 与 `proxy/src/usage_metrics.rs` 只发送 `Content-Type`；`neon-autoscaling` `pkg/reporting/client_http.go` 另加 `x-trace-id`）。把 pageserver 的 `metric_collection_endpoint`、proxy 的 `--metric-collection-endpoint` 和 autoscaler-agent 计费的 `http.url`（`<pigeon>/metering/v1/autoscaler`，agent 会追加 `/usage_events`）指向它。一次推送是 `consumption_metrics::Event` 组成的 `{"events": [...]}`（`libs/consumption_metrics/src/lib.rs`：`type` 为带 `time` 的 `absolute` 或带 `start_time`/`stop_time` 的 `incremental`，加上 `metric`、`idempotency_key`、`value` 和各来源自己的字段）。Pigeon 只保留计费需要的指标：pageserver 的按 timeline `timeline_logical_size`、`written_size_since_parent` 和 `pitr_history_size_since_parent`，proxy 中 `direction` 为 `egress` 的 `proxy_io_bytes_per_client`，以及 agent 的 `effective_compute_seconds`；其他指标被忽略，格式错误的事件被跳过（记日志），所以一个坏事件不会让整批丢失。样本用一条语句写入 `usage_samples`，同时解析到项目（pageserver 按 `tenant_id`，并取当前 timeline 为它的分支；proxy 和 agent 按 `endpoint_id`，Time Travel 计算的运行时键 `<endpoint>-tt-<12 位十六进制>` 记到其端点，§4.4），并跳过同一 `(source, idempotency_key)` 已存的样本和解析不到项目的样本。提交后返回 `200`（重复推送也是）；只有正文不是 `{"events": [...]}` 时返回 `400`；存储失败返回 `500`（来源会重试几次后丢弃该批）。`--metering-addr` 要求同时设置 `--webhook-url`。尚未完成：未与各来源的对象存储备份对账；Docker 运行时没有 autoscaler-agent，不上报计算用量。

**Fork 原则**：`neon` 与 `neon-postgres` 都是我们自主维护的 fork（上游公开仓库已停止更新）。`neon` fork 承载 PG 19 适配（一项内核级工程，见[内核分支文档](postgres-fork.zh-CN.md) §4）、S3 兼容存储特性（`libs/remote_storage/src/s3_bucket.rs`）与 `pgxn/neon` 底层缺陷修复；`neon-postgres` 只维护 `REL_19_STABLE_neon` 一个分支。任何内核修改都按该文档 §3 的准入原则、补丁台账与验证闸门进行；多租户与控制逻辑一律不进入 fork。

### 5.2 上层云平台 ↔ Pigeon 开放契约

为保证可被任意云平台或自托管环境复用，Pigeon 定义 4 条平台无关契约：

1. **上行控制 API（`libs/proto`）**：Connect / gRPC / Vanguard REST；所有写操作支持 `Idempotency-Key` 幂等头并经 `protovalidate` 校验；异步变更返回 `Operation`（§4.3），冲突返回 `ABORTED` / `409 Conflict`。
2. **身份鉴权解耦**：不内置用户/组织表；支持静态管理 API Key（自托管）或 **mTLS + 外部 JWKS 短期 JWT**（云平台模式，令牌绑定 `scope` 与目标 `region_id`）。

   2026-12-07 状态：`api` 与 `all` 角色通过 Connect、gRPC（h2c）与 gRPC-Web 提供 `ProjectService`、`BranchService`、`EndpointService`、`AccessService`（角色、数据库、IP 白名单；§4.5）与 `OperationService`（`apps/server/internal/api`）。鉴权为单个静态 API Key `PIGEON_API_TOKEN`，以 `Authorization: Bearer …` 发送并做常量时间比较；幂等键按该主体隔离。错误映射：参数非法、`Idempotency-Key` 被不同请求复用 → `INVALID_ARGUMENT`；不存在 → `NOT_FOUND`；已存在 → `ALREADY_EXISTS`；存在冲突且未结束的 Operation → `ABORTED`；触及 `ProjectLimits` 上限与前置条件不满足（`core.ErrFailedPrecondition`，例如删除拥有数据库的角色）→ `FAILED_PRECONDITION`；其他 → 不带细节的 `INTERNAL`。多个 API Key 与 mTLS + JWKS 模式尚未实现。

   2026-12-08 状态（REST）：每个 RPC 也按其在 `libs/proto` 中 `google.api.http` 规则的路径以 REST/JSON 提供，采用 AIP 风格：集合位于 `/v1/projects`、`/v1/projects/{project_id}/branches`、`/v1/projects/{project_id}/endpoints`、`/v1/projects/{project_id}/operations`、`/v1/projects/{project_id}/branches/{branch_id}/roles` 与 `/databases`，以及 `/v1/projects/{project_id}/ip_allowlist`；`GET` 用于读取与列举（查询参数填充其余请求字段，例如 `?page_size=`；未知参数被忽略，与请求体中的未知 JSON 字段一致），`POST` 用于创建或执行动作（`/recover`、`/restore`、`/reset`、`/restart`、`/reset_password`），`PATCH` 用于更新，`PUT` 替换 IP 白名单，`DELETE` 用于删除；规则带请求体（`body: "*"`）时，请求体是 protobuf JSON 编码的请求消息，路径参数取自 URL。`Handler.Register`（`apps/server/internal/api`）与之前一样把 Connect 处理器挂在 `/<service>/` 上，供 Connect、gRPC 与 gRPC-Web 使用，并在 `/v1/projects` 上挂一个包装同一组处理器的 `connectrpc.com/vanguard` v0.4.0 转码器。服务路径不经过 Vanguard，因为 Vanguard 会把不带 `Connect-Protocol-Version` 头的 JSON `POST`（例如来自 `curl`）当作 REST 并返回 `404`，而 Connect 处理器接受这种请求。转码器把 REST 转为 Connect 调用，因此 REST 请求经过相同的拦截器：Bearer API Key、protovalidate、错误映射，以及原样到达处理器的 `Idempotency-Key` 头（重放返回已存储的响应）。REST 错误是 `google.rpc.Status` JSON 体（`{code, message, details}`），HTTP 状态采用 Vanguard 对该错误码的映射：`INVALID_ARGUMENT`、`FAILED_PRECONDITION` 与 `OUT_OF_RANGE` → `400`，`UNAUTHENTICATED` → `401`，`PERMISSION_DENIED` → `403`，`NOT_FOUND` → `404`，`ALREADY_EXISTS` 与 `ABORTED` → `409`，`RESOURCE_EXHAUSTED` → `429`，`CANCELED` → `499`，`UNIMPLEMENTED` → `501`，`UNAVAILABLE` → `503`，`DEADLINE_EXCEEDED` → `504`，其余 → `500`（`vanguard` `protocol_http.go`）。v0.4.0 是基于 `connectrpc.com/connect` v1 的最后一个 Vanguard 版本；v0.5.0 及之后面向 `connect/v2`，升级需等生成代码迁移到 `connect/v2`。gRPC 客户端与之前一样使用 HTTP/2（h2c）。2026-12-08 状态（OpenAPI）：`libs/proto/openapi/pigeon.openapi.yaml` 是该 REST 接口的 OpenAPI 3.1 文档，由 `buf generate` 调用 `connectrpc.com/protoc-gen-connect-openapi` v0.30.0（`libs/proto/go.mod` 中的 `tool`，经 `go tool` 运行）仅根据 `google.api.http` 规则生成，并在 `libs/proto/openapi.base.yaml`（标题、服务器地址、Bearer 安全方案）之上合并为一个文件。路径参数与 protobuf JSON 一致采用 camelCase（`{projectId}`），错误为 `google.rpc.Status`；`Idempotency-Key` 在文档头部说明，未按操作逐一建模。Nx 目标 `buf-gen-check` 把 `gen/` 与 `openapi/` 重新生成到临时目录，有任何差异即失败。该文档随仓库提交，Pigeon 不在运行时提供它。

   2026-12-08 状态（平台鉴权）：云平台模式已在静态 Key 之外实现（`libs/crypto` 的 `PlatformVerifier`、`JWKSCache` 与 `ServerTLS`，仅用标准库；在 `apps/server/internal/app/apiauth.go` 中装配）。
   - 监听与 TLS：`--api-addr` 让公开 API 使用独立监听，此时 `--http-addr` 只提供数据面钩子与健康检查端点；这些端点保持明文 HTTP，因为 Proxy、`compute_ctl` 与 storage_controller 不经 TLS 调用它们。`--api-tls-cert-file` 与 `--api-tls-key-file` 在该监听上开启 TLS（TLS 1.2+，gRPC 通过 ALPN 使用 HTTP/2）；`--api-client-ca-file` 按 CA 证书包校验客户端证书，默认必须提供，`--api-client-auth verify-if-given` 时仅在客户端出示证书时校验。没有 `--api-addr` 的 TLS 参数会被拒绝。证书、私钥与 CA 文件在握手时最多每 10 秒检查一次，修改时间或大小变化即重新加载；加载失败时保留原文件并记录日志，因此续期后的 Kubernetes Secret 无需重启即可生效。
   - JWT：配置 `--jwt-jwks-url`（https）或 `--jwt-jwks-file` 后，不等于静态 Key 且符合 JWS 紧凑格式的 Bearer 令牌按平台 JWT 校验。接受的算法为 `EdDSA`（Ed25519）、`RS256`（RSA ≥ 2048 位）与 `ES256`；`none`、HMAC 算法、`crit` 头、`JWT`/`at+jwt` 以外的 `typ`，以及 `alg` 或类型与头部不符的密钥一律拒绝。按 `kid` 选择密钥（无 `kid` 时尝试所有类型匹配的密钥）。声明：`iss` 须等于 `--jwt-issuer`，`aud`（字符串或数组）须包含 `--jwt-audience`，`region_id` 须等于服务端的 `--region-id`，`sub` 必填，`exp` 与 `iat` 必填，遵守 `nbf`，时钟容差 30 秒，`exp - iat` 须为正且不超过 `--jwt-max-ttl`（默认 1 小时，最多 24 小时）。JWKS 在启动时、每隔 `--jwt-jwks-refresh-interval`（默认 5 分钟，至少 1 分钟）以及令牌引用未知 `kid` 时拉取；后者无论此类令牌有多少，每 30 秒最多一次；拉取失败时保留上一组密钥。JWKS 文件无法加载时启动失败；JWKS URL 不可达只记录日志，钩子照常启动。
   - 证书绑定（RFC 8705）：带 `cnf."x5t#S256"` 的令牌只在其已校验客户端证书的 SHA-256 指纹与之相符的连接上被接受；`--jwt-require-cert-binding`（需要 `--api-client-ca-file`）拒绝未绑定的令牌。
   - 优先级：两种模式可以同时开启。先以常量时间比较静态 Key（`PIGEON_API_TOKEN`，配置 JWKS 后变为可选）；其余 JWT 形式的令牌进入 JWT 校验；其他一律 `UNAUTHENTICATED`，拒绝原因写入日志但不返回给调用方。除非设置 `verify-if-given`，mTLS 在握手阶段作用于 API 监听上的所有调用方，包括持有静态 Key 者。幂等键按主体隔离：静态 Key 为 `api-key`，平台令牌为 `jwt "<iss>" "<sub>"`。
   - 部署：Helm chart 的 `api.tls` 与 `api.jwt` 取值设置这些参数，并挂载 TLS Secret、客户端 CA 与可选的 JWKS ConfigMap（`deploy/helm/pigeon/README.md` 的 "Platform authentication"）。
   - 验证：单元测试（`libs/crypto`：各算法、错误算法、`none`/HS256、过期、错误的 `iss`/`aud`/`region_id`、有效期、未知 `kid` 刷新及其限流、刷新失败、证书绑定；基于 `httptest` TLS 服务器的 mTLS：有无客户端证书、其他 CA 签发的证书、重新加载；`apps/server`：优先级、按主体隔离的幂等、客户端证书经 Connect、gRPC 与 REST 到达校验、配置规则），以及 `TestPublicAPIListener`：以 api 角色连接 PostgreSQL，在 mTLS 监听上使用 JWKS 文件运行。未完成：每个 Region 只有一个签发者与一个 JWKS（多个平台需要签发者/JWKS 列表）；没有按主体的授权（任何有效令牌都可操作所有项目，项目归属平台租户尚未建模）；拉取 JWKS 时忽略 HTTP 缓存头；多个静态 API Key。

3. **套餐无关的纯数值配额**：上层平台将商业套餐翻译为显式数值 `ProjectLimits` 下发，字段包括：
   - 计算：`min_cu`、`max_cu`、`allow_fixed_size_compute`、`suspend_timeout_min_seconds`、`suspend_timeout_max_seconds`、`allow_disable_suspend`、`max_active_computes`；
   - 历史与存储：`history_retention_max_seconds`、`storage_quota_bytes`、`max_schema_only_branch_bytes`；
   - 数量：`max_branches`、`max_unarchived_branches`、`max_root_branches`、`max_read_replicas_per_branch`、`max_roles_per_branch`；
   - 状态：`suspended`。

   欠费或风控冻结采用**推模式**。设置 `suspended: true` 后，Pigeon 按以下顺序执行一个冻结 Operation：
   1. `get_endpoint_access_control` / `wake_compute` 开始返回错误（`ENDPOINT_DISABLED`，或配额类 `reason`），附带面向用户的提示；
   2. 向 Valkey 发布 `/project_settings_update`，使所有 Proxy 立即丢弃缓存；
   3. 对该项目所有 Compute 执行 `/terminate` 并删除 NeonVM，已有连接随之断开，Proxy 的唤醒缓存在重连失败时自动淘汰。

   2026-12-07 状态（2026-12-08 复核）：设置 `suspended`（或删除项目，或清理扫描在 `delete_tenant` 之前，§4.1）会入队 `suspend_project`（项目级排他锁）；限额与配额路径使用的就是这个 Operation。其处理器（`libs/control/operations.go`）按 `suspend_compute` 的方式挂起项目的每个端点，并停止该项目残留的运行时 Compute；执行时若项目已不再冻结也未删除，则跳过。第 1 步在 `UpdateProject` 提交后即生效（`apps/server/internal/hook`）；第 2 步就是 `UpdateProject` 在提交后立即发布的 `/project_settings_update`（§5.1），因此只有 Pigeon 以 `--valkey-url` 运行时才会到达 Proxy。

   2026-12-08 状态（校验）：`CreateProject` 与 `UpdateProject` 校验 `ProjectLimits` 的每个字段（`core.ProjectLimits.Validate`，对照服务端的 `computeplan.Limits`；失败为 `INVALID_ARGUMENT`），不依赖服务端设置的规则也写成了 `libs/proto/pigeon/project/v1/project.proto` 中的 protovalidate 规则：`min_cu` 与 `max_cu` 为 0（不设上限）或 `computeplan` 提供的规格（0.25、0.5 或从 0.25 到最大固定规格 56 的整数 CU），`min_cu ≤ max_cu`，且至少有一种计算规格满足它们（超出 16 CU 自动伸缩上限的范围需要 `allow_fixed_size_compute`）；挂起超时上下限为 0 或 60–604800 秒且下限 ≤ 上限；数量不为负，`max_roles_per_branch` ≤ 500，设置了 `max_branches` 时 `max_unarchived_branches` 与 `max_root_branches` 不超过它；`history_retention_max_seconds` 以及每个项目的 `history_retention_seconds` 不超过 30 天（`core.MaxHistoryRetention`，即 Neon 最高套餐）；设置了 `storage_quota_bytes` 时 `max_schema_only_branch_bytes` 不超过它，且须能表示为 `neon.max_cluster_size`。未显式给出默认值的项目，其默认规格（0.25–2 CU）被移入 CU 上下限之内；上下限只允许固定规格时，取最小的固定规格并关闭挂起。各写路径照旧执行这些上限：每次创建与更新端点及项目默认值时的计算规格与挂起超时、历史窗口、分支数量、只读副本、角色、活跃 Compute、`max_schema_only_branch_bytes`（`neon.max_cluster_size`）与 `suspended`。未完成：`storage_quota_bytes` 只校验并存储，不执行；执行需要第 2 阶段计量的存储用量，在此之前由上层平台负责（由它设置 `suspended`）。
4. **下行计量与事件推送（`libs/webhooks`）**：Pigeon 按固定窗口（如 1–5 分钟）批量聚合用量，通过 River 事务入队与 **Standard Webhooks**（HMAC-SHA256，带唯一 `event_id`）幂等推送给上层平台：
   - `compute_cu_seconds`：由 autoscaler-agent 的 `effective_compute_seconds`（vCPU 秒）÷ 每 CU 的 vCPU 数得到，按 `endpoint_id` 关联回主节点、只读副本与临时 Compute；Docker 运行时没有 autoscaler-agent，由 Pigeon 按启停时长 × 固定 CU 合成；
   - `root_storage_bytes` 与 `child_storage_bytes`：来自 pageserver 的 `timeline_logical_size` 与 `written_size_since_parent`，根分支计实际数据大小，子分支计 min(累计变更, 逻辑大小)；
   - `history_bytes`：来自 pageserver 的 `pitr_history_size_since_parent`；
   - `data_transfer_bytes`：来自 proxy 的 `proxy_io_bytes_per_client`（`direction=egress`），Pigeon 按 `endpoint_id` 补全 `project_id`；
   - 生命周期事件：Operation 状态变更、`maintenance.scheduled`、分支归档/过期、项目删除/恢复。

   实现状态 2026-12-08（出站）：worker 的 `usage_aggregator` 周期任务（`metering.Aggregator`，`--usage-aggregate-interval`，默认 1 分钟）以 `FOR UPDATE SKIP LOCKED` 按每批 10,000 条认领本次运行开始前收到的样本，重叠的运行不会重复计数；在同一事务中把它们标记为已计数，并为每个项目向 `webhook_messages` 发件箱写一条 `usage.batch` 消息。时间窗口按接收时间而非事件时间划分，迟到的上报进入之后的批次而不会丢失。一个批次是 `pigeon.metering.v1.UsageBatch`（`libs/proto/pigeon/metering/v1/metering.proto`），装在 Standard Webhooks 信封 `{"type": "usage.batch", "timestamp", "data"}` 中，`data` 为 protobuf JSON，`batch_id` 等于 `webhook-id`。其中的 `UsageEvent`：`COMPUTE_CU_SECONDS` 与 `DATA_TRANSFER_BYTES` 按端点求和，带覆盖的 `start_time`/`end_time`（CU 秒 = vCPU 秒 ÷ `computeplan.VCPUsPerCU`，即 1）；按 timeline 的瞬时值 `ROOT_STORAGE_BYTES`（根 timeline 的逻辑大小）、`CHILD_STORAGE_BYTES`（min(自父分支以来写入量, 逻辑大小)，pageserver 尚未算出逻辑大小时取写入量）和 `HISTORY_BYTES`（`pitr_history_size_since_parent`），各取批内最新值，只有 `end_time`。已没有分支指向的 timeline（无备份分支的恢复保留下来的）不带 `branch_id`。`webhook_sender` 任务（`webhooks.Sender`，`--webhook-send-interval`，默认 5 秒）按创建顺序认领到期消息，租约为单次 15 秒超时的两倍，逐条 POST 到 `--webhook-url`，带 `webhook-id`、`webhook-timestamp` 和 `webhook-signature`（`v1,` 加上以 `PIGEON_WEBHOOK_SECRET`（`whsec_<base64>`）的密钥对 `id.timestamp.body` 做 HMAC-SHA256 的 base64；规范的参考向量是单元测试），任意 `2xx` 视为送达。失败后按 5 秒 × 2^(尝试次数−1) 重试，上限 1 小时，±20% 抖动，`--webhook-max-attempts`（默认 20，约 16 小时）次后放弃。已计数的样本和已结束的消息在 `--usage-retention`（默认 7 天）后删除。未设置 `--webhook-url` 时两个任务都不运行。Operation 状态变更以同样方式推送（2026-12-08）：任务执行器或卡住 Operation 的清扫写入的每个状态（`running`、`error` 和各终态）都在写入它的同一事务中排入一条 `operation.status` 消息（`jobs.Config.OnOperationStatus`），其 `data` 是 API 返回的 `pigeon.operation.v1.Operation`，接收端按 `update_time` 对同一 Operation 的变更排序。分支归档、过期和项目删除都以 Operation 执行，因此也由此上报。维护通知以 `maintenance.scheduled` 推送（2026-12-08，§4.4：`pigeon.metering.v1.MaintenanceScheduled`，在设置 `maintenance_scheduled_for` 的同一事务中排入）。尚未完成：Operation 的创建（`scheduling`）不上报。

---

## 6. 单 Region 部署拓扑

每个 Region 通过 `deploy/helm/neon` 与 `deploy/helm/pigeon` 部署在一套独立的 Kubernetes 集群中：

- **无状态 Deployment**：`neon-proxy`（挂 L4 TLS SNI LoadBalancer）、`pigeon`（`api` 与 `worker` 角色）、`storage_broker`、`storage_controller`、`endpoint_storage`（LFC 状态卸载/预热）、`neonvm-controller`、`autoscale-scheduler`、租户遥测 Collector。
- **Valkey**（生产必选，主从或 Sentinel 高可用）：Proxy 缓存失效频道、查询取消键与 Pigeon 副本间缓存失效广播。
- **DaemonSet**：`autoscaler-agent`（运行在计算工作节点上，`scaling.computeUnit` 与计费端点指向 Pigeon）、`neonvm-vxlan-controller` + Multus/Whereabouts（提供 `extraNetIP` 覆盖网络，热迁移后地址不变）、`generic-device-plugin`（向 VM Pod 暴露 `/dev/kvm` 与 `vhost-net`；开发集群可关闭 `enableAcceleration` 以无 KVM 运行）。
- **Kubernetes 版本**：跟随 neon-autoscaling 基线，当前为 **1.31**（编译与测试版本，不是 Pigeon 自身的最低要求）。`autoscale-scheduler` 是编译进 `k8s.io/kubernetes` v1.31.7 调度框架的 kube-scheduler 插件，`client-go` 锁定 v0.31.7，kind/k3d 测试集群为 1.31.6，因此集群版本必须处于与 1.31 的版本偏差范围内。升级 Kubernetes 必须同步升级 autoscaling 组件（按其 `UPDATING-K8S.md` 更新 `go.mod`、Makefile 工具与 cluster-autoscaler 补丁），不能单独升级集群。注意：1.31 已超出上游社区支持期，见路线图 Phase 1b 风险项。
- **动态计算节点**：由 `libs/runtime/neonvm` 编排的 `NeonVM` CRD，挂载本地 NVMe `emptyDir` 作为 LFC 缓存与临时盘（按 §4.2 公式确定容量）；节点饱和时由 NeonVM 热迁移。
- **有状态 StatefulSet（Headless Service）**：
  - `safekeeper`（3 副本跨可用区反亲和，使用低延迟高 IOPS SSD PVC）。
  - `pageserver`（存储优化节点，挂载大本地 NVMe 热层缓存并启用 `O_DIRECT`）。
- **高可靠元数据库**：托管 PG 或 CloudNativePG（CNPG）高可用集群，承载 `storage_controller` 元数据（保存防脑裂 Generation 号）以及 `pigeon` 元数据、Operation 与 River 队列表。
- **对象存储**：同区域对齐的 S3 兼容存储桶（如配置区域 Hint 的 Cloudflare R2、同网络区域免内网流量费的 Hetzner Object Storage，或 AWS S3）。
- **出站 NAT IP**：Region 的出站 NAT 地址需固定并对外公布（Neon 作为逻辑复制订阅端时，外部发布端需放行这些 IP）。规划方案见 `deploy/helm/neon/README.md`：专用 Compute 节点池按可用区配置带静态 IP 的 NAT 网关，预留备用地址，按端口耗尽估算容量，overlay 网段不与任何网段重叠。
- **Helm Charts**（截至 2026-12-08）：`deploy/helm/pigeon` 把 `api` 与 `worker` 角色部署为两个独立的 Deployment，配有 PDB 和 `/healthz`/`/readyz` 探针；pre-install/pre-upgrade Job 先执行 `atlas migrate apply`（Chart 打包了 `libs/store/migrations`），再执行 `pigeon migrate`；Service 分别暴露公共 API、hooks 和 metering；NetworkPolicy 只允许数据面的 pageserver、proxy 和 autoscaler-agent 访问 metering 端口；Role 只授予 Compute 命名空间中 `virtualmachines` 的 `get/list/create/delete` 权限；ServiceMonitor 可选。所有 flag 都可通过 values 设置，密钥取自已有的 Secret。MetaDB 和 Valkey 都在 Chart 之外，Chart 只接收它们的 URL；Pigeon 和 proxy 都不支持 Sentinel，所以高可用 Valkey 要通过一个始终指向主节点的 Service 访问。`deploy/helm/neon` 部署 storage controller（strict 模式）、按可用区划分且节点 ID 稳定的 pageserver 和 safekeeper StatefulSet、向 storage controller 注册 safekeeper 的 Job、proxy、storage broker 和 `endpoint_storage`，并可接管 autoscaler-agent 的 ConfigMap（计费 URL、`computeUnit`）。NeonVM、Multus、Whereabouts、vxlan controller、`generic-device-plugin`、调度器和 agent 直接应用 neon-autoscaling 的渲染清单，不做成模板：它们包含 CRD 和 cert-manager webhook，随 Kubernetes 基线升级，而不是随 Pigeon 版本升级。各 Chart 的 README 列出了 values、密钥和验证结果。
- **Pigeon 发布与配置**（2026-12-07 状态）：元数据 schema 在发布前用 `atlas migrate apply`（`libs/store/migrations`）迁移；`pigeon serve` 只检查 Atlas 修订表，缺少本二进制携带的迁移时拒绝启动（`--skip-migration-check` 可跳过）。随后 `pigeon migrate` 升级 River 的表；`worker` 与 `all` 进程启动时也会执行这一步。`serve` 的每个 flag 都可用 `PIGEON_<FLAG>` 环境变量设置（flag 优先）；密钥只从环境变量读取：`PIGEON_SIGNING_KEY`（或 `--signing-key-file`，所有进程使用同一把 Ed25519 密钥）、`PIGEON_PROXY_TOKEN` 与 `PIGEON_API_TOKEN`。两种角色都需要计算运行时，因为唤醒会同步启动计算；所有角色都需要存储拓扑，因为 hook 提供 Compute spec，worker 通过 `/configure` 推送 spec：`--safekeepers`，以及 `--topology static`（默认）加 `--pageserver-url`，或 `--topology storcon`（2026-12-08），此时 `--pageserver-url` 只是回退（§5.1 第 2 项）；只有 `api`/`all` 提供 hook，需要 proxy token 与 API token（在 `--topology storcon` 下还需要 `PIGEON_STORCON_HOOK_TOKEN` 与 `--storcon-url`），只有 `worker`/`all` 执行 Operation，并需要 `--storcon-url`；配置了 `--storcon-url` 的 `api` 进程也用它解析恢复时间戳（§4.1），没有它时此类恢复失败。`worker`/`all` 还运行 Compute 扫描（§4.4），可用 `--scale-to-zero-interval`、`--reaper-interval`（设为 0 即关闭）与 `--compute-stale-after` 调整，以及项目清理（§4.1，`--purge-interval`）与卡住 Operation 扫描（§4.3，`--stuck-operation-interval` 与 `--stuck-operation-after`）；周期设为 0 即关闭对应扫描。`api`/`all` 接受 `--proxy-domain`，即 Proxy 端点主机名所用的域名，用于 `CreateProject` 返回的连接 URI（§4.5），以及 `--valkey-url`（或 `PIGEON_VALKEY_URL`），即 Proxy 的 `--redis-plain` 所用的同一个 Valkey；未设置时回退到 PostgreSQL `LISTEN/NOTIFY`（`--cache-bus`）并记录警告（§5.1）。storage controller 必须以签名密钥的公钥作为 `--public-key` 启动（`pigeon token public-key` 可打印），因为 worker 使用该密钥签发的短期 token 鉴权；当 pageserver 与 safekeeper 也校验 JWT 时，`--storage-auth`（配合 `--storage-token-ttl`）在每个 Compute spec 中放入 tenant token（§5.1 第 4 项）。基于 koanf 的 `pigeon.toml` 尚未实现。
