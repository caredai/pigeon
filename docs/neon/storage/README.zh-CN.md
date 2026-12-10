---
title: "Neon 对象存储文档总览"
category: "Overview"
lang: zh-CN
canonical: "./README.md"
fetched_at: "2026-12-09"
sources:
  - title: "Neon Object Storage"
    url: "https://neon.com/docs/storage/overview"
    last_updated: "2026-12-08"
---

# Neon 对象存储文档总览

> 语言：[English](./README.md) | **简体中文**

> 来源：[Neon Object Storage](https://neon.com/docs/storage/overview)（更新于 2026-12-08）

本目录收录了 **Neon Object Storage** 产品文档的结构化技术总结与完整溯源记录：覆盖从 [`https://neon.com/docs/storage/overview`](https://neon.com/docs/storage/overview) 起、文档导航 `Object Storage` 下的全部 **15** 个页面，外加概览页在 *Explore features* 中列出的**对象上传函数触发器**页面（共 16 页）。

- **权威版本**：英文总结（`*.md`）
- **中文对照**：简体中文总结（`*.zh-CN.md`）
- **全量溯源台账**：[SOURCES.md](./SOURCES.md)（记录全部 16 个官方页面的 URL、上游 `last_updated` 更新日期及本地文档映射）

---

## 产品概览

**Neon Object Storage** 是内置于 Neon 项目中的 S3 风格对象存储。其核心特性是**文件随数据库一起分支**：每个分支拥有自己的桶与对象写时复制视图，通过分支专属的 S3 端点访问，并以 Neon 作用域凭据认证。

| 能力 | 概要 | 详细文档 |
| --- | --- | --- |
| **随数据库分支** | 每个分支拥有独立的存储视图；从父分支重置会同时重置存储（PITR 恢复则不会）。 | [桶与对象 § 5](./02-buckets-and-objects/buckets-objects-and-triggers.zh-CN.md#5-分支语义) |
| **写时复制分叉** | 子分支在分叉时继承父分支对象，不复制数据。 | [桶与对象](./02-buckets-and-objects/buckets-objects-and-triggers.zh-CN.md) |
| **S3 风格访问** | 用 AWS SDK、boto3、AWS CLI 或 Files SDK 访问分支端点；实现 S3 API 子集，仅支持路径风格 + SigV4。 | [S3 兼容性](./04-reference/s3-compatibility-logs-and-troubleshooting.zh-CN.md) |
| **统一凭据体系** | 与 AI Gateway、Functions 共用分支作用域凭据（`storage:read` / `storage:write`）。 | [快速入门与认证](./01-get-started/quickstart-and-authentication.zh-CN.md) |
| **与计算分离** | 存储请求不经过 Postgres 计算节点：计算挂起时依然可用，且不会唤醒它。 | — |
| **事件驱动** | `storage_object_created` 触发器在上传时调用 Neon Function。 | [桶与对象 § 6](./02-buckets-and-objects/buckets-objects-and-triggers.zh-CN.md#6-对象创建函数触发器) |
| **可恢复上传** | 浏览器通过 Uppy 基于 S3 分片上传，状态保存在 Neon。 | [可恢复上传](./03-uploads/resumable-uploads.zh-CN.md) |
| **日志** | Console 与 `neon logs` 中的按桶请求日志。 | [参考 § 3](./04-reference/s3-compatibility-logs-and-troubleshooting.zh-CN.md#3-桶日志) |

**入门模板**（`neondatabase/examples`，用 `neon deploy` 开通：在 `neon.ts` 中声明桶并注入 S3 凭据）：`files-sdk`（独立脚本，上传到 `public_read` 桶并输出预签名 URL）与 `ai-sdk`（Neon Function 将生成的图片存入私有桶、在 Postgres 中记录元数据，并通过预签名 URL 提供访问）。用 `neon bootstrap --template <name>` 启动。

---

## 限制

| 限制项 | 值 |
| --- | --- |
| 对象大小，单请求上传 | 5 GiB |
| 对象大小，分片上传 | 10 GiB（计划让付费套餐遵循 S3：最大 5 TB） |
| `neon buckets object put`（CLI）单文件 | 100 MiB |
| 免费套餐存储 | 每项目 5 GB |
| 付费套餐 | 总存储量和对象数无固定上限；按 GB 计量 |
| 预签名 URL 有效期 | 最长 7 天 |
| 批量删除 | 每请求 1,000 个键 |

行为性限制：

- **区域**：`aws-us-east-2`、`aws-us-east-1`、`aws-eu-central-1`、`aws-ap-southeast-1`（正逐步扩展到所有区域）。
- **单区域、无 CDN**：对象只存储在项目所在区域，所有请求（包括 `public_read` 与预签名读取）都从该区域提供。如需全球低延迟分发，需在 `public_read` 桶前自建 CDN。
- **限流**：高负载时可能返回 `503 SlowDown`；应退避重试。
- **网络控制**：IP Allow 与 Private Networking **不保护**对象存储；访问仅由凭据控制。
- **用量**：分支 Overview 页 **Project** 面板中的 **Object storage** 行显示项目所有分支的总用量。

---

## 文档地图

| 章节 | 文档（EN） | 中文对照（ZH-CN） | 来源页数 | 范围 |
| --- | --- | --- | ---: | --- |
| **00. 总览** | [README.md](./README.md) | [README.zh-CN.md](./README.zh-CN.md) | 1 | 产品概览、限制与导航地图 |
| **01. 快速入门** | [quickstart-and-authentication.md](./01-get-started/quickstart-and-authentication.md) | [quickstart-and-authentication.zh-CN.md](./01-get-started/quickstart-and-authentication.zh-CN.md) | 2 | `neon.ts` 与手动开通、分支存储端点、客户端配置、作用域凭据、S3 映射、分支绑定、凭据生命周期 |
| **02. 桶与对象** | [buckets-objects-and-triggers.md](./02-buckets-and-objects/buckets-objects-and-triggers.md) | [buckets-objects-and-triggers.zh-CN.md](./02-buckets-and-objects/buckets-objects-and-triggers.zh-CN.md) | 3 | 桶增删查、访问级别、对象操作、分片上传、预签名 URL、分支语义、对象创建函数触发器 |
| **03. 上传** | [resumable-uploads.md](./03-uploads/resumable-uploads.md) | [resumable-uploads.zh-CN.md](./03-uploads/resumable-uploads.zh-CN.md) | 7 | 分片恢复机制、CORS、废弃上传清理、Uppy 签名端点、Companion 与远程导入、浏览器签名、tus、Golden Retriever |
| **04. 参考** | [s3-compatibility-logs-and-troubleshooting.md](./04-reference/s3-compatibility-logs-and-troubleshooting.md) | [s3-compatibility-logs-and-troubleshooting.zh-CN.md](./04-reference/s3-compatibility-logs-and-troubleshooting.zh-CN.md) | 3 | 支持/不支持的 S3 操作、CORS、已知限制、桶日志、故障排查 |
| **溯源** | [SOURCES.md](./SOURCES.md) | — | 16 / 16 | 完整来源清单与同步跟踪台账 |
