---
title: "Neon 平台管理与运维文档总览"
category: "Overview"
lang: zh-CN
canonical: "./README.md"
fetched_at: "2026-12-06"
sources:
  - title: "Platform overview"
    url: "https://neon.com/docs/manage/platform"
    last_updated: "2026-11-21"
---

# Neon 平台管理与运维文档总览

> 语言：[English](./README.md) | **简体中文**

> 来源：[Platform overview](https://neon.com/docs/manage/platform)（更新于 2026-11-21）

本目录收录了 Neon 平台 **Manage & operate** 文档的结构化技术总结与完整溯源记录，覆盖 [`https://neon.com/docs/manage/platform`](https://neon.com/docs/manage/platform) 左侧导航 `Platform → Manage & operate` 下的全部 **40** 个独立官方页面。

- **权威版本**：英文总结（`*.md`）
- **中文对照**：简体中文总结（`*.zh-CN.md`）
- **全量溯源台账**：[SOURCES.md](./SOURCES.md)（记录全部 40 个官方页面的 URL、上游 `last_updated` 更新日期及本地文档映射）

---

## Neon 平台全景简介

Neon 是面向应用与 AI Agent 的 Serverless 后端平台，所有服务均随数据库一起分支，用于开发、测试与预览：

- **Lakebase Postgres**：支持分支、自动扩缩容、缩容至零与即时恢复的 Serverless Postgres（参见 [`../postgres/README.zh-CN.md`](../postgres/README.zh-CN.md)）。
- **Auth**：托管 Better Auth（注册、OAuth、会话），用户数据直接存储在 Postgres 中并随分支同步。
- **Data API**：无需后端代码的 PostgREST 兼容 HTTPS 查询接口。
- **Object Storage**：兼容 S3、可随数据库分支的对象存储。
- **Functions**：与数据库同部署的长运行 Node.js Serverless 函数。
- **AI Gateway**：内置于 Neon 项目的统一大模型 API（前沿模型与开源模型）。
- **Realtime**：面向应用与 Agent 的实时 Live SQL 与响应式开发体验。

本组文档聚焦平台**日常管理与运维**层：账号与安全、双层权限与组织管理、项目与资源生命周期、监控可观测性与第三方集成、生产就绪检查、平台维护窗口及云区域可用性。

---

## 文档导航

| 模块 | 英文权威版（EN） | 中文对照版（ZH-CN） | 源页面数 | 涵盖范围 |
| --- | --- | --- | ---: | --- |
| **00. 总览** | [README.md](./README.md) | [README.zh-CN.md](./README.zh-CN.md) | 1 | 平台管理总览与文档导航 |
| **01. 访问与协作** | [accounts-and-permissions.md](./01-access-and-collaboration/accounts-and-permissions.md) | [accounts-and-permissions.zh-CN.md](./01-access-and-collaboration/accounts-and-permissions.zh-CN.md) | 7 | 账号设置（2FA、Passkeys、注销）、双层 RBAC 与项目级权限、旧版项目共享、Postgres 角色访问控制、API Keys、账号恢复 |
| | [organizations.md](./01-access-and-collaboration/organizations.md) | [organizations.zh-CN.md](./01-access-and-collaboration/organizations.zh-CN.md) | 7 | 组织管理、域名自动加入、项目迁移、Organizations API、用量指标查询 API、Organizations CLI |
| **02. 项目与资源** | [projects-and-resources.md](./02-projects-and-resources/projects-and-resources.md) | [projects-and-resources.zh-CN.md](./02-projects-and-resources/projects-and-resources.zh-CN.md) | 8 | 项目管理、多租户架构模式、分支、计算节点、Postgres 角色、数据库、Tables 界面、第三方集成 |
| **03. 监控与可观测性** | [built-in-monitoring.md](./03-monitoring-and-observability/built-in-monitoring.md) | [built-in-monitoring.zh-CN.md](./03-monitoring-and-observability/built-in-monitoring.zh-CN.md) | 7 | 监控总览、指标与日志参考、Console 监控面板、系统操作日志、活跃查询、查询性能、日志查看 |
| | [third-party-integrations.md](./03-monitoring-and-observability/third-party-integrations.md) | [third-party-integrations.zh-CN.md](./03-monitoring-and-observability/third-party-integrations.zh-CN.md) | 5 | Datadog、Grafana Cloud、OpenTelemetry（OTLP）、pgAdmin、PgHero |
| **04. 运维与维护** | [operations-and-maintenance.md](./04-operations-and-maintenance/operations-and-maintenance.md) | [operations-and-maintenance.zh-CN.md](./04-operations-and-maintenance/operations-and-maintenance.zh-CN.md) | 5 | 生产就绪检查清单、平台维护策略、计算节点与 Postgres 更新窗口、云区域支持 |
| **溯源台账** | [SOURCES.md](./SOURCES.md) | — | 40 / 40 | 完整来源清单与同步追踪表 |
