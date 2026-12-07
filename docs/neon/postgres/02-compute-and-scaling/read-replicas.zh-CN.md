---
title: "只读副本 (Read Replicas)"
category: "Compute & Scaling"
lang: zh-CN
canonical: "./read-replicas.md"
fetched_at: "2026-12-06"
sources:
  - title: "Neon Read Replicas"
    url: "https://neon.com/docs/introduction/read-replicas"
    last_updated: "2026-11-09"
  - title: "Create and manage Read Replicas"
    url: "https://neon.com/docs/guides/read-replica-guide"
    last_updated: "2026-12-01"
  - title: "Provide read-only access with Read Replicas"
    url: "https://neon.com/docs/guides/read-only-access-read-replicas"
    last_updated: "2026-11-09"
  - title: "Run ad-hoc queries with Read Replicas"
    url: "https://neon.com/docs/guides/read-replica-adhoc-queries"
    last_updated: "2026-11-10"
  - title: "Run analytics queries with Read Replicas"
    url: "https://neon.com/docs/guides/read-replica-data-analysis"
    last_updated: "2026-11-10"
  - title: "Scale your application with Read Replicas"
    url: "https://neon.com/docs/guides/read-replica-integrations"
    last_updated: "2026-11-10"
  - title: "Use Neon read replicas with Prisma"
    url: "https://neon.com/docs/guides/read-replica-prisma"
    last_updated: "2026-11-10"
---

# 只读副本 (Read Replicas)

> 语言：[English](./read-replicas.md) | **简体中文**

Neon 只读副本（Read Replicas）是挂载在任意分支上的独立只读 Postgres 计算节点，直接从与主读写计算节点**相同的底层存储**提供读服务——不复制数据、不产生额外存储成本。

## 架构与核心特性

