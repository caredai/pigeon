---
title: "项目、多租户、分支、计算节点、角色、数据库与控制台工具"
category: "Projects & Resources"
lang: zh-CN
canonical: "./projects-and-resources.md"
fetched_at: "2026-12-06"
sources:
  - title: "Manage projects"
    url: "https://neon.com/docs/manage/projects"
    last_updated: "2026-12-01"
  - title: "Multitenancy with Neon"
    url: "https://neon.com/docs/guides/multitenancy"
    last_updated: "2026-10-09"
  - title: "Manage branches"
    url: "https://neon.com/docs/manage/branches"
    last_updated: "2026-12-01"
  - title: "Manage computes"
    url: "https://neon.com/docs/manage/computes"
    last_updated: "2026-11-21"
  - title: "Manage roles"
    url: "https://neon.com/docs/manage/roles"
    last_updated: "2026-12-01"
  - title: "Manage databases"
    url: "https://neon.com/docs/manage/databases"
    last_updated: "2026-11-29"
  - title: "Managing your data and schemas in the Neon Console"
    url: "https://neon.com/docs/guides/tables"
    last_updated: "2026-12-04"
  - title: "Manage integrations"
    url: "https://neon.com/docs/manage/integrations"
    last_updated: "2026-06-05"
---

# 项目、多租户、分支、计算节点、角色、数据库与控制台工具

> 语言：[English](./projects-and-resources.md) | **简体中文**

---

## 1. 项目生命周期与 7 天删除恢复

