---
title: "Neon Lakebase Postgres 文档总览"
category: "Overview"
lang: zh-CN
canonical: "./README.md"
fetched_at: "2026-12-06"
sources:
  - title: "Lakebase Postgres"
    url: "https://neon.com/docs/postgres/overview"
    last_updated: "2026-11-24"
---

# Neon Lakebase Postgres 文档总览

> 语言：[English](./README.md) | **简体中文**

> 来源：[Lakebase Postgres](https://neon.com/docs/postgres/overview)（更新于 2026-11-24）

本目录收录了 **Neon Lakebase Postgres** 产品文档的结构化技术总结与完整溯源记录，覆盖 [`https://neon.com/docs/postgres/overview`](https://neon.com/docs/postgres/overview) 左侧导航 `Products → Postgres` 下的全部 **200** 个独立官方页面。

- **权威版本**：英文总结（`*.md`）
- **中文对照**：简体中文总结（`*.zh-CN.md`）
- **全量溯源台账**：[SOURCES.md](./SOURCES.md)（记录全部 200 个官方页面的 URL、上游 `last_updated` 更新日期及本地文档映射）

---

## 产品概述

**Lakebase Postgres** 是 Neon 后端平台核心的 Serverless PostgreSQL 数据库。通过存算分离架构，它在保持标准 PostgreSQL 兼容性（兼容任意 Postgres 驱动、ORM 与框架）的同时，提供云原生弹性伸缩与分支工作流能力。

核心能力一览：

| 核心能力 | 说明 | 专题文档 |
| --- | --- | --- |
| **Autoscaling（自动扩缩容）** | 根据工作负载需求自动向上或向下扩展计算资源。 | [Autoscaling](./02-compute-and-scaling/autoscaling.zh-CN.md) |
| **Scale to zero（缩容至零）** | 空闲时自动挂起计算节点，仅按实际活跃使用量计费。 | [Scale to Zero](./02-compute-and-scaling/scale-to-zero.zh-CN.md) |
| **Branching（数据库分支）** | 基于写时复制（CoW）瞬间创建隔离的数据库副本，服务于 Agent、开发、测试、预览与 CI。 | [分支概念与管理](./03-branching/concepts-and-management.zh-CN.md) |
| **Read replicas（只读副本）** | 共享底层存储、独立扩展只读流量，无需复制数据。 | [只读副本](./02-compute-and-scaling/read-replicas.zh-CN.md) |
| **Instant restore（即时恢复）** | 支持在 History Window 内恢复到任意时间点或 LSN（PITR）。 | [PITR 与时间旅行](./04-backup-and-restore/pitr-and-time-travel.zh-CN.md) |
| **Connection pooling（连接池）** | 基于 PgBouncer 处理数千并发连接，避免耗尽 Postgres 连接数。 | [连接池与安全](./01-connect/pooling-and-security.zh-CN.md) |
| **Serverless driver** | 面向 Serverless 与 Edge 运行时优化的 HTTP / WebSocket 驱动。 | [连接方式](./01-connect/connection-methods.zh-CN.md) |
| **Data API & Realtime** | 基于 PostgREST + RLS 的 HTTP REST API，以及端到端类型安全的 Live SQL 实时订阅。 | [Data API](./05-data-api-and-realtime/data-api.zh-CN.md) · [Realtime](./05-data-api-and-realtime/realtime.zh-CN.md) |
| **Extensions & AI** | 托管 Postgres 扩展（`pgvector`、`PostGIS`、`pg_cron`、`pg_mooncake` 等）与 AI 检索生态。 | [扩展目录](./06-extensions-and-ai/extensions-catalog.zh-CN.md) · [AI 与向量检索](./06-extensions-and-ai/ai-and-vector-search.zh-CN.md) |

---

## 文档导航

| 模块 | 英文权威版（EN） | 中文对照版（ZH-CN） | 源页面数 | 涵盖范围 |
| --- | --- | --- | ---: | --- |
| **00. 总览** | [README.md](./README.md) | [README.zh-CN.md](./README.zh-CN.md) | 1 | 产品总览与文档导航 |
| **01. 连接** | [connection-methods.md](./01-connect/connection-methods.md) | [connection-methods.zh-CN.md](./01-connect/connection-methods.zh-CN.md) | 11 | 连接串、驱动、Serverless Driver、MCP Server、SQL Editor、`psql`/`pgcli`、GUI 工具、Looker Studio |
| | [pooling-and-security.md](./01-connect/pooling-and-security.md) | [pooling-and-security.zh-CN.md](./01-connect/pooling-and-security.zh-CN.md) | 5 | 连接池、Serverless 连接池、TLS 加密、无密码认证、延迟基准测试 |
| | [troubleshooting.md](./01-connect/troubleshooting.md) | [troubleshooting.zh-CN.md](./01-connect/troubleshooting.zh-CN.md) | 2 | 连接错误、冷启动延迟与超时排查 |
| **02. 计算与扩缩容** | [autoscaling.md](./02-compute-and-scaling/autoscaling.md) | [autoscaling.zh-CN.md](./02-compute-and-scaling/autoscaling.zh-CN.md) | 4 | Autoscaling 架构、CU/内存规格、算法原理与配置 |
| | [scale-to-zero.md](./02-compute-and-scaling/scale-to-zero.md) | [scale-to-zero.zh-CN.md](./02-compute-and-scaling/scale-to-zero.zh-CN.md) | 2 | 空闲挂起机制、超时配置与冷启动权衡 |
| | [read-replicas.md](./02-compute-and-scaling/read-replicas.md) | [read-replicas.zh-CN.md](./02-compute-and-scaling/read-replicas.zh-CN.md) | 7 | 共享存储只读副本、管理、分析/应用扩展场景与 Prisma 集成 |
| | [logical-replication.md](./02-compute-and-scaling/logical-replication.md) | [logical-replication.zh-CN.md](./02-compute-and-scaling/logical-replication.zh-CN.md) | 6 | 逻辑复制概念、Neon 发布/订阅配置、管理命令、Schema 变更与实践建议 |
| **03. 分支管理** | [concepts-and-management.md](./03-branching/concepts-and-management.md) | [concepts-and-management.zh-CN.md](./03-branching/concepts-and-management.zh-CN.md) | 6 | CoW 分支模型、工作流入门、归档、自动过期、Schema-only 分支、从父分支重置 |
| | [automation-and-auth.md](./03-branching/automation-and-auth.md) | [automation-and-auth.zh-CN.md](./03-branching/automation-and-auth.zh-CN.md) | 4 | 测试工作流、CLI/API 自动化与 Branching Authentication |
| | [twin-and-anonymization.md](./03-branching/twin-and-anonymization.md) | [twin-and-anonymization.zh-CN.md](./03-branching/twin-and-anonymization.zh-CN.md) | 6 | Neon Twin（全量与部分同步）、数据脱敏 API 与 GitHub Actions 工作流 |
| **04. 备份与恢复** | [pitr-and-time-travel.md](./04-backup-and-restore/pitr-and-time-travel.md) | [pitr-and-time-travel.zh-CN.md](./04-backup-and-restore/pitr-and-time-travel.zh-CN.md) | 5 | 备份策略对比、Instant Restore、Time Travel Assist、History Window |
| | [pg-dump-and-s3.md](./04-backup-and-restore/pg-dump-and-s3.md) | [pg-dump-and-s3.zh-CN.md](./04-backup-and-restore/pg-dump-and-s3.zh-CN.md) | 4 | `pg_dump` 手动备份与 AWS S3 定时自动备份流水线 |
| **05. Data API 与实时** | [data-api.md](./05-data-api-and-realtime/data-api.md) | [data-api.zh-CN.md](./05-data-api-and-realtime/data-api.zh-CN.md) | 12 | PostgREST Data API、RLS/JWT 安全、自定义认证、Advisors、SDK、SQL 转 REST、TS 类型与运维排障 |
| | [realtime.md](./05-data-api-and-realtime/realtime.md) | [realtime.zh-CN.md](./05-data-api-and-realtime/realtime.zh-CN.md) | 2 | Live SQL 查询与端到端类型安全响应式能力 |
| **06. 扩展与 AI** | [extensions-catalog.md](./06-extensions-and-ai/extensions-catalog.md) | [extensions-catalog.zh-CN.md](./06-extensions-and-ai/extensions-catalog.zh-CN.md) | 44 | 扩展机制、Neon 特色/关键扩展详述与全部 42 个文档化扩展速查目录 |
| | [ai-and-vector-search.md](./06-extensions-and-ai/ai-and-vector-search.md) | [ai-and-vector-search.zh-CN.md](./06-extensions-and-ai/ai-and-vector-search.zh-CN.md) | 9 | AI Starter Kit、Embeddings、`pgvector` 优化与扩展、LangChain/LlamaIndex/Semantic Kernel/Inngest 与 Colab |
| **07. Postgres 指南** | [operations-and-compatibility.md](./07-postgres-guides/operations-and-compatibility.md) | [operations-and-compatibility.zh-CN.md](./07-postgres-guides/operations-and-compatibility.zh-CN.md) | 10 | PG 版本支持、升级路径、Neon 兼容性差异、RLS（含 Drizzle）、索引与查询优化 |
| | [sql-reference.md](./07-postgres-guides/sql-reference.md) | [sql-reference.zh-CN.md](./07-postgres-guides/sql-reference.zh-CN.md) | 60 | PostgreSQL 数据类型（11 页）与内置函数（49 页）结构化速查索引 |
| **溯源台账** | [SOURCES.md](./SOURCES.md) | — | 200 / 200 | 完整来源清单与同步追踪表 |
