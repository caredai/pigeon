---
title: "Neon Realtime：实时 SQL 查询与响应式原语"
category: "Data API & Realtime"
lang: zh-CN
canonical: "./realtime.md"
fetched_at: "2026-12-06"
sources:
  - title: "Live SQL queries"
    url: "https://neon.com/docs/introduction/live-sql-queries"
    last_updated: "2026-10-15"
  - title: "Reactivity"
    url: "https://neon.com/docs/introduction/reactivity"
    last_updated: "2026-10-15"
---

# Neon Realtime：实时 SQL 查询与响应式原语

> 语言：[English](./realtime.md) | **简体中文**

Neon Realtime 将标准 Lakebase Postgres 上的 SQL 查询转化为实时推送更新的订阅，并将其直接绑定到客户端响应式状态，无需部署额外的数据库、轮询逻辑或自建同步引擎。

## 实时 SQL 查询（Live SQL Queries）

> 来源：[Live SQL queries](https://neon.com/docs/introduction/live-sql-queries)（更新于 2026-10-15）

**实时 SQL 查询（Live SQL query）**是指客户端持续订阅、而非单次执行的查询。订阅后会立即返回当前结果集，随后每当写操作提交到 Postgres 时持续推送增量变更，使应用无需轮询即可始终持有最新数据。

Realtime 在标准 Lakebase Postgres 上支持任意 SQL 查询（包括 joins、aggregates、functions 与 extensions），具备高吞吐能力，且无需运维第二套数据库或自定义同步系统。

### 封装与订阅（Seal-and-Subscribe）架构

为了安全地向不可信环境（浏览器或 AI Agent）暴露实时查询，Realtime 采用**封装与订阅（seal-and-subscribe）**模型，将查询定义与客户端订阅解耦：

1. **服务端封装（`@neon/realtime/server`）**：后端定义参数化 SQL 查询，并使用密钥将其封装。**已封装查询（sealed query）**是一个针对该精确查询与参数绑定的短期能力凭证（short-lived capability），可安全传递给浏览器或 Agent。
2. **客户端订阅（`@neon/realtime/client`）**：客户端通过 WebSocket（`wss://realtime.neon.tech/...`）连接并订阅已封装查询，经由 `onChange` 回调接收 `{ data, status }` 更新。

**服务端封装示例：**

```ts
import { createRealtime, rawSql } from "@neon/realtime/server";

const realtime = createRealtime({
  secret: process.env.NEON_REALTIME_SECRET!,
  db: "neondb",
});

// Any SQL query, including joins, aggregates, functions and extensions
const query = rawSql("select id, body from messages where channel_id = $1", [
  channelId,
]);
const sealedQuery = await realtime.seal({ query });
```

**客户端订阅示例：**

```ts
import { createRealtimeClient } from "@neon/realtime/client";

const client = createRealtimeClient({ url: "wss://realtime.neon.tech/..." });

const subscription = client.subscribe(sealedQuery);
subscription.onChange(({ data, status }) => {
  console.log(status, data);
});
```

## 响应式模型与客户端原语（Reactivity & Client Primitives）

> 来源：[Reactivity](https://neon.com/docs/introduction/reactivity)（更新于 2026-10-15）

Realtime 的响应式客户端原语构建在实时 SQL 查询之上，可在标准 Lakebase Postgres 上将每条实时查询以端到端类型安全的方式绑定到应用状态。组件只需声明所需数据，系统即自动保持数据同步，无需手写拉取与刷新代码。

### 客户端原语

| 原语 | 包 / 集成 | 行为说明 |
| - | - | - |
| **类型安全实时查询** | `@neon/realtime-react`（`useLiveQuery`） | 将 `SealedLiveQuery<T>` 绑定至 React 组件状态，沿用后端查询的行类型。每当写入改变查询结果时自动重新渲染，并支持传入 SSR 阶段的 `initialData` 进行水合。 |
| **TanStack DB 集合** | TanStack DB 集成 | 将实时 SQL 查询同步至 [TanStack DB](https://tanstack.com/db/latest/docs/overview) 集合，满足更复杂的客户端数据管理需求。 |
| **乐观更新（Optimistic mutations）** | Realtime 客户端 SDK | 先在本地应用写入以提供即时交互反馈；待写入落库并同步返回后，用服务端结果替换乐观状态。 |

### 在 React 组件中绑定实时查询

在 React 应用中，`useLiveQuery` 可将 `SealedLiveQuery<T>` 绑定到组件，并可选地以服务端渲染（SSR）加载的 `initialData` 作为初始数据：

```tsx
import { useLiveQuery } from "@neon/realtime-react";
import type { SealedLiveQuery } from "@neon/realtime/client";

interface Props {
  sealedQuery: SealedLiveQuery<Message>;
  initialData?: Message[];
}

export function Messages({ sealedQuery, initialData }: Props) {
  const { data } = useLiveQuery(sealedQuery, { initialData });

  return (
    <ul>
      {data.map((message) => (
        <li key={message.id}>{message.body}</li>
      ))}
    </ul>
  );
}
```

每当数据库写入导致该已封装查询的结果发生变化时，组件将使用最新的 `data` 自动重新渲染。

## 延伸参考

> 来源：[Live SQL queries](https://neon.com/docs/introduction/live-sql-queries)（更新于 2026-10-15） · [Reactivity](https://neon.com/docs/introduction/reactivity)（更新于 2026-10-15）

- [Realtime overview](https://neon.com/docs/realtime/overview) 与 [Quickstart](https://neon.com/docs/realtime/quickstart)
- [Defining queries](https://neon.com/docs/realtime/guides/queries) 与 [Subscribing to queries](https://neon.com/docs/realtime/guides/subscribing)
- [Live SQL API](https://neon.com/docs/realtime/reference/api) 与 [TypeScript SDK](https://neon.com/docs/realtime/sdks/typescript)
- [Client-side reactivity](https://neon.com/docs/realtime/guides/reactivity) 与 [Optimistic mutations](https://neon.com/docs/realtime/guides/mutations)
- [Next.js example](https://neon.com/docs/realtime/examples/nextjs) 与 [TanStack example](https://neon.com/docs/realtime/examples/tanstack)
