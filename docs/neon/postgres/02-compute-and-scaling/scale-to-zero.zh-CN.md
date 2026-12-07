---
title: "缩容至零 (Scale to Zero)"
category: "Compute & Scaling"
lang: zh-CN
canonical: "./scale-to-zero.md"
fetched_at: "2026-12-06"
sources:
  - title: "Scale to Zero"
    url: "https://neon.com/docs/introduction/scale-to-zero"
    last_updated: "2026-11-04"
  - title: "Configuring Scale to Zero for Neon computes"
    url: "https://neon.com/docs/guides/scale-to-zero-guide"
    last_updated: "2026-11-10"
---

# 缩容至零 (Scale to Zero)

> 语言：[English](./scale-to-zero.md) | **简体中文**

Neon 的缩容至零（Scale to Zero）特性会在 Postgres 计算节点空闲一段时间后自动将其挂起（休眠），并在下次请求到达时按需唤醒，使你只需为实际活跃的计算时间付费，而非全天候 24/7 计费。

## 工作原理

> 来源：[Scale to Zero](https://neon.com/docs/introduction/scale-to-zero)（更新于 2026-11-04）

- **自动挂起**：默认情况下，计算节点连续空闲 **5 分钟**后会自动进入 **Idle**（挂起）状态，无需人工干预。
- **快速冷启动（自动唤醒）**：当新的客户端连接或查询到达时，计算节点会在**数百毫秒内**自动重新激活（并立即扩展至配置的最小 CU 规格）。
- **计算规格上限**：Scale to Zero 仅适用于 **16 CU 及以下**的计算节点；大于 16 CU 的计算节点始终保持活跃以保证最佳性能。

## 套餐限制与配置参数

> 来源：[Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide)（更新于 2026-11-10）

### 各套餐支持情况

| 套餐 | 缩容至零空闲阈值 | 是否支持禁用 |
| --- | --- | --- |
| Free | 5 分钟（固定） | 否 |
| Launch | 5 分钟 | 是 |
| Scale | 可配置（1 分钟至 1 周） | 是 |

### `suspend_timeout_seconds` 参数说明

| 参数值 | 含义 |
| --- | --- |
| `300` | 默认值（5 分钟）。 |
| `0` | 应用当前套餐默认值。 |
| `60` | 允许的最小阈值（1 分钟，仅 Scale 套餐）。 |
| `604800` | 允许的最大阈值（1 周，仅 Scale 套餐）。 |
| `-1` | 禁用 Scale to Zero（计算节点永不挂起）。大于 16 CU 的计算节点仅允许此值，传入其他值将导致 API 请求失败。 |

## 配置方法

> 来源：[Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide)（更新于 2026-11-10）

你可以在单个计算节点级别启用或禁用 Scale to Zero（**Computes > Edit**），也可以在项目级设置默认值（**Settings > Postgres > Compute defaults**）。项目级默认值仅对**后续新建的计算节点**生效，不影响已有计算节点。

### 配置自定义空闲超时（Scale 套餐）

首次设置自定义空闲超时时间必须通过 Neon API 完成。通过 API 设置非默认值后，Neon Console 的 **Edit compute** 弹窗中即会显示时间选择器，后续可直接在控制台调整。

**更新已有计算端点：**

```bash
curl --request PATCH \
     --url https://console.neon.tech/api/v2/projects/{project-id}/endpoints/{endpoint-id} \
     --header 'accept: application/json' \
     --header "authorization: Bearer $NEON_API_KEY" \
     --header 'content-type: application/json' \
     --data '
{
  "endpoint": {
    "suspend_timeout_seconds": 60
  }
}
'
```

**更新项目默认值（作用于未来新建的计算节点）：**

```bash
curl --request PATCH \
     --url https://console.neon.tech/api/v2/projects/{project-id} \
     --header 'accept: application/json' \
     --header "authorization: Bearer $NEON_API_KEY" \
     --header 'content-type: application/json' \
     --data '
{
  "project": {
    "default_endpoint_settings": {
      "suspend_timeout_seconds": 60
    }
  }
}
'
```

## 状态监控与唤醒

> 来源：[Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide)（更新于 2026-11-10）

- **计算节点状态**：在 Neon Console 的 **Branches** 页面可查看各分支计算节点的状态（**Active** 或 **Idle**）以及上次活跃时间。
- **唤醒方式**：通过 Postgres 客户端（如 `psql`）连接、在 Neon SQL Editor 中执行查询，或通过 Neon API 访问均可唤醒空闲计算节点（Neon API 还提供专门的 **Start endpoint** 接口用于显式启动或挂起计算节点）。

## 运维注意事项

> 来源：[Configuring Scale to Zero for Neon computes](https://neon.com/docs/guides/scale-to-zero-guide)（更新于 2026-11-10） · [Scale to Zero](https://neon.com/docs/introduction/scale-to-zero)（更新于 2026-11-04）

- **计算镜像更新（常驻活跃节点）**：如果完全禁用 Scale to Zero，计算节点不会自动重启，因此无法自动获取 Neon 定期发布的计算镜像更新。建议大约**每周手动重启一次**常驻活跃的计算节点，以免错过关键修复。
- **与逻辑复制的交互**：当 Neon 作为逻辑复制**发布端（publisher）**（即从 Neon 向外复制数据）时，已连接的订阅端会保持计算节点持续活跃，从而阻止缩容至零并产生持续的计算用量。该行为**不适用于**从外部数据源向 Neon 复制数据的场景。
- **会话上下文重置**：计算节点挂起并重启后，Postgres 会话上下文会被重置——包括**内存统计信息**、**临时表（temporary tables）**、**预编译语句（prepared statements）**以及 **autovacuum 阈值**等。若业务依赖持久化的会话状态，建议在付费套餐上禁用 Scale to Zero。
