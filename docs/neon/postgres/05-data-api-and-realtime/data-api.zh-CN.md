---
title: "Neon Data API"
category: "Data API & Realtime"
lang: zh-CN
canonical: "./data-api.md"
fetched_at: "2026-12-06"
sources:
  - title: "Neon Data API"
    url: "https://neon.com/docs/data-api/overview"
    last_updated: "2026-11-12"
  - title: "Getting started with Neon Data API"
    url: "https://neon.com/docs/data-api/get-started"
    last_updated: "2026-11-11"
  - title: "Access control & security"
    url: "https://neon.com/docs/data-api/access-control"
    last_updated: "2026-11-28"
  - title: "Secure your app with RLS"
    url: "https://neon.com/docs/guides/rls-tutorial"
    last_updated: "2026-11-10"
  - title: "Custom authentication providers"
    url: "https://neon.com/docs/data-api/custom-authentication-providers"
    last_updated: "2026-10-30"
  - title: "Data API Advisors"
    url: "https://neon.com/docs/data-api/database-advisor"
    last_updated: "2026-11-11"
  - title: "Managed Better Auth and Data API SDK"
    url: "https://neon.com/docs/reference/javascript-sdk"
    last_updated: "2026-12-01"
  - title: "SQL to PostgREST Converter"
    url: "https://neon.com/docs/data-api/sql-to-rest"
    last_updated: "2026-06-05"
  - title: "Generate TypeScript types from your database schema"
    url: "https://neon.com/docs/data-api/generate-types"
    last_updated: "2026-10-30"
  - title: "Neon Data API tutorial"
    url: "https://neon.com/docs/data-api/demo"
    last_updated: "2026-10-13"
  - title: "Manage Data API"
    url: "https://neon.com/docs/data-api/manage"
    last_updated: "2026-11-24"
  - title: "Data API troubleshooting"
    url: "https://neon.com/docs/data-api/troubleshooting"
    last_updated: "2026-11-09"
---

# Neon Data API

> 语言：[English](./data-api.md) | **简体中文**

