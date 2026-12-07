---
title: "Read Replicas"
category: "Compute & Scaling"
lang: en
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

# Read Replicas

> Languages: **English** | [简体中文](./read-replicas.zh-CN.md)

Neon Read Replicas are independent read-only Postgres computes attached to any branch that serve read queries from the **same underlying storage** as the primary read-write compute—without duplicating data or incurring extra storage costs.

## Architecture & Key Properties

> Source: [Neon Read Replicas](https://neon.com/docs/introduction/read-replicas) (updated 2026-11-09)

- **Shared storage, zero duplication**: Both the primary compute and its read replicas read pages from the same **Pageserver**. Creating a read replica only spins up a read-only compute instance (taking a few seconds), with no additional storage or data-copy cost.
- **Asynchronous (eventually consistent) updates**: Writes from the primary compute are persisted durably by **Safekeepers** before being processed by Pageservers; Safekeepers simultaneously stream the latest changes to read replica computes to keep them up to date.
- **Independent compute controls**: Each read replica supports independent CU sizing, **Autoscaling**, and **Scale to Zero**. Allowing a replica to scale to zero does not accumulate data-copy lag—when awakened by a query, it is up to date with the primary almost instantly.
- **Same-region constraint**: Native read replicas can only be created in the **same region** as the database. For cross-region read replicas, create a separate Neon project in the target region and replicate data via [logical replication](./logical-replication.md).

### Plan Limits

| Limit Scope | Limit |
| --- | --- |
| Per branch (all plans) | Up to **6 read replicas** per branch (existing branches with >6 keep running, but no new replica can be added until below the limit). |
| Free plan (per project) | Up to **3 read replica computes** per project. |
| Agent plan (per project) | Up to **3 read replicas** per project. |

## Lifecycle Management (CLI & API)

> Source: [Create and manage Read Replicas](https://neon.com/docs/guides/read-replica-guide) (updated 2026-12-01) · [Neon Read Replicas](https://neon.com/docs/introduction/read-replicas) (updated 2026-11-09)

Read replicas can be managed via the Neon Console (**Branches > Computes**), Neon CLI, or Neon API.

### Create a Read Replica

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

### List, Edit & Delete via API

```bash
# List endpoints (read replicas have "type": "read_only")
curl -X GET \
     "https://console.neon.tech/api/v2/projects/<project_id>/endpoints" \
     -H 'accept: application/json' \
     -H "Authorization: Bearer $NEON_API_KEY"

# Update compute size, autoscaling, or scale-to-zero settings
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

# Delete a read replica (permanent; a new one can be created in seconds)
curl --request DELETE \
     --url https://console.neon.tech/api/v2/projects/<project_id>/endpoints/<endpoint_id> \
     --header 'Accept: application/json' \
     --header "Authorization: Bearer $NEON_API_KEY"
```

### Connecting & Read-Only Enforcement

Each read replica has its own `endpoint_id` hostname (supporting `-pooler` for connection pooling):

```text
postgresql://[user]:[password]@[replica_endpoint_hostname]/[dbname]?sslmode=require&channel_binding=require
```

Any write (`INSERT`, `UPDATE`, `DELETE`) or DDL (`CREATE TABLE`, `ALTER TABLE`) sent to a read replica fails immediately:

```text
ERROR: cannot execute INSERT in a read-only transaction (SQLSTATE 25006)
```

## Monitoring & Parameter Synchronization

> Source: [Create and manage Read Replicas](https://neon.com/docs/guides/read-replica-guide) (updated 2026-12-01)

### Replication Delay Metrics

On the Neon Console **Monitoring** page (when selecting a **Replica** compute from the **Compute** menu), two lag graphs are available:
- **Replication delay bytes**: Total bytes sent from the primary compute that have not yet been applied on the replica (high values indicate backlog or replica resource constraints).
- **Replication delay seconds**: Time lag in seconds between the last committed transaction on the primary and its application on the replica.

### Automatic Parameter Synchronization

Certain Postgres parameters on a read replica must not be lower than on the primary read-write compute. Neon automatically synchronizes the following settings from the primary when a read replica starts:
- `max_connections`
- `max_prepared_transactions`
- `max_locks_per_transaction`
- `max_wal_senders`
- `max_worker_processes`

> **Production rule**: Whenever you **resize your primary read-write compute**, restart associated read replicas so these parameters remain aligned. Misaligned parameters are a common cause of replication lag; diagnose lag by checking delay metrics, verifying parameter alignment, and restarting affected read replicas.

## Common Use Cases

### Read-Only Access for Partners & Third Parties

> Source: [Provide read-only access with Read Replicas](https://neon.com/docs/guides/read-only-access-read-replicas) (updated 2026-11-09)

Roles created via the Neon Console or API are added to `neon_superuser` (admin privileges). To grant least-privilege read-only access to partners, analysts, or external tools, create a dedicated read-only role and pair it with a read replica endpoint:

```bash
# Create a read-only role (prints the password once; use `neon roles reset-password` if needed)
neon roles create --name partner --access read_only \
  --project-id <project_id> --branch <branch_name>

# Generate a connection string targeting the read replica
neon connection-string <branch_name> \
  --project-id <project_id> \
  --role-name partner \
  --database-name <dbname> \
  --endpoint-type read_only
```

### Ad-Hoc & Analytics / BI Queries

> Source: [Run ad-hoc queries with Read Replicas](https://neon.com/docs/guides/read-replica-adhoc-queries) (updated 2026-11-10) · [Run analytics queries with Read Replicas](https://neon.com/docs/guides/read-replica-data-analysis) (updated 2026-11-10)

Offload heavy aggregations, exploratory SQL, troubleshooting queries, or BI tool syncs (such as **Metabase**) onto a dedicated read replica so large scans do not degrade OLTP performance on the primary compute:
- Configure **Autoscaling** on the replica to absorb bursty analytical scans.
- Enable **Scale to Zero** (5-minute default idle timeout) so the replica wakes only when a BI sync or ad-hoc query runs and suspends immediately afterward—or delete it after one-off jobs.

## Application & ORM Integrations

> Source: [Scale your application with Read Replicas](https://neon.com/docs/guides/read-replica-integrations) (updated 2026-11-10) · [Use Neon read replicas with Prisma](https://neon.com/docs/guides/read-replica-prisma) (updated 2026-11-10)

### Prisma (`@prisma/extension-read-replicas`)

In Prisma 7, each replica requires its own `PrismaNeon` driver adapter and `PrismaClient` instance (rather than passing raw URLs):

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

// Routed randomly to one of the read replicas
await prisma.post.findMany();

// Writes and $transaction always run on the primary compute
await prisma.post.create({ data: { /* ... */ } });

// Explicitly bypass replicas to read from the primary compute
const freshPosts = await prisma.$primary().post.findMany();
```

If a write is accidentally routed to a read replica in Prisma Client, it raises error **`P2039`** (wrapping Postgres `SQLSTATE 25006`).

### Drizzle ORM (`withReplicas`)

```typescript
import { eq } from 'drizzle-orm';
import { drizzle } from 'drizzle-orm/node-postgres';
import { withReplicas } from 'drizzle-orm/pg-core';

const primaryDb = drizzle(process.env.DATABASE_URL!);
const read1 = drizzle(process.env.DATABASE_REPLICA_URL_1!);
const read2 = drizzle(process.env.DATABASE_REPLICA_URL_2!);

const db = withReplicas(primaryDb, [read1, read2]);

// SELECT routed to read1 or read2; mutations routed to primaryDb
await db.select().from(usersTable);
await db.delete(usersTable).where(eq(usersTable.id, 1));
```

### Laravel (`config/database.php`)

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

### Django (`DATABASE_ROUTERS`)

Configure `'default'` (primary) and `'replica'` entries in `DATABASES`, set `DATABASE_ROUTERS = ['notes.db_router.PrimaryReplicaRouter']`, and route reads vs writes:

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

Configure separate read and write `DbContext` subclasses (`TodoDbContext` bound to the primary connection string, `TodoDbReadContext` bound to the replica connection string) to isolate read queries from write transactions.
