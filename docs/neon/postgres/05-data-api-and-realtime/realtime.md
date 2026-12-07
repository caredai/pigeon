---
title: "Neon Realtime: Live SQL Queries & Reactivity"
category: "Data API & Realtime"
lang: en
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

# Neon Realtime: Live SQL Queries & Reactivity

> Languages: **English** | [简体中文](./realtime.zh-CN.md)

Neon Realtime turns standard SQL queries on Lakebase Postgres into live, push-updated subscriptions and binds them to reactive client state without requiring a separate database, polling loop, or bespoke sync engine.

## Live SQL Queries

> Source: [Live SQL queries](https://neon.com/docs/introduction/live-sql-queries) (updated 2026-10-15)

A **live SQL query** is a query that a client subscribes to rather than executing once. Subscribers immediately receive the current result set and then receive incremental updates as writes commit to Postgres, keeping client state current without polling.

Realtime supports arbitrary SQL on standard Lakebase Postgres—including joins, aggregates, functions, and extensions—at high throughput, with no secondary database or custom synchronization system to operate.

### Seal-and-Subscribe Architecture

To safely expose live queries to untrusted environments (browsers or AI agents), Realtime separates query definition from subscription using a **seal-and-subscribe** model:

1. **Seal on the server (`@neon/realtime/server`)**: Your backend defines a parameterized SQL query and seals it with your secret. A **sealed query** acts as a short-lived capability scoped to that exact query and parameter binding, making it safe to pass to a browser or agent.
2. **Subscribe on the client (`@neon/realtime/client`)**: The client opens a WebSocket connection (`wss://realtime.neon.tech/...`) and subscribes to the sealed query, receiving `{ data, status }` updates via `onChange`.

**Server-side sealing:**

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

**Client-side subscription:**

```ts
import { createRealtimeClient } from "@neon/realtime/client";

const client = createRealtimeClient({ url: "wss://realtime.neon.tech/..." });

const subscription = client.subscribe(sealedQuery);
subscription.onChange(({ data, status }) => {
  console.log(status, data);
});
```

## Reactivity & Client Primitives

> Source: [Reactivity](https://neon.com/docs/introduction/reactivity) (updated 2026-10-15)

Built on top of live SQL queries, Realtime's reactive client primitives bind each live query directly to application state—end-to-end and type-safe—on standard Lakebase Postgres. Components declare the data they need, and the runtime keeps that state synchronized automatically without manual fetch-and-refresh boilerplate.

### Client Primitives

| Primitive | Package / Integration | Behavior |
| - | - | - |
| **Type-safe live queries** | `@neon/realtime-react` (`useLiveQuery`) | Binds a `SealedLiveQuery<T>` to React component state, preserving the row type from the backend query. Re-renders whenever a write changes the query's result set. Supports `initialData` hydration from SSR. |
| **TanStack DB collections** | TanStack DB integration | Syncs a live SQL query into a [TanStack DB](https://tanstack.com/db/latest/docs/overview) collection for advanced client-side data management. |
| **Optimistic mutations** | Realtime client SDK | Applies writes locally first for instant UI feedback; the server-synced result replaces the optimistic state once the write lands in Postgres. |

### Binding a Live Query in React

In React applications, `useLiveQuery` subscribes a component to a `SealedLiveQuery<T>` and optionally seeds the initial render with `initialData` loaded during server-side rendering (SSR):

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

Whenever a database write alters the result set of the sealed query, the component re-renders with the updated `data`.

## Further Reference

> Source: [Live SQL queries](https://neon.com/docs/introduction/live-sql-queries) (updated 2026-10-15) · [Reactivity](https://neon.com/docs/introduction/reactivity) (updated 2026-10-15)

- [Realtime overview](https://neon.com/docs/realtime/overview) & [Quickstart](https://neon.com/docs/realtime/quickstart)
- [Defining queries](https://neon.com/docs/realtime/guides/queries) & [Subscribing to queries](https://neon.com/docs/realtime/guides/subscribing)
- [Live SQL API](https://neon.com/docs/realtime/reference/api) & [TypeScript SDK](https://neon.com/docs/realtime/sdks/typescript)
- [Client-side reactivity](https://neon.com/docs/realtime/guides/reactivity) & [Optimistic mutations](https://neon.com/docs/realtime/guides/mutations)
- [Next.js example](https://neon.com/docs/realtime/examples/nextjs) & [TanStack example](https://neon.com/docs/realtime/examples/tanstack)