> 来源：[Neon Read Replicas](https://neon.com/docs/introduction/read-replicas)（更新于 2026-11-09）

- **共享存储、零数据复制**：主计算节点与所有只读副本均向同一个 **Pageserver** 发起读请求。创建只读副本只需拉起一个只读计算实例（耗时数秒），不产生额外存储或数据传输费用。
- **异步更新（最终一致性）**：主计算节点的写入先由 **Safekeepers** 持久化保存，再交由 Pageservers 处理；与此同时，Safekeepers 将最新变更同步推送给只读副本以保持数据一致。
- **独立计算资源控制**：每个只读副本均可独立配置 CU 规格、**自动扩缩容（Autoscaling）**与**缩容至零（Scale to Zero）**。只读副本休眠至零不会积累存储追赶延迟，被查询唤醒时几乎立即可见主节点最新数据。
- **同地域限制**：原生只读副本仅支持创建在与数据库**相同的地域（region）**。如需跨地域只读副本，可在目标地域创建独立的 Neon 项目，并通过[逻辑复制](./logical-replication.zh-CN.md)同步数据。

### 套餐配额限制

| 限制维度 | 限额 |
| --- | --- |
| 单分支（所有套餐） | 每个分支最多 **6 个只读副本**（若分支已有超过 6 个副本，现有副本可继续运行，但降至限额以下前无法新增）。 |
| Free 套餐（单项目） | 每个项目最多 **3 个只读副本计算节点**。 |
| Agent 套餐（单项目） | 每个项目最多 **3 个只读副本**。 |

## 生命周期管理（CLI 与 API）

> 来源：[Create and manage Read Replicas](https://neon.com/docs/guides/read-replica-guide)（更新于 2026-12-01） · [Neon Read Replicas](https://neon.com/docs/introduction/read-replicas)（更新于 2026-11-09）

可通过 Neon Console（**Branches > Computes**）、Neon CLI 或 Neon API 管理只读副本。

### 创建只读副本

```bash
# Neon CLI
neon branches add-compute <branch_id_or_name> --type read_only
```

```bash
# Neon API
curl --request POST \
     --url https://console.neon.tech/api/v2/projects/<project_id>/endpoints \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY" \
     --header 'Content-Type: application/json' \
     --data '
{
  "endpoint": {
    "type": "read_only",
    "branch_id": "<branch_id>"
  }
}
' | jq
```

### 查询、修改与删除（API）

```bash
# 列出端点（只读副本的 "type" 为 "read_only"）
curl -X GET \
     "https://console.neon.tech/api/v2/projects/<project_id>/endpoints" \
     -H 'accept: application/json' \
     -H "Authorization: Bearer $NEON_API_KEY"

# 更新计算规格、自动扩缩容或缩容至零配置
curl --request PATCH \
     --url https://console.neon.tech/api/v2/projects/<project_id>/endpoints/<endpoint_id> \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY" \
     --header 'Content-Type: application/json' \
     --data '
{
  "endpoint": {
    "autoscaling_limit_min_cu": 0.5,
    "autoscaling_limit_max_cu": 2,
    "suspend_timeout_seconds": 300,
    "provisioner": "k8s-neonvm"
  }
}
'

# 删除只读副本（永久生效；需要时可在数秒内重建）
curl --request DELETE \
     --url https://console.neon.tech/api/v2/projects/<project_id>/endpoints/<endpoint_id> \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY"
```

### 连接与只读限制

每个只读副本拥有独立的 `endpoint_id` 主机名（同样支持添加 `-pooler` 启用连接池）：

```text
postgresql://[user]:[password]@[replica_endpoint_hostname]/[dbname]?sslmode=require&channel_binding=require
```

向只读副本发送任何写入（`INSERT`、`UPDATE`、`DELETE`）或 DDL（`CREATE TABLE`、`ALTER TABLE`）都会立即报错：

```text
ERROR: cannot execute INSERT in a read-only transaction (SQLSTATE 25006)
```

## 监控与参数同步

> 来源：[Create and manage Read Replicas](https://neon.com/docs/guides/read-replica-guide)（更新于 2026-12-01）

### 复制延迟监控指标

在 Neon Console 的 **Monitoring** 页面（在 **Compute** 下拉框中选择 **Replica** 计算节点）提供两项延迟图表：
- **Replication delay bytes**：已从主计算节点发出但尚未在副本应用的数据字节数（数值偏高通常意味着复制积压或副本资源受限）。
- **Replication delay seconds**：主计算节点最后一次提交事务到副本应用该事务之间的时间延迟（秒）。

### 自动参数同步

只读副本上的部分 Postgres 参数不能低于主读写计算节点的配置。只读副本启动时，Neon 会自动将以下参数与主计算节点同步：
- `max_connections`
- `max_prepared_transactions`
- `max_locks_per_transaction`
- `max_wal_senders`
- `max_worker_processes`

> **生产运维规范**：每当你**调整主读写计算节点的规格**后，务必重启关联的只读副本以保持上述参数一致。参数不一致是引发复制延迟的常见原因；排查延迟时应依次检查延迟指标、核对参数对齐情况并重启对应只读副本。

## 典型应用场景

### 向合作伙伴与第三方提供只读访问

> 来源：[Provide read-only access with Read Replicas](https://neon.com/docs/guides/read-only-access-read-replicas)（更新于 2026-11-09）

通过 Neon Console 或 API 创建的角色默认会加入 `neon_superuser`（具备管理权限）。如需为合作伙伴、分析师或外部工具授予最小权限的只读访问，应使用 Neon CLI 创建专用只读角色，并配合只读副本端点连接串：

```bash
# 创建只读角色（密码仅打印一次，后续可用 `neon roles reset-password` 重置）
neon roles create --name partner --access read_only \
  --project-id <project_id> --branch <branch_name>

# 生成指向只读副本的连接字符串
neon connection-string <branch_name> \
  --project-id <project_id> \
  --role-name partner \
  --database-name <dbname> \
  --endpoint-type read_only
```

### 即席查询与分析 / BI 负载

> 来源：[Run ad-hoc queries with Read Replicas](https://neon.com/docs/guides/read-replica-adhoc-queries)（更新于 2026-11-10） · [Run analytics queries with Read Replicas](https://neon.com/docs/guides/read-replica-data-analysis)（更新于 2026-11-10）

将重型聚合、探索性 SQL、排障查询或 BI 工具（如 **Metabase**）同步任务卸载到专用只读副本，避免大表扫描影响主节点 OLTP 性能：
- 为副本开启 **Autoscaling** 以承接突发分析扫描。
- 开启 **Scale to Zero**（默认空闲 5 分钟挂起），使副本仅在 BI 同步或即席查询执行时唤醒并在结束后自动休眠；一次性任务完成后也可直接删除副本。

## 应用与 ORM 框架集成

> 来源：[Scale your application with Read Replicas](https://neon.com/docs/guides/read-replica-integrations)（更新于 2026-11-10） · [Use Neon read replicas with Prisma](https://neon.com/docs/guides/read-replica-prisma)（更新于 2026-11-10）

### Prisma（`@prisma/extension-read-replicas`）

在 Prisma 7 中，每个只读副本都需要配置独立的 `PrismaNeon` 驱动适配器与 `PrismaClient` 实例（而非直接传入 URL 字符串）：

```bash
npm install @prisma/extension-read-replicas @prisma/adapter-neon
```

```javascript
import 'dotenv/config';
import { PrismaClient } from './generated/prisma';
import { PrismaNeon } from '@prisma/adapter-neon';
import { readReplicas } from '@prisma/extension-read-replicas';

const mainAdapter = new PrismaNeon({ connectionString: process.env.DATABASE_URL });
const replicaAdapter1 = new PrismaNeon({ connectionString: process.env.DATABASE_REPLICA_URL_1 });
const replicaAdapter2 = new PrismaNeon({ connectionString: process.env.DATABASE_REPLICA_URL_2 });

const prisma = new PrismaClient({ adapter: mainAdapter }).$extends(
  readReplicas({
    replicas: [
      new PrismaClient({ adapter: replicaAdapter1 }),
      new PrismaClient({ adapter: replicaAdapter2 }),
    ],
  })
);

// 读查询会随机路由至其中一个只读副本
await prisma.post.findMany();

// 写操作与 $transaction 始终路由至主计算节点
await prisma.post.create({ data: { /* ... */ } });

// 显式绕过只读副本，直接从主计算节点读取
const freshPosts = await prisma.$primary().post.findMany();
```

若在 Prisma Client 中误向只读副本发起写入，会抛出 **`P2039`** 错误（底层对应 Postgres `SQLSTATE 25006`）。

### Drizzle ORM（`withReplicas`）

```typescript
import { eq } from 'drizzle-orm';
import { drizzle } from 'drizzle-orm/node-postgres';
import { withReplicas } from 'drizzle-orm/pg-core';

const primaryDb = drizzle(process.env.DATABASE_URL!);
const read1 = drizzle(process.env.DATABASE_REPLICA_URL_1!);
const read2 = drizzle(process.env.DATABASE_REPLICA_URL_2!);

const db = withReplicas(primaryDb, [read1, read2]);

// SELECT 路由至 read1 或 read2；写操作路由至 primaryDb
await db.select().from(usersTable);
await db.delete(usersTable).where(eq(usersTable.id, 1));
```

### Laravel（`config/database.php`）

```php
'pgsql' => [
    'driver' => 'pgsql',
    'read' => ['host' => env('DB_READ_HOST')],
    'write' => ['host' => env('DB_WRITE_HOST')],
    'sticky' => true,
    'port' => env('DB_PORT', '5432'),
    'database' => env('DB_DATABASE', 'laravel'),
    'username' => env('DB_USERNAME', 'root'),
    'password' => env('DB_PASSWORD', ''),
    'sslmode' => 'prefer',
],
```

### Django（`DATABASE_ROUTERS`）

在 `DATABASES` 中配置 `'default'`（主节点）与 `'replica'`（只读副本），设置 `DATABASE_ROUTERS = ['notes.db_router.PrimaryReplicaRouter']` 并定义读写路由规则：

```python
class PrimaryReplicaRouter:
    def db_for_read(self, model, **hints):
        return 'replica'
    def db_for_write(self, model, **hints):
        return 'default'
    def allow_relation(self, obj1, obj2, **hints):
        return True
    def allow_migrate(self, db, app_label, model_name=None, **hints):
        return True
```

### Entity Framework Core

分别为写库和读库定义独立的 `DbContext` 子类（`TodoDbContext` 绑定主连接字符串，`TodoDbReadContext` 绑定只读副本连接字符串），将读查询与写事务隔离。
