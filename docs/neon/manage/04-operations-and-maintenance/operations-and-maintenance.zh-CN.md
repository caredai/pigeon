---
title: "生产就绪检查清单、平台维护、计算更新与云区域"
category: "Operations & Maintenance"
lang: zh-CN
canonical: "./operations-and-maintenance.md"
fetched_at: "2026-12-06"
sources:
  - title: "Getting ready for production"
    url: "https://neon.com/docs/get-started/production-checklist"
    last_updated: "2026-11-28"
  - title: "Maintenance & updates overview"
    url: "https://neon.com/docs/manage/maintenance-updates-overview"
    last_updated: "2026-10-09"
  - title: "Platform maintenance"
    url: "https://neon.com/docs/manage/platform-maintenance"
    last_updated: "2026-07-15"
  - title: "Updates"
    url: "https://neon.com/docs/manage/updates"
    last_updated: "2026-11-30"
  - title: "Regions"
    url: "https://neon.com/docs/introduction/regions"
    last_updated: "2026-11-21"
---

# 生产就绪检查清单、平台维护、计算更新与云区域

> 语言：[English](./operations-and-maintenance.md) | **简体中文**

---

## 1. 生产就绪检查清单（15 项核心实践）

> 来源：[Getting ready for production](https://neon.com/docs/get-started/production-checklist)（更新于 2026-11-28）

1. **使用付费套餐**：按量计费、无 Free 套餐计算时长硬上限；Scale 套餐提供标准技术支持。
2. **就近选择区域**：部署在离应用服务器最近的 AWS 区域（项目创建后区域不可更改）。
3. **生产库保留在默认根分支**：支持定时快照、简化存储计费并防止误删。
4. **开启生产分支保护（Protected branch）**：防止误操作重置、恢复或破坏性变更。
5. **合理设置 Autoscaling 上下限**：`min CU` 需足以将 **working set** 缓存在内存中（缩容会驱逐缓存）；`max CU` 决定峰值算力与临时文件本地盘上限（`max(20 GiB, 15 GiB × max_CU)`）。
6. **评估 Scale to Zero**：对低延迟敏感或依赖长连接的生产库建议关闭；开发或间歇性内部工具可开启以节省成本。
7. **演练连接重试**：通过 `neon postgres computes restart <endpoint_id> --project-id <project_id>` 或 API 触发计算重启，验证应用驱动/连接池可无感自动重连。
8. **规划 History Window**：付费默认 `1 天`（Launch 最高 `7 天`，Scale 最高 `30 天`），在 PITR 深度与 History 存储费用间权衡。
9. **配置定时快照（Snapshot Schedules）**（仅限根分支）：按日/周/月保留独立于 History Window 的稳定恢复点。
10. **演练恢复流程**：提前验证原地即时恢复、同分支快照恢复或新分支快照切换方案。
11. **定期清理闲置分支**：设置自动过期时间与 CI 清理步骤，避免旧分支超出 History Window 后产生存储费用。
12. **按场景选用连接池**：Web/Serverless 高并发（最高 10,000 客户端）使用连接池；数据库迁移、会话级状态、`pg_dump` 与逻辑复制/CDC 应使用**直连（unpooled）**。
13. **配置 IP Allow 访问控制**：注意 **IP Allow 仅限制 Postgres 连接**（不覆盖 Data API、Object Storage、AI Gateway 与 Functions），且**启用 IP Allow 后 Realtime 与 Managed Better Auth 会停止工作**。
14. **安装 `pg_stat_statements`**：Console 的 Query Performance 无需手动安装，但自定义 SQL 分析或使用 `neon inspect` 时需安装该扩展。
15. **接入现有可观测栈**：将指标与日志导出至 Datadog、Grafana Cloud 或 OpenTelemetry（OTLP）。

---

## 2. 平台维护 vs 计算节点更新

> 来源：[Maintenance & updates overview](https://neon.com/docs/manage/maintenance-updates-overview)（更新于 2026-10-09） · [Platform maintenance](https://neon.com/docs/manage/platform-maintenance)（更新于 2026-07-15） · [Updates](https://neon.com/docs/manage/updates)（更新于 2026-11-30）

| 维度 | 平台维护（Platform Maintenance） | 计算节点更新（Compute Updates） |
| --- | --- | --- |
| **内容** | Neon 底层设施（K8s 集群、计算宿主机）、资源再均衡、紧急零日安全补丁 | Postgres 小版本升级（约每季度）、OS/安全补丁、计算镜像与新特性（约每周发布） |
| **查看渠道** | 区域 [Neon Status](https://neonstatus.com/) + Console 顶部 **Maintenance** 提示条 | 项目 **Settings → Postgres** 或 `GET /projects/{project_id}`（`maintenance_scheduled_for`） |
| **窗口调度** | 计划内维护在用户更新窗口内执行；紧急/零日补丁可能窗口外执行（尽量避开当地工作时间） | 付费套餐可自定义 `maintenance_window`（周几 `1–7`、UTC `HH:MM`、≥1 小时且不跨日）；Free 套餐由 Neon 自动安排 |

### 计算更新规则与缓存预热

- **自动缓存预热（Prewarming）**：更新需重启计算节点（通常数秒），期间自动从存储预热 Postgres 缓冲池且**不增加额外费用或重启耗时**，避免冷缓存性能抖动。
- **更新触发规则**：
  - 自动更新适用于 **≤ 16 CU**（含全部 Autoscaling 计算节点；2026 年 11 月起阈值由 8 CU 提升至 16 CU）且持续运行 **≥ 28 天**的节点。
  - 任意重启（手动重启或 Scale-to-Zero 唤醒）都会立即应用最新更新并重置 28 天计时器。
  - **超大固定规格节点（`> 16 CU`）**：**不自动更新**且不缩容至零，需手动安排重启（建议每周一次）。
- **提前通知**：所有套餐至少提前 **1 天**在 Console 公告；**Scale 与 Enterprise** 额外发送**邮件通知**（Launch 仅 Console 提示）。
- **重大活动护航策略**：
  - `< 1 周`：将 `maintenance_window` 调整到活动期外。
  - `1 周 – 27 天`：提前数日在低峰期手动重启所有依赖节点（含只读副本）以重置 28 天周期，必要时关闭 Scale to Zero，并将更新窗口设为每周最安静时段。
  - 始终在应用与 API 调用端配置**连接与请求重试逻辑**以应对紧急维护或短暂中断。

---

## 3. 云区域、产品可用性与 NAT Gateway IP

> 来源：[Regions](https://neon.com/docs/introduction/regions)（更新于 2026-11-21）

- **不可变更性**：每个项目在创建时固定绑定**单个 AWS 区域**，事后无法更改；跨区域需新建项目并迁移数据。
- **Azure 区域弃用**：`azure-eastus2`、`azure-westus3`、`azure-gwc` 已**弃用**（禁止新建项目；自 2026 年 10 月 5 日起闲置 ≥90 天的 Free 套餐项目可能被删除）。

### AWS 区域与平台产品可用性矩阵

| 区域 ID | 位置 | Postgres & Managed Better Auth | Object Storage、Functions、AI Gateway & Realtime |
| --- | --- | :---: | :---: |
| `aws-us-east-1` | 美国东部（北弗吉尼亚） | 支持 | 支持 |
| `aws-us-east-2` | 美国东部（俄亥俄） | 支持 | 支持 |
| `aws-us-west-2` | 美国西部（俄勒冈） | 支持 | — |
| `aws-eu-central-1` | 欧洲（法兰克福） | 支持 | 支持 |
| `aws-eu-west-2` | 欧洲（伦敦） | 支持 | — |
| `aws-ap-southeast-1` | 亚太（新加坡） | 支持 | 支持 |
| `aws-ap-southeast-2` | 亚太（悉尼） | 支持 | — |
| `aws-sa-east-1` | 南美（圣保罗） | 支持 | — |

- **查看项目区域**：Console 概览、`neon projects list`/`get`、连接串 `.aws.neon.tech` 前缀段，或 `GET /projects/{project_id}` 中的 `region_id`。
- **出站 NAT Gateway IP 白名单**：当外部系统（如逻辑复制发布端）需放行 Neon 出站流量时，须放行该项目所在区域的**全部** NAT Gateway IP，并持续关注 Neon Changelog 中的扩容公告（最新完整 IP 列表见 [Regions](https://neon.com/docs/introduction/regions#nat-gateway-ip-addresses)，最后更新于 2026-11-16）。
