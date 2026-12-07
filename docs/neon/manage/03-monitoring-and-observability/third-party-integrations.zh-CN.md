---
title: "第三方监控集成（Datadog、Grafana Cloud、OTel、pgAdmin、PgHero）"
category: "Monitoring & Observability"
lang: zh-CN
canonical: "./third-party-integrations.md"
fetched_at: "2026-12-06"
sources:
  - title: "Datadog integration"
    url: "https://neon.com/docs/guides/datadog"
    last_updated: "2026-11-06"
  - title: "Grafana Cloud integration"
    url: "https://neon.com/docs/guides/grafana-cloud"
    last_updated: "2026-11-13"
  - title: "OpenTelemetry"
    url: "https://neon.com/docs/guides/opentelemetry"
    last_updated: "2026-12-02"
  - title: "Monitor Neon with pgAdmin"
    url: "https://neon.com/docs/introduction/monitor-pgadmin"
    last_updated: "2026-09-16"
  - title: "Monitor Neon with PgHero"
    url: "https://neon.com/docs/introduction/monitor-pghero"
    last_updated: "2026-11-04"
---

# 第三方监控集成

> 语言：[English](./third-party-integrations.md) | **简体中文**

由于 Neon 计算节点为托管 Serverless 实例，**不支持在宿主机安装监控 Agent**。外部可观测性通过 Neon 的**原生推送集成**（Scale 套餐，覆盖项目内全部计算节点）或**外部 Postgres 协议客户端**实现。

---

## 1. 原生导出集成（Scale 套餐）

> 来源：[Datadog integration](https://neon.com/docs/guides/datadog)（更新于 2026-11-06） · [Grafana Cloud integration](https://neon.com/docs/guides/grafana-cloud)（更新于 2026-11-13） · [OpenTelemetry](https://neon.com/docs/guides/opentelemetry)（更新于 2026-12-02）

| 集成平台 | 状态与套餐 | 传输协议与路由 | 关键说明 |
| --- | --- | --- | --- |
| **Datadog** | 指标 GA、日志 Beta · **Scale** | Datadog API Key + 区域站点 | 自动采集项目内所有计算节点；指标 label 映射为 Datadog **tags**；提供官方预置 Dashboard JSON。 |
| **Grafana Cloud** | 指标 GA、日志 Beta · **Scale** | 原生 **OTLP** → 指标自动路由至 **Mimir**，Postgres 日志路由至 **Loki** | 使用 Grafana Cloud OTLP 端点（`https://otlp-gateway-{region}.grafana.net/otlp`）与 Instance ID/API Token；提供官方 Dashboard JSON 并支持 LogQL 查询。 |
| **OpenTelemetry (OTLP)** | Beta · **Scale** | **HTTP（HTTP/2，推荐）**或 **gRPC**，对接任意 OTLP 后端（Grafana OSS LGTM、New Relic、Honeycomb、Better Stack 等） | **HTTP 模式仅填基础 URL**，Neon 自动追加 `/v1/metrics` 与 `/v1/logs`（gRPC 按原 URL 发送）。支持自定义资源属性（如 `service.name`）。Collector 须**公网可达**（不可用 `localhost`，需开放 `4318` HTTP 或 `4317` gRPC 端口）。 |

**通用注意事项**：
- 导出覆盖项目下所有分支的全部计算节点（不含 Time Travel 临时端点）。
- 处于 Scale-to-Zero 挂起状态的计算节点不上报数据（图表会出现断点）；新建集成后需执行一次查询唤醒计算节点以验证连通性。
- Postgres 日志导出通过节点内 `rsyslogd` 转发，计入**公网出站流量**配额。

---

## 2. 外部 Postgres 协议工具（`pgAdmin` 与 `PgHero`）

> 来源：[Monitor Neon with pgAdmin](https://neon.com/docs/introduction/monitor-pgadmin)（更新于 2026-09-16） · [Monitor Neon with PgHero](https://neon.com/docs/introduction/monitor-pghero)（更新于 2026-11-04）

- **pgAdmin 4**：
  - 通过标准 Postgres TLS 连接实时监控活跃会话、TPS、元组操作与块 I/O。
  - **注意**：pgAdmin 持续轮询会**阻止计算节点缩容至零（Scale to Zero）**；其 System Statistics 标签依赖的 `system_stats` 扩展在 Neon 上**不受支持**。
- **PgHero**：
  - 开源 Postgres 性能分析面板（常通过 Docker 传入 `DATABASE_URL=<neon_connection_string>` 运行），用于定位慢查询、待 Vacuum 表、重复/缺失索引及按用户统计的连接数。
  - **前提**：需在目标数据库启用 `pg_stat_statements` 扩展。
