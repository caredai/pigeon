---
title: "自动扩缩容 (Autoscaling)"
category: "Compute & Scaling"
lang: zh-CN
canonical: "./autoscaling.md"
fetched_at: "2026-12-06"
sources:
  - title: "Autoscaling"
    url: "https://neon.com/docs/introduction/autoscaling"
    last_updated: "2026-06-05"
  - title: "Autoscaling architecture"
    url: "https://neon.com/docs/introduction/autoscaling-architecture"
    last_updated: "2026-11-29"
  - title: "Understanding Neon's autoscaling algorithm"
    url: "https://neon.com/docs/guides/autoscaling-algorithm"
    last_updated: "2026-11-10"
  - title: "Enable Autoscaling in Neon"
    url: "https://neon.com/docs/guides/autoscaling-guide"
    last_updated: "2026-11-10"
---

# 自动扩缩容 (Autoscaling)

> 语言：[English](./autoscaling.md) | **简体中文**

Neon 自动扩缩容（Autoscaling）可根据实时负载需求，动态调整分配给任意主计算节点（primary compute）或只读副本（read replica）的计算资源（CPU 与 RAM，以计算单元 CU 计量），全程无需人工干预或重启。

## 概述与核心优势

> 来源：[Autoscaling](https://neon.com/docs/introduction/autoscaling)（更新于 2026-06-05）

- **按需扩缩容**：自动应对随时间变化的业务负载或偶发流量峰值。
- **高性价比**：低谷期自动缩容，无需为应对峰值而长期过度配置资源。
- **可控的资源与成本边界**：严格在用户设定的最小/最大 CU 范围内运行，计算资源不会低于下限或超过上限。
- **零重启运行**：配置好上下限后，扩缩容过程无缝完成，不重启 Postgres、不中断连接。

## 架构设计

> 来源：[Autoscaling architecture](https://neon.com/docs/introduction/autoscaling-architecture)（更新于 2026-11-29）

由于 Neon 实现了存算分离，每个 Postgres 实例都运行在 Kubernetes 集群节点上的独立虚拟机（VM）内，单个节点可承载多个 VM。自动扩缩容通过协同控制面向每个 VM 动态分配与回收 CPU 和 RAM：

| 组件 | 职责 |
| --- | --- |
| **`autoscaler-agent`** | 每个 Kubernetes 节点运行一个实例。负责采集本节点上各 VM 的指标、做出扩缩容决策，并执行相应的检查与资源变更请求。 |
| **定制 Kubernetes 调度器（scheduler）** | 作为集群资源分配的单一事实来源（single source of truth）。`autoscaler-agent` 的所有扩容请求（以及常规 Pod 调度）均需经其批准，以防止内存超卖（overcommit）。若节点资源耗尽，将不再调度新 Pod 且拒绝该节点上的扩容请求。 |
| **`NeonVM`** | 基于 QEMU 与 KVM（在可用环境下）构建的自定义 Kubernetes CRD 与 VM 控制器，提供接近原生的性能。当 `autoscaler-agent` 更新 Kubernetes 中的 `NeonVM` 对象时，控制器负责增减 vCPU 与内存。 |
| **`vm-monitor`** | 在每个 VM 内部与 Postgres 并行运行。利用 Linux cgroups 通知检测突发内存增长并向 `autoscaler-agent` 请求扩容，验证缩容请求是否保留足够可用内存，并在扩缩容时同步调整计算缓存大小。 |

### 热迁移（Live Migration）

当某个 Kubernetes 节点接近饱和时，`NeonVM` 会主动将 VM 热迁移到其他节点以降低负载：
- 在原 VM 持续运行期间复制其内部状态，随后快速切换至新 VM，中断极短（通常约 100ms）。
- 保留 VM 的 IP 地址，确保客户端连接不中断、正在执行的查询不受影响（VM 内部仅可能感知到短暂性能波动）。
- 得益于存算分离，VM 仅占用极少本地磁盘空间，因此迁移速度极快。

### 事件驱动的内存扩容

Postgres 的内存消耗在特定场景下可能迅速飙升，单纯依赖轮询难以及时捕获。Neon 将 Postgres 运行在 Linux **cgroups** 中，当内存使用突破阈值时立即向 VM 内的 `vm-monitor` 发出通知；`vm-monitor` 随即向 `autoscaler-agent` 申请更多资源，并在缩容前校验剩余内存是否充足。

### 计算缓存（Compute Cache / LFC）

Neon 在存储层前置了由磁盘支撑的**计算缓存**（Local File Cache / LFC），并将其大小控制在适合放入 Linux 内核页缓存（kernel page cache）的范围内：
- 显著加速受益于更大内存的查询，尤其是需要多次扫描数据库的场景（如创建索引）。
- 得益于存算分离架构，缓存淘汰无需脏页写回（writeback），可实现近乎即时的淘汰（eviction）。
- 当 VM 发生扩缩容时，`vm-monitor` 会与 `autoscaler-agent` 协同动态调整缓存大小。

Neon 自动扩缩容的开源实现位于 [neondatabase/autoscaling](https://github.com/neondatabase/autoscaling)。

## 自动扩缩容算法

> 来源：[Understanding Neon's autoscaling algorithm](https://neon.com/docs/guides/autoscaling-algorithm)（更新于 2026-11-10）

自动扩缩容算法在**性能**（扩容）与**效率**（缩容）之间取得平衡：分别计算三项核心指标的目标 CU 值并取最大值，最终约束在用户配置的最小/最大 CU 范围内：

```text
goalCU := max(cpuGoalCU, memGoalCU, lfcGoalCU)
```

### 决策指标与阈值

| 目标变量 | 监控指标 | 目标阈值 | 扩容行为 |
| --- | --- | --- | --- |
| `cpuGoalCU` | 1 分钟平均 CPU 负载 | ≤ 可用 CPU 容量的 90% | 当 1 分钟平均负载超过已分配 CPU 容量的 90% 时触发扩容。 |
| `memGoalCU` | VM 与 Postgres 总内存使用率 | ≤ 已分配总 RAM 的 75% | 当内存使用率超过 75% 时触发扩容，在避免过度配置的同时保证足够余量。 |
| `lfcGoalCU` | 计算缓存工作集大小（working set size） | 容纳于计算缓存内（最高为计算节点 RAM 的 75%） | 跨 1–60 分钟时间窗口估算高频访问数据量；当工作集超过 75% RAM 时触发扩容以扩大缓存。 |

### 指标轮询频率

| 周期 | 组件 | 采集内容 |
| --- | --- | --- |
| **每 5 秒** | `autoscaler-agent` | VM 的 1 分钟 CPU 负载均值与整体内存使用情况。 |
| **每 20 秒** | `autoscaler-agent` | 计算缓存指标，包括跨 1 分钟、2 分钟直至 60 分钟时间窗口的工作集大小。 |
| **每 100 毫秒** | `vm-monitor` | VM 内部 Postgres 进程的内存使用情况。 |

### 工作集容量估算示例

由于计算缓存最多可使用**计算节点 RAM 的 75%**：
- **2 CU** 计算节点拥有 **8 GB RAM** -> 可用于缓存的容量为 **6 GB**（无法完整容纳 6.4 GB 的数据库）。
- **3 CU** 计算节点拥有 **12 GB RAM** -> 可用于缓存的容量为 **9 GB**（可将整个 6.4 GB 数据库常驻内存）。

## 配置、限制与各套餐默认值

> 来源：[Enable Autoscaling in Neon](https://neon.com/docs/guides/autoscaling-guide)（更新于 2026-11-10） · [Autoscaling](https://neon.com/docs/introduction/autoscaling)（更新于 2026-06-05）

### 计算规格与范围限制

- **支持的 CU 范围**：**0.25 CU（1/4 CU）至 16 CU**。
- **每 CU 对应内存**：每 1 CU 约分配 **4 GB RAM**（例如 1 CU = 4 GB RAM，2 CU = 8 GB RAM，8 CU = 32 GB RAM）。
- **最大自动扩缩容跨度**：**8 CU**（`max_CU - min_CU ≤ 8`）。例如，若下限设为 `1 CU`，上限最高只能设为 `9 CU`。
- **生效范围**：既可针对单个计算节点（主计算节点或只读副本）独立配置，也可在项目级配置 **Compute defaults**（路径：**Settings > Postgres > Compute defaults**）。修改项目默认值仅对**后续新建的计算节点**（新分支与只读副本）生效，不会改变已有计算节点的配置。
- 可在同一计算节点上同时配置缩容至零（Scale to Zero）策略。

### 各 Neon 套餐默认自动扩缩容配置

新建项目的初始默认自动扩缩容配置如下：

| Neon 套餐 | 最小计算规格 | 最大计算规格 |
| --- | --- | --- |
| Free | 0.25 CU | 2 CU |
| Launch | 0.25 CU | 8 CU |
| Scale | 0.25 CU | 8 CU |

## 监控与容量调优最佳实践

> 来源：[Enable Autoscaling in Neon](https://neon.com/docs/guides/autoscaling-guide)（更新于 2026-11-10）

### 监控面板解读

在 Neon Console 的 **Monitoring > Metrics** 中可查看过去 24 小时的自动扩缩容曲线：
- **Allocated**：在上下限范围内按阶梯动态分配的计算与内存容量。
- **CU Usage**（蓝线）与 **RAM Usage**（绿线）：随时间变化的实际资源消耗。
- **唤醒行为**：已休眠的计算节点被重新激活时，会立即扩展至配置的**最小计算规格**。

### 合理设置上下限

- **设置合适的下限**：对于较小的数据集，建议将最小 CU 设得足够大，使整个数据集能放入计算缓存（≤ 75% RAM），从而最大程度减少存储 I/O。
- **避免上限削峰**：若监控曲线频繁顶到最大 CU 上限形成平台期，将难以判断真实峰值需求。可先将上限调高以观察实际峰值，再将其收敛到接近历史峰值的水平——自动扩缩容仅在有负载需求时消耗资源，调高上限本身不会增加用量。

### 通过 SQL 观测实时 CPU 分配

`neon_utils` 扩展提供 `num_cpus()` 函数，可在 SQL 中实时查看自动扩缩容当前分配的 CPU 数量：

```sql
CREATE EXTENSION IF NOT EXISTS neon_utils;
SELECT num_cpus();
```