Neon Data API 是面向 Neon Postgres 的全托管、[PostgREST](https://postgrest.org/en/stable/) 兼容 HTTP REST 接口。它允许浏览器、Cloudflare Workers、Vercel Edge 与 Serverless 函数通过无状态 HTTP 直接查询 Postgres，无需持久 TCP 连接，也避免了连接池耗尽问题。

## 架构与限制

> 来源：[Neon Data API](https://neon.com/docs/data-api/overview)（更新于 2026-11-12） · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started)（更新于 2026-11-11）

- **PostgREST 兼容性**：将 Postgres 表、视图与函数暴露为标准 REST 端点，可使用任意 HTTP 客户端（`cURL`、Postman）或官方客户端 SDK（`@neon/neon-js`、`@neon/postgrest-js`）访问。
- **无连接扩展能力**：以短生命周期的无状态 HTTP 请求替代持久 TCP 连接，可在不耗尽连接池的前提下扩展至数千并发用户。
- **无独立权限层**：Data API 仅作为网关运行。所有请求均完全依赖 PostgreSQL 的 `GRANT` 权限与 Row-Level Security（RLS）策略授权，并通过 `pg_session_jwt` 扩展完成 JWT 校验。
- **CI/CD 分支集成**：[Neon Create Branch GitHub Action](https://github.com/marketplace/actions/neon-create-branch-github-action) 可自动获取各分支独立的 Data API URL，用于隔离的开发、测试与预览环境。

### 端点 URL 结构

| 端点类型 | 示例格式 | 说明 |
| - | - | - |
| **Data API URL** | `https://ep-example.apirest.us-east-1.aws.neon.tech/neondb/rest/v1` | 可在 Console 或通过 `neon data-api get` 获取。 |
| **Managed Better Auth URL** | `https://ep-example.neonauth.us-east-1.aws.neon.tech/neondb/auth` | 在末尾追加 `/reference` 可访问交互式 OpenAPI 调试界面（`.../auth/reference`）。 |
| **Single Neon Database URL** | `https://ep-example.c-2.us-east-1.aws.neon.tech/neondb` | 传入 `@neon/neon-js` 的 `createClient()`（不含凭证或查询参数）。由 Data API URL 去掉 `.apirest` 与 `/rest/v1`，或由 Auth URL 去掉 `.neonauth` 与 `/auth` 得到；cell 标签（如有）、region 与数据库路径保持不变。 |

### 作用域与限制

- **分支与单库作用域**：按**分支（branch）**级别针对**单个数据库**启用；每个分支拥有独立的 Data API 配置。
- **PostgreSQL 版本**：尚**不支持** Postgres 19（依赖 `pg_session_jwt` 扩展），请使用 Postgres 18 或更早版本。
- **网络控制**：尚**不支持**已启用 [IP Allow](https://neon.com/docs/introduction/ip-allow#ip-allow-and-other-neon-services) 或 [Private Networking](https://neon.com/docs/guides/neon-private-networking#private-networking-and-other-neon-services) 的项目，且这些控制不会限制 Data API 请求。
- **合规性**：尚未纳入 Neon 的 [HIPAA 合规](https://neon.com/docs/security/hipaa)范围；请勿在启用 HIPAA 的项目中通过 Data API 处理受保护健康信息（PHI）。

## 访问控制、角色与行级安全（RLS）

> 来源：[Access control & security](https://neon.com/docs/data-api/access-control)（更新于 2026-11-28） · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started)（更新于 2026-11-11） · [Secure your app with RLS](https://neon.com/docs/guides/rls-tutorial)（更新于 2026-11-10）

Data API 的安全模型由两层 PostgreSQL 机制构成：

1. **第 1 层 — 角色表级权限（`GRANT`）**：决定角色可以访问哪些 schema、表与序列。
2. **第 2 层 — 行级安全（RLS）**：决定用户具体可以读取或修改哪些行。

### API 角色与 `SET ROLE` 语义

每次收到请求时，Data API 以 `authenticator` 角色连接数据库，读取 JWT 中的 `role` claim（由 `jwt_role_claim_key` 指定，默认为 `.role`），并执行 `SET ROLE` 切换至对应 PostgreSQL 角色。仅凭有效的 JWT 签名并**不会**授予 `authenticated` 角色——token 必须显式包含 `"role": "authenticated"`。

| 角色 | 触发条件 | 默认权限与用法 |
| - | - | - |
| `authenticated` | JWT 包含 `"role": "authenticated"`（Managed Better Auth 会自动签发；自定义提供商需手动配置）。 | Console 默认 `GRANT` 的目标角色（作用于 `public` schema）。`sub` claim 标识用户身份，角色权限决定可访问的表。 |
| `anonymous` | Token 不含 `role` claim（或未登录访客访问）。 | **默认无任何权限。** 可显式 `GRANT SELECT` 以暴露公开只读数据。使用 Managed Better Auth 时，在 `createClient()` 中设置 `allowAnonymous: true` 会自动调用 `GET /token/anonymous` 获取并缓存短期匿名 JWT。 |
| 自定义角色（如 `admin`） | JWT `role` claim 指定任意其他 Postgres 角色。 | 角色必须存在于 Postgres 中、已授予 `authenticator`，并具备所需的表级权限。 |

**创建并接入自定义角色：**

```sql
CREATE ROLE admin NOLOGIN;
GRANT admin TO authenticator;
GRANT USAGE ON SCHEMA public TO admin;
GRANT SELECT ON your_table_name TO admin;
```

自定义角色配置缺失时的典型错误：
- 角色不存在：`22023 role "admin" does not exist`
- 未授予 `authenticator`：`42501 permission denied to set role "admin"`
- 缺少表级授权：`42501 permission denied for table ...`

### 第 1 层：表与序列授权

在 Console 启用时勾选 **Grant public schema access**（或在 REST API 启用请求中传入 `"add_default_grants": true`），会自动为 `authenticated` 执行以下 SQL：

```sql
-- Schema usage
GRANT USAGE ON SCHEMA public TO authenticated;

-- Existing tables
GRANT SELECT, UPDATE, INSERT, DELETE ON ALL TABLES IN SCHEMA public TO authenticated;

-- Future tables
ALTER DEFAULT PRIVILEGES IN SCHEMA public
  GRANT SELECT, UPDATE, INSERT, DELETE ON TABLES TO authenticated;

-- Sequences (required for identity/serial columns)
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO authenticated;
```

如果跳过了默认授权、新增了自定义角色或暴露了 `public` 以外的 schema，需调整 schema 与角色名后手动执行上述语句。

### 第 2 层：RLS 状态、身份函数与策略模式

| RLS 状态 | 行为 |
| - | - |
| **RLS 已禁用** | 无任何行级过滤——所有拥有表权限的已认证用户均可看到全部行。 |
| **RLS 已启用、无策略** | 默认拒绝——所有访问均被拦截（返回 0 行）。 |
| **RLS 已启用 + 已配置策略** | 按策略表达式过滤行（通常借助 `auth.user_id()` 或 `auth.uid()`）。 |

**身份辅助函数：**
- `auth.user_id()`：以 `text` 类型提取 JWT 的 `sub` claim。
- `auth.uid()`：将 JWT 的 `sub` claim 解析为 `uuid`（无效时返回 `NULL`）。
- `authUid(col)`（`drizzle-orm/neon` 辅助函数）：等价于 `sql\`(select auth.user_id() = <col>)\``。

> **安全陷阱**：当 token 不含 `sub` claim（例如匿名请求）时，`auth.user_id()` 返回 `NULL`。切勿编写 `USING (auth.user_id() IS NULL OR auth.user_id() = user_id)`，否则会向未认证调用方泄露全表数据。直接相等比较（`auth.user_id() = user_id`）在 `NULL` 时结果为 `NULL`（视为假），不会暴露任何行。

**SQL 模式（默认归属列 + RLS）：**

```sql
CREATE TABLE posts (
  id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  user_id text DEFAULT (auth.user_id()) NOT NULL,
  content text NOT NULL,
  is_published boolean DEFAULT false,
  "created_at" timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE posts ENABLE ROW LEVEL SECURITY;

CREATE POLICY read_published_posts ON posts
  FOR SELECT TO authenticated
  USING (is_published = true);

CREATE POLICY manage_own_posts ON posts
  FOR ALL TO authenticated
  USING ((SELECT auth.user_id()) = user_id)
  WITH CHECK ((SELECT auth.user_id()) = user_id);
```

**Drizzle ORM 模式（`crudPolicy` 与 `pgPolicy`）：**

Drizzle 的 `crudPolicy` 可将同一角色的 `SELECT`、`INSERT`、`UPDATE`、`DELETE` 策略合并声明；`pgPolicy` 适用于按操作细分的规则或跨表校验（例如子表通过父表校验归属，或共享只读访问）：

```typescript
import { sql } from 'drizzle-orm';
import { crudPolicy, authenticatedRole, authUid } from 'drizzle-orm/neon';
import { boolean, pgPolicy, pgTable, text, timestamp, uuid } from 'drizzle-orm/pg-core';

export const notes = pgTable(
  'notes',
  {
    id: uuid('id').defaultRandom().primaryKey(),
    ownerId: text('owner_id').notNull().default(sql`auth.user_id()`),
    title: text('title').notNull().default('untitled note'),
    shared: boolean('shared').default(false),
    createdAt: timestamp('created_at', { withTimezone: true }).defaultNow(),
  },
  (table) => [
    crudPolicy({
      role: authenticatedRole,
      read: authUid(table.ownerId),
      modify: authUid(table.ownerId),
    }),
    pgPolicy('shared_policy', {
      for: 'select',
      to: authenticatedRole,
      using: sql`${table.shared} = true`,
    }),
  ]
).enableRLS();

// Child table enforcing ownership and shared visibility via parent subquery
export const paragraphs = pgTable(
  'paragraphs',
  {
    id: uuid('id').defaultRandom().primaryKey(),
    noteId: uuid('note_id').references(() => notes.id),
    content: text('content').notNull(),
  },
  (table) => [
    crudPolicy({
      role: authenticatedRole,
      read: sql`(select notes.owner_id = auth.user_id() from notes where notes.id = ${table.noteId})`,
      modify: sql`(select notes.owner_id = auth.user_id() from notes where notes.id = ${table.noteId})`,
    }),
    pgPolicy('shared_policy', {
      for: 'select',
      to: authenticatedRole,
      using: sql`(select notes.shared from notes where notes.id = ${table.noteId})`,
    }),
  ]
).enableRLS();
```

**纵深防御与验证：**
- 建议在应用查询中保留显式过滤条件（如 `.eq('owner_id', session.data.user.id)`），以帮助 Postgres 生成更优查询计划并命中索引；即使应用层遗漏过滤，RLS 仍会在数据库层兜底防止越权。
- 可在 Postgres 中执行 `SELECT policyname, cmd, qual, with_check FROM pg_policies WHERE tablename = 'notes';` 检查已生效的策略。

## 认证与自定义提供商（JWKS）

> 来源：[Custom authentication providers](https://neon.com/docs/data-api/custom-authentication-providers)（更新于 2026-10-30） · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started)（更新于 2026-11-11）

Data API 支持默认集成的 **Managed Better Auth**，也支持任意提供 **JWKS（JSON Web Key Set）** URL 并签发 JWT 的外部身份提供商。

### JWT 验证流程与必需 Claims

1. 客户端向认证提供商完成登录并获取 JWT。
2. 客户端在 Data API 请求头中携带 `Authorization: Bearer <token>`。
3. Data API 从配置的 JWKS URL 拉取公钥，校验签名（若配置了 JWT Audience，则同时校验 `aud` claim）。
4. Data API 读取 `role` claim 执行 `SET ROLE`，并通过 `pg_session_jwt` 将 `sub` 暴露给 RLS（`auth.user_id()` / `auth.uid()`）。

- **`role` claim**：以 `authenticated`（或自定义角色）执行查询所必需。若缺失则会回退到 `anonymous`，在 `anonymous` 无表权限时触发 `42501 permission denied for table ...`。
- **`sub` claim**：用户级 RLS 策略所必需。
- **`aud` claim（JWT Audience）**：多数提供商为可选，但 **Firebase/GCP**（填 Firebase Project ID）与 **Google Identity**（填 OAuth 2.0 Client ID）**必须配置**；**Azure AD** 与 **Keycloak** 视具体配置可能需要。

### 支持的自定义提供商与 JWKS URL 格式

| 提供商 | JWKS URL 格式 | 说明 |
| - | - | - |
| **Auth0** | `https://{YOUR_AUTH0_DOMAIN}/.well-known/jwks.json` | 在 Auth0 应用 Settings 中获取 Domain。 |
| **Clerk** | `https://{YOUR_CLERK_DOMAIN}/.well-known/jwks.json` | 可在 **Configure > JWT Templates** 中使用 Neon 专用模板。 |
| **AWS Cognito** | `https://cognito-idp.{REGION}.amazonaws.com/{USER_POOL_ID}/.well-known/jwks.json` | 对应 User Pool 中的 **Token signing key URL**。 |
| **Azure AD** | `https://login.microsoftonline.com/{TENANT_ID}/discovery/v2.0/keys` | 视配置可能需要 JWT Audience。 |
| **Descope** | `https://api.descope.com/{PROJECT_ID}/.well-known/jwks.json` | 在 Project Settings 中获取 Project ID。 |
| **Firebase / GCP** | `https://www.googleapis.com/service_accounts/v1/jwk/securetoken@system.gserviceaccount.com` | **必须配置 JWT Audience**（Firebase Project ID）。 |
| **Google Identity** | `https://www.googleapis.com/oauth2/v3/certs` | **必须配置 JWT Audience**（OAuth 2.0 Client ID）。 |
| **Keycloak** | `https://{DOMAIN}/auth/realms/{REALM}/protocol/openid-connect/certs` | 仅配置**单一签名算法**（`RS256` 或 `ES256`）；视配置可能需要 JWT Audience。 |
| **PropelAuth** | `https://{YOUR_PROPEL_AUTH_URL}/.well-known/jwks.json` | 在 Backend Integration 设置中获取 Auth URL。 |
| **Stack Auth** | `https://api.stack-auth.com/api/v1/projects/{PROJECT_ID}/.well-known/jwks.json` | — |
| **Stytch** | `https://test.stytch.com/v1/sessions/jwks/{PROJECT_ID}` | 生产环境将域名替换为 `live.stytch.com`。 |
| **SuperTokens** | `{CORE_CONNECTION_URI}/.well-known/jwks.json` | 在 Core Management 中获取 Core connection URI。 |
| **WorkOS** | `https://api.workos.com/sso/jwks/{CLIENT_ID}` | 在 Overview 页面获取 Client ID。 |

### 使用 Managed Better Auth 调试测试

无需搭建前端应用，即可通过 `<AUTH_URL>/reference` 交互式 OpenAPI 界面或 `cURL` 获取测试用 JWT：

```bash
# 1. Sign up (or use /sign-in/email without name/callbackURL) and save session cookie
curl -X POST 'https://ep-example-auth.neonauth.us-east-1.aws.neon.tech/neondb/auth/sign-up/email' \
  -c cookies.txt \
  -H 'Content-Type: application/json' \
  -H 'Origin: http://localhost:3000' \
  -d '{"email":"test@example.com","password":"your-password","name":"Test User","callbackURL":"http://localhost:3000"}'

# 2. Retrieve JWT from the Set-Auth-Jwt response header
curl 'https://ep-example-auth.neonauth.us-east-1.aws.neon.tech/neondb/auth/get-session' \
  -b cookies.txt \
  -H 'Origin: http://localhost:3000' \
  -D - -o /dev/null

# 3. Query Data API with Bearer token (JWTs expire after ~15 minutes)
curl 'https://ep-example.apirest.us-east-1.aws.neon.tech/neondb/rest/v1/posts?select=*' \
  -H 'Authorization: Bearer YOUR_JWT_TOKEN'
```

## 客户端 SDK、查询模式与开发工具

### JavaScript / TypeScript SDK（`@neon/neon-js` 与 `@neon/postgrest-js`）

> 来源：[Managed Better Auth and Data API SDK](https://neon.com/docs/reference/javascript-sdk)（更新于 2026-12-01） · [Neon Data API tutorial](https://neon.com/docs/data-api/demo)（更新于 2026-10-13）

Neon 提供三个 TypeScript 包：
- **`@neon/neon-js`**：集成 Managed Better Auth 与 Data API 的统一客户端，自动注入 JWT。
- **`@neon/postgrest-js`**：独立 PostgREST Data API 客户端，配合 `fetchWithToken` 适配任意自定义 JWT 提供商。
- **`@neon/auth`**：仅包含 Managed Better Auth 的独立客户端。

**初始化方式：**

```typescript
// 1. Full client with Managed Better Auth (derives Auth + Data API URLs)
import { createClient } from '@neon/neon-js';
import type { Database } from './types/database.types';

const client = createClient<Database>(import.meta.env.VITE_NEON_DATABASE_URL);

// 2. Object form (custom endpoints / local dev)
const customClient = createClient({
  auth: { url: import.meta.env.VITE_NEON_AUTH_URL },
  dataApi: { url: import.meta.env.VITE_NEON_DATA_API_URL },
});

// 3. Auth-only client
import { createAuthClient } from '@neon/neon-js/auth';
const auth = createAuthClient(import.meta.env.VITE_NEON_AUTH_URL);

// 4. Standalone Data API client with custom JWT provider (Auth0, Clerk, Firebase, etc.)
import { fetchWithToken, NeonPostgrestClient } from '@neon/postgrest-js';

const pgClient = new NeonPostgrestClient({
  dataApiUrl: import.meta.env.VITE_NEON_DATA_API_URL,
  options: {
    global: { fetch: fetchWithToken(async () => getTokenFromAuthSystem()) },
  },
});
```

**认证适配器与错误处理：**

| 适配器 | 导入 / 用法 | 认证返回 / 错误模型 | 登录 / 注册方法 |
| - | - | - | - |
| `BetterAuthVanillaAdapter`（默认） | `createClient()` 默认启用 | 成功返回 `{ data }`；失败抛出异常（使用 `isAuthError(err)` 与标准化 `err.code` 如 `invalid_credentials` 窄化判断）。 | `auth.signIn.email()` / `auth.signUp.email()` |
| `BetterAuthReactAdapter` | `@neon/neon-js/auth/react/adapters` | 同样采用抛出异常模型；额外提供 `useSession()` 等 React hooks。 | `auth.signIn.email()` / `auth.signUp.email()` |
| `SupabaseAuthAdapter` | `@neon/neon-js/supabase` 的 `createClient` | 返回 `{ data, error }`（兼容 Supabase 风格）。 | `auth.signInWithPassword()` / `auth.signUp()` |

无论使用哪种适配器，数据库查询方法（`client.from()`、`.rpc()` 等）始终返回 `{ data, error }`。

**Managed Better Auth SDK 方法（`BetterAuthVanillaAdapter`）：**

| 分类 | 方法 | 关键参数 |
| - | - | - |
| 账户与会话 | `auth.signUp.email()` | `email`*、`name`*、`password`*、`image`、`callbackURL` |
| | `auth.signIn.email()` | `email`*、`password`*、`rememberMe`、`callbackURL` |
| | `auth.signIn.social()` | `provider`*、`callbackURL`、`newUserCallbackURL`、`errorCallbackURL`、`disableRedirect`、`idToken`、`scopes`、`requestSignUp`、`loginHint`、`additionalData` |
| | `auth.signOut()` | 清除本地会话缓存并跨浏览器标签页同步退出 |
| | `auth.getSession()` | 返回缓存会话，自动刷新过期 token；无活动会话时返回 `null` |
| | `auth.updateUser()` | `name`、`image`（修改密码需走密码重置流程） |
| 邮箱 OTP | `auth.emailOtp.sendVerificationOtp()` | `email`*、`type`*（`"email-verification" \| "sign-in" \| "forget-password"`） |
| | `auth.signIn.emailOtp()` | `email`*、`otp`* |
| | `auth.emailOtp.verifyEmail()` | `email`*、`otp`* |
| | `auth.emailOtp.checkVerificationOtp()` | `email`*、`type`*、`otp`* |
| 验证与重置 | `auth.sendVerificationEmail()` | `email`*、`callbackURL` |
| | `auth.verifyEmail()` | `query`*（`{ token, callbackURL }`） |
| | `auth.requestPasswordReset()` | `email`*、`redirectTo` |

*\* 表示必填参数。*

**数据库查询方法、过滤器与修饰器：**

| 分组 | 方法 | 示例 |
| - | - | - |
| **CRUD 与 RPC** | `.from(t).select(cols)` | `client.from('todos').select('*, owner:users(*)')` |
| | `.from(t).insert(rows)` | `client.from('notes').insert({ title }).select('id, paragraphs(*)').single()` |
| | `.from(t).update(vals)` | `client.from('todos').update({ completed: true }).eq('id', 1).select()` |
| | `.from(t).delete(opts)` | `client.from('todos').delete({ count: 'exact' }).eq('id', 1)` |
| | `.rpc(fn, params)` | `client.rpc('get_user_stats', { user_id: 123, start_date: '2024-01-01' })` |
| **过滤器** | `.eq()` / `.neq()` | `.eq('completed', true)` / `.neq('status', 'archived')` |
| | `.gt()` / `.lt()` / `.gte()` / `.lte()` | `.gte('priority', 5).lte('priority', 10)` |
| | `.like()` / `.ilike()` | `.like('title', '%groceries%')` / `.ilike('title', '%groceries%')` |
| | `.is()` / `.not()` | `.is('deleted_at', null)` / `.not('completed_at', 'is', null)` |
| | `.in()` / `.contains()` | `.in('status', ['pending', 'in-progress'])` / `.contains('tags', ['urgent'])` |
| **修饰器** | `.order()` / `.limit()` / `.single()` | `.order('created_at', { ascending: false }).limit(10)` |

**关联查询与外键模式：**
- 在 `.insert()` 后链式调用 `.select('..., child_table(...)').single()`，可在单次请求内完成写入并返回包含关联子表数据的记录。
- 若父表记录存在子表外键引用，默认删除会受外键约束阻断，需在子表外键上配置 `ON DELETE CASCADE`。

**直接 HTTP 请求（PostgREST 语法）：**

```bash
# SELECT with filter and sort
curl -X GET 'https://your-data-api-endpoint/rest/v1/posts?is_published=eq.true&order=created_at.desc' \
  -H 'Authorization: Bearer YOUR_JWT_TOKEN' \
  -H 'Content-Type: application/json'

# INSERT
curl -X POST 'https://your-data-api-endpoint/rest/v1/posts' \
  -H 'Authorization: Bearer YOUR_JWT_TOKEN' \
  -H 'Content-Type: application/json' \
  -d '{"content": "Hello world"}'
```

### TypeScript 类型生成

> 来源：[Generate TypeScript types from your database schema](https://neon.com/docs/data-api/generate-types)（更新于 2026-10-30）

通过 **Direct Connection String** 内省 Postgres schema，生成 `Database`、`Tables`、`TablesInsert` 与 `TablesUpdate` 类型定义。由于 `@neon/neon-js` 暂未内置生成器，需通过旧包名 `@neondatabase/neon-js` 执行（生成的文件同时兼容 `@neon/neon-js` 与 `@neon/postgrest-js`）：

```bash
npx @neondatabase/neon-js gen-types \
  --db-url "postgresql://user:pass@ep-id.region.neon.tech/neondb" \
  --output src/types/database.ts
```

| 标志 | 别名 | 说明 | 默认值 |
| - | - | - | - |
| `--db-url` | — | PostgreSQL 直连字符串（必填）。 | — |
| `--output` | `-o` | 生成文件的保存路径。 | `database.types.ts` |
| `--schema` | `-s` | 待内省的 schema（可重复指定，如 `-s public -s auth`）。 | `public` |
| `--postgrest-v9-compat` | — | 禁用一对一关系检测。 | `false` |
| `--query-timeout` | — | Schema 内省查询超时（如 `30s`、`1m`）。 | `15s` |

将 `Database` 作为泛型参数传入 `createClient<Database>(url)` 或 `new NeonPostgrestClient<Database>({ dataApiUrl })` 即可获得表/列自动补全与返回值类型推断；辅助类型 `Tables<'notes'>`、`TablesInsert<'notes'>`、`TablesUpdate<'notes'>` 可用于组件 props 与函数签名。建议在 `package.json` 中配置脚本（`"generate-types": "npx @neondatabase/neon-js gen-types --db-url \"$DATABASE_URL\" --output src/types/database.ts"`）以便在 schema 变更后同步更新。

### SQL 到 PostgREST 转换器

> 来源：[SQL to PostgREST Converter](https://neon.com/docs/data-api/sql-to-rest)（更新于 2026-06-05）

Neon 提供交互式 [SQL to PostgREST Converter](https://neon.com/docs/data-api/sql-to-rest)，可实时将常见 SQL `SELECT` 语句（包含过滤、排序、分页、关联与聚合）转换为等价的 PostgREST URL 参数与 REST API 调用。

## Data API Advisors

> 来源：[Data API Advisors](https://neon.com/docs/data-api/database-advisor)（更新于 2026-11-11）

Data API Advisors 用于扫描经 Data API 暴露的 schema 与配置中的安全及性能隐患（基于 Supabase 的 Apache 2.0 开源数据库 lint 规则）。

- **前提条件**：目标 compute 必须处于活跃状态（未挂起），且该分支已启用 Data API。
- **Console**：进入 **Monitoring > Data API Advisors** 查看分类问题（支持点击 **Ask Assistant** 获取针对当前 schema 的 SQL 修复建议）。
- **REST API**：调用 `GET /projects/{project_id}/advisors`，支持以下可选查询参数：
  - `branch_id`（默认为主分支）
  - `database_name`（分支存在多个数据库时必填）
  - `category`（`SECURITY` 或 `PERFORMANCE`）
  - `min_severity`（`INFO`、`WARN` 或 `ERROR`）

### 安全检查项

| 检查项 | 严重级别 | 触发条件与修复建议 |
| - | - | - |
| `rls_disabled_in_public` | ERROR | 暴露的表未启用 RLS。执行 `ALTER TABLE <schema>.<table> ENABLE ROW LEVEL SECURITY;`，或将其所在 schema 移出暴露列表。 |
| `policy_exists_rls_disabled` | ERROR | 表上已定义 RLS 策略但未启用 RLS。在表上启用 RLS。 |
| `sensitive_columns_exposed` | ERROR | 暴露且未启用 RLS 的表包含精确匹配的敏感列名（不区分大小写，`-` 视为 `_`，如 `password`、`api_key`、`jwt`、`ssn`、`credit_card`、`health_record`、`ssh_key`）。启用 RLS、拆分敏感列或取消暴露该 schema。 |
| `security_definer_view` | ERROR | 视图默认使用 `SECURITY DEFINER`，绕过调用方 RLS（仅 PG 15+ 检测）。改为 `WITH (security_invoker=on)` 重建视图。 |
| `neon_auth_users_exposed` | ERROR | 视图或物化视图暴露了 `neon_auth.user`（`neon_auth` 表不可添加触发器或启用 RLS）。创建引用 `neon_auth.user ON DELETE CASCADE` 的 `public.profiles` 表（在注册时写入或通过 `user.created` webhook 异步同步）并启用 RLS，或仅从服务端直接查询 `neon_auth.user`。 |
| `rls_references_neon_auth_metadata` | ERROR | RLS 策略引用了用户可自行修改的 `neon_auth.user.role` 或 `neon_auth.organization.metadata`。改用不可变标识（如 `id`）进行鉴权。 |
| `fk_to_neon_auth_unique_constraint` | ERROR | 外键引用了 `neon_auth` 中的唯一约束而非主键。删除并重建为引用 `neon_auth.user(id)` 的外键。 |
| `rls_policy_always_true` | WARN | 写操作（`INSERT`/`UPDATE`/`DELETE`）策略包含 `USING (true)` 或 `WITH CHECK (true)`（纯 `SELECT` 的 `USING (true)` 除外）。替换为实际用户校验，或使用 `AS RESTRICTIVE` 策略限制写权限。 |
| `function_search_path_mutable` | WARN | 函数未显式固定 `search_path`。在函数定义中设置 `SET search_path = ''` 并对所有对象使用 schema 全限定名。 |
| `extension_in_public` | WARN | 安装在 `public` schema 的扩展会将内部对象暴露到 API。执行 `ALTER EXTENSION <ext> SET SCHEMA <non_exposed_schema>;` 迁移。 |
| `extension_versions_outdated` | WARN | 扩展未使用推荐默认版本。查询 `pg_catalog.pg_available_extensions` 并执行 `ALTER EXTENSION <ext> UPDATE;`（先在开发分支验证）。 |
| `materialized_view_in_api` | WARN | 物化视图不支持 RLS。执行 `REVOKE SELECT ON <schema>.<mv> FROM public, anonymous, authenticated;`。 |
| `foreign_table_in_api` | WARN | 外部表不支持 RLS。撤销 API 角色的 `SELECT` 权限，或迁移至私有 schema 后通过带 `SET search_path = ''` 的 RPC 函数暴露受控访问。 |
| `unsupported_reg_types` | WARN | 使用 `regcollation`、`regconfig`、`regdictionary`、`regnamespace`、`regoper`、`regoperator`、`regproc`、`regprocedure` 的列会阻断 `pg_upgrade`。改用 `text` 列存储对象名。 |
| `rls_enabled_no_policy` | INFO | 已启用 RLS 但未创建任何策略（所有 API 访问均被阻断）。补充访问策略，或显式创建 `USING (false)` 拒绝策略。 |

### 性能检查项

| 检查项 | 严重级别 | 触发条件与修复建议 |
| - | - | - |
| `auth_rls_initplan` | WARN | RLS 策略中直接调用 `auth.uid()`、`auth.role()`、`auth.jwt()`、`auth.email()` 或 `current_setting()` 会逐行重复求值。用标量子查询包裹使其每条查询仅求值一次：`(SELECT auth.uid()) = user_id`。 |
| `multiple_permissive_policies` | WARN | 同一表、同一角色、同一操作存在多条 permissive 策略，每行需按 `OR` 逐一评估。在保持可读性的前提下合并为单条策略。 |
| `duplicate_index` | WARN | 同一表存在完全相同的重复索引，增加写入开销。删除冗余索引。 |
| `unindexed_foreign_keys` | INFO | 外键列缺少覆盖索引会导致关联查询变慢。添加 B-tree 索引（`CREATE INDEX ON <table>(<fk_col>);`）。 |
| `unused_index` | INFO | `pg_stat_user_indexes` 中扫描次数为 0 的非唯一、非主键索引。**注意**：统计信息在 compute 重启/挂起恢复/故障转移后会清零，请待积累代表性流量后再决定是否删除。 |
| `no_primary_key` | INFO | 表缺少主键。添加单列或复合主键（推荐使用 `int`、`bigint` 或 `uuid`）。 |
| `table_bloat` | INFO | 死元组导致表膨胀。先尝试无锁 `VACUUM`；空间回收不足时可使用 `VACUUM FULL`（会锁表）或在线方案 `pg_repack`，并用 `pg_table_size()` 核对前后大小。 |

## 生命周期管理与配置

> 来源：[Manage Data API](https://neon.com/docs/data-api/manage)（更新于 2026-11-24） · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started)（更新于 2026-11-11）

可通过 Neon Console（**Postgres database > Data API**）、**Neon CLI**（`neon` v2.22.2+）、**Neon REST API**、声明式 `neon.ts`（`neon config add data-api`）或 **Neon MCP Server**（`provision_neon_data_api`）启用并管理 Data API。

### 认证提供商管理

同一时间仅允许配置**一个**认证提供商。切换提供商时需先移除现有提供商，再添加新提供商。

- **Console**：**Settings** 标签页 -> **Authentication**（**Add provider** / 通过下拉菜单移除）。
- **REST API**：
  - 添加：`POST /projects/{project_id}/jwks`，请求体 `{ "jwks_url", "provider_name", "branch_id", "jwt_audience"? }`
  - 查询：`GET /projects/{project_id}/jwks`
  - 删除：`DELETE /projects/{project_id}/jwks/{jwks_id}`

> **警告**：移除认证提供商后，由该提供商签发的所有 token 会立即失效，请求将返回 `401 Unauthorized`。

### 高级设置参考

| Console 设置项 | API 字段 | 默认值 | 行为说明 |
| - | - | - | - |
| **Exposed schemas** | `db_schemas` | `["public"]` | 作为 REST 端点暴露的 PostgreSQL schema 列表。角色仍需具备 schema `USAGE` 与表 `GRANT` 权限。 |
| **Extra search path schemas** | `db_extra_search_path` | 空 | 追加到每次请求的 Postgres `search_path`（如扩展所在 schema），但不直接暴露为 REST 端点。 |
| **Anonymous role** | `db_anon_role` | `"anonymous"` | 未认证请求或不含 `role` claim 的 token 所使用的数据库角色。 |
| **Maximum rows per request** | `db_max_rows` | 空 | 单次响应返回行数的硬上限，防止大查询拖慢性能或产生意外流量费用。 |
| **JWT role claim key** | `jwt_role_claim_key` | `".role"` | JWT 中存放数据库角色名的路径。通过 REST API `PATCH` 更新配置时为**必填字段**。 |
| **JWT cache max lifetime** | `jwt_cache_max_lifetime` | 空 | 已验证 JWT 的最大缓存时长（秒），用于减少 JWKS 端点拉取频次。 |
| **CORS allowed origins** | — | 空（`*`） | 浏览器跨域允许来源；生产环境应限制为具体域名（如 `https://myapp.com`）。 |
| **OpenAPI specification** | — | 禁用 | 启用后在 `/rest/v1/openapi.json` 提供自动生成的 OpenAPI 3 规范（**需携带有效 Bearer JWT**）。 |
| **Server timing headers** | — | 禁用 | 在响应中输出 `Server-Timing` 头，展示数据库执行耗时与内部处理耗时。 |
| *（API 响应字段）* | `db_aggregates_enabled` | `true` | 控制 `settings` 对象中的 PostgREST 聚合查询支持。 |

### REST API 与 CLI 生命周期操作

REST 基础路径：`https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/data-api/{database_name}`

| 操作 | REST API | Neon CLI（`neon` v2.22.2+） | 说明 |
| - | - | - | - |
| **启用** | `POST`（返回 `201` 与 `url`） | `neon data-api create --database neondb --auth-provider neon_auth` | REST 请求体支持 `auth_provider`（`neon_auth` 或 `external`）、`jwks_url`、`add_default_grants`（默认 `false`）与 `settings`；CLI 对 `external` 配合 `--jwks-url`。 |
| **查看详情** | `GET`（返回 `200`） | `neon data-api get --database neondb` | 返回 `url`、`status`、`settings`、`available_schemas` 及提供商元数据（`auth_provider`、`provider_name`、`jwks_url`、`jwt_audience`；未记录或 compute 挂起时省略）。 |
| **更新配置** | `PATCH`（返回 `201`，`{}`） | `neon data-api update --database neondb --db-max-rows 1000` | **REST `PATCH` 会整块替换 `settings`**（不合并；省略字段重置为默认值；`jwt_role_claim_key` 必填）。**CLI 默认合并更新**，传入 `--replace` 才会全量覆写。 |
| **刷新 Schema 缓存** | `PATCH` 传 `{}` | `neon data-api refresh-schema --database neondb` | 执行 DDL 变更（建表、增删列、改类型）后必须执行；也可在 Console 点击 **Refresh schema cache**。 |
| **禁用** | `DELETE`（返回 `200`，`{}`） | `neon data-api delete --database neondb` | 立即中断所有活动连接并拒绝请求；重新启用时将以默认配置创建全新实例，不会恢复旧配置。 |

## 故障排查

> 来源：[Data API troubleshooting](https://neon.com/docs/data-api/troubleshooting)（更新于 2026-11-09）

| 现象 / 错误信息 | 根因 | 解决方案 |
| - | - | - |
| 在 Postgres 19 上启用时报 `unknown internal server error` | `pg_session_jwt` 扩展尚未支持 Postgres 19。 | 使用 Postgres 18 或更早版本。 |
| `Request failed: database CREATE permission is required for neon_superuser` | 数据库通过直接 SQL（`CREATE DATABASE`）创建，而非 Console 或 Neon API。 | 执行 `GRANT ALL PRIVILEGES ON DATABASE your_database_name TO neon_superuser;`；后续数据库请通过 Console 或 Neon API 创建。 |
| JWT Audience 校验失败 | Token 的 `aud` claim 与配置的 **JWT Audience** 不一致。 | 在 `jwt.io` 解码核对 `aud` 值；若提供商不签发 `aud`，请移除该配置项。 |
| 因缺少 `sub` claim 导致 RLS 失效 | 自定义 JWT 未包含 `sub` claim。 | 在认证提供商中配置将唯一用户 ID 写入 `sub` claim。 |
| `42501 permission denied for table <name>` | 角色缺少表 `GRANT` 权限，或自定义提供商 JWT 缺失 `role` claim 导致回退到 `anonymous`。 | 为 `authenticated` 授予 `SELECT, UPDATE, INSERT, DELETE`（及 `ALTER DEFAULT PRIVILEGES`）；确认 JWT 包含 `"role": "authenticated"`（或已授权的自定义角色）。 |
| 已认证用户能看到表中所有行 | 该表未启用 RLS。 | 执行 `ALTER TABLE <table> ENABLE ROW LEVEL SECURITY;`（或在 Console 点击 **Enable RLS**）并创建策略。 |
| 已启用 RLS 但查询返回 0 行 | 表上尚未创建任何 RLS 策略（默认拒绝）。 | 创建基于 `auth.user_id() = user_id` 的 `FOR SELECT` / `FOR INSERT` / `FOR ALL` 策略。 |
| `{"message":"Entry 'openapi.json' not found"}` | OpenAPI schema 功能未开启。 | 在 **Data API > Settings** 中开启 **OpenAPI schema** 开关。 |
| 访问 `/openapi.json` 报认证错误 | OpenAPI 端点与其他 Data API 路由一样需要鉴权。 | 请求头附带 `Authorization: Bearer YOUR_JWT_TOKEN`。 |
| 新建表/列找不到或未出现在 OpenAPI 中 | Data API 的 schema 缓存过期。 | 在 Console 点击 **Refresh schema cache**、执行 `neon data-api refresh-schema`，或发送空体 `{}` 的 `PATCH` 请求。 |
| `{"message":"JWT token has expired (exp=...)"}` | JWT 已过期（有效期通常约 15 分钟）。 | 重新登录或通过认证提供商 / Managed Better Auth 会话刷新机制获取新 token。 |