> 来源：[Manage projects](https://neon.com/docs/manage/projects)（更新于 2026-12-01）

**Neon 项目（Project）**是聚合分支、计算节点、数据库、角色、快照及平台服务的顶层工作区。付费套餐**无单分支硬存储上限**，存储随用量自动增长。

- **默认资源**：新建项目自动包含默认根分支（Console 默认命名 `production`，CLI/API 默认 `main`）、主读写计算节点、默认数据库（`neondb`）以及默认 `neon_superuser` 角色（`neondb_owner`）。
- **项目级配置**：默认计算节点 Autoscaling/Scale-to-zero、Instant Restore & Time Travel 的 History Window、定时维护更新窗口、项目级权限、IP Allow、Data API 以及逻辑复制开关。
- **7 天删除恢复期**（区别于分支 PITR 的 History Window）：
  - 误删项目可在 **7 天**内恢复，恢复期间**不收取存储费或恢复费**（需组织 Admin 或项目 Admin 权限）。
  - **自动恢复项**：全部分支、端点、快照、计算配置、项目设置（IP Allow、逻辑复制、受保护分支、定时更新）、协作者、连接串以及 Vercel 托管项目的重新导入。*（删除期间已过期的分支会被永久清除，不再恢复。）*
  - **需手动重新配置项**：Data API（含 `authenticated`/`anonymous` 角色）、GitHub 集成、Neon/Vercel 集成、监控集成（Datadog、OTel），以及已被吊销的 Object Storage / AI Gateway 凭证*（Neon Functions 会自动获取新凭证）*。
  - **例外**：**启用 HIPAA 合规的项目不可恢复**，删除立即且永久生效。
  - **CLI / API**：`neon projects list --recoverable-only`、`neon projects recover <project_id>`、`GET /projects?recoverable=true`。

---

## 2. 多租户架构（`Project-per-User`）

> 来源：[Multitenancy with Neon](https://neon.com/docs/guides/multitenancy)（更新于 2026-10-09）

当租户需要强隔离、独立 PITR、数据驻留合规或按客户独立计费与扩缩容时，Neon 推荐采用**单租户单项目（Project-per-user）**模式：

| 架构模式 | 隔离级别 | PITR 与扩缩容 | 运维权衡 |
| --- | --- | --- | --- |
| **Shared schema（共享表）** | 最低（行级 / `tenant_id`） | 全租户共享 | Schema 迁移最简单；存在邻居干扰与爆炸半径风险 |
| **Schema-per-user（独立 Schema）** | Schema 级 | 共享计算与 PITR | 中等隔离；租户数高时易出现元数据与连接膨胀 |
| **Project-per-user（Neon 推荐）** | 实例级（独立项目、计算、存储与区域） | 独立计算、独立 PITR、缩容至零与独立项目限额（含并发活跃计算数） | 需要**控制面**（目录库维护租户 → `project_id`/连接串映射）与批量 Schema 迁移流水线（如 Drizzle ORM + GitHub Actions）及定时 S3 `pg_dump` |

---

## 3. 分支管理（Branches）

> 来源：[Manage branches](https://neon.com/docs/manage/branches)（更新于 2026-12-01）

分支是父分支的写时复制（CoW）克隆，默认继承父分支的角色与密码（启用分支保护时可为新分支生成新密码）。闲置分支超出 History Window 后会持续产生存储费用。

- **命名规则**：可选（默认使用 `br-...` ID）；API 上限 **256 字符**（Console 上限 **128 字符**）；项目内唯一、不可为空、无特殊字符限制。
- **创建数据模式**：当前数据（Current data）、历史时间点（Past data，须在 History Window 内）、仅结构（Schema-only）或脱敏数据（Anonymized data）。
- **自动过期默认值**：Console 创建默认勾选 **1 天后自动删除**（可选 1 小时、1 天、7 天或关闭）；CLI/API 默认**永不过期**。
- **分支类型**：Root branch、Default branch、Non-default branch、Protected branch、Schema-only branch、Backup branch（恢复时自动生成）以及 Expiring branch。

---

## 4. 计算节点与规格选型（Computes）

> 来源：[Manage computes](https://neon.com/docs/manage/computes)（更新于 2026-11-21）

计算节点是挂载在分支上的虚拟化 Postgres 实例，分为**主读写节点（primary）**与**只读副本（read-replica）**。

- **缓存与规格**：
  - 最高 **75% 的计算内存**用于数据缓存（≤16 CU 通过 Local File Cache 实现；**≥18 CU 固定规格计算节点**直接将 `shared_buffers` 设为 75% RAM 并启用 Huge Pages，同时关闭 LFC）。
  - **Autoscaling** 支持至 **16 CU**；大于 16 CU 为**固定规格**（Beta）。
  - `max_connections` 随计算规格自动计算。
- **常见问题与限制**：
  - **并发活跃计算节点上限**：仅统计所有**非默认分支**上处于活跃或启动中的计算节点（含只读副本）；**默认分支的计算节点与已挂起节点不计入且永不被阻塞**。超限时新计算保持挂起，连接报错 `You have exceeded the limit of concurrently active endpoints`（API 返回 `active endpoints limit exceeded`）。解决方式：启用 Scale-to-zero、清理闲置分支、采用 Project-per-tenant 分散限额，或在 Scale 套餐申请提额。
  - **`No space left on device`（`SQLSTATE 53100`）**：Postgres 临时文件（`pgsql_tmp`）本地盘大小为 `max(20 GiB, 15 GiB × max_CU)`。可通过终止/优化重临时表查询或调整第三方同步/复制管道缓解。

---

## 5. Postgres 角色管理（Roles）

> 来源：[Manage roles](https://neon.com/docs/manage/roles)（更新于 2026-12-01）

- **作用域与上限**：分支级隔离，单分支上限 **500 个角色**。
- **`neon_superuser`**：通过 Console、API 或未带 `--access` 的 CLI 创建的角色自动获得 `neon_superuser`，包含 `CREATEDB`、`CREATEROLE`、`BYPASSRLS`、`REPLICATION` 以及事件触发器创建/删除权限（不可修改事件触发器关联函数，不可修改 `neon_superuser` 本身或将其设为库所有者，不可对 `pg_catalog` 内置函数 `GRANT`/`REVOKE EXECUTE`）。Neon 内部运维角色（如 `neon_service`）也可能拥有 `neon_superuser`，切勿修改。
- **SQL 创建的角色**：**不具备** `neon_superuser`，仅获标准 `public` Schema 默认权限；支持 `NOLOGIN` 组角色。
- **保留角色名**（禁止使用）：`pg_*` 前缀、`neon_superuser`、`cloud_admin`、`zenith_admin`、`public`、`none`、`web_access`、`token_roles`。

---

## 6. 数据库管理与对象所有权转移（Databases）

> 来源：[Manage databases](https://neon.com/docs/manage/databases)（更新于 2026-11-29）

- **限制**：分支级隔离；**不支持 `TABLESPACE` 参数**。
- **保留数据库名**：`postgres`、`template0`、`template1`。
- **所有权转移变通方案**：因 `neon_superuser` 非完整 Postgres 超级用户，两角色间直接执行 `ALTER TABLE ... OWNER TO` 会失败，需借助共享的 `NOLOGIN` 组角色中转：
  ```sql
  -- 以数据库所有者执行
  CREATE ROLE table_owners NOLOGIN;
  GRANT USAGE, CREATE ON SCHEMA public TO table_owners;
  GRANT table_owners TO current_owner, new_owner;

  -- 以 current_owner 执行（单表或使用 REASSIGN OWNED 批量转移）
  ALTER TABLE your_table OWNER TO table_owners;
  -- 或：REASSIGN OWNED BY current_owner TO table_owners;

  -- 以 new_owner 执行
  ALTER TABLE your_table OWNER TO new_owner;
  -- 或：REASSIGN OWNED BY table_owners TO new_owner;
  ```
  *（注意：`REASSIGN OWNED` 作用于当前库内所有对象类型及该角色拥有的其他数据库，且不会修改既有 `GRANT` 权限。）*

---

## 7. Console Tables 界面与集成中心

> 来源：[Managing your data and schemas in the Neon Console](https://neon.com/docs/guides/tables)（更新于 2026-12-04） · [Manage integrations](https://neon.com/docs/manage/integrations)（更新于 2026-06-05）

- **Tables 可视化编辑器**：支持浏览数据库/Schema/表/视图/枚举；筛选、排序、行内编辑、新增、复制、删除记录；将当前加载行导出为 **JSON、CSV 或 SQL**；可视化创建/修改表、列、约束、索引、视图、枚举与 **RLS 策略**；并与父分支进行 Schema 对比。
- **Integrations 集成中心**：统一管理项目的自动化与手动第三方集成（GitHub、Vercel、Datadog、Grafana Cloud 等），并支持提交新集成需求。
