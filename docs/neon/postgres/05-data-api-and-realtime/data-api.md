---
title: "Neon Data API"
category: "Data API & Realtime"
lang: en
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

> Languages: **English** | [简体中文](./data-api.zh-CN.md)

The Neon Data API is a fully managed, [PostgREST](https://postgrest.org/en/stable/)-compatible HTTP REST interface for Neon Postgres. It enables browsers, Cloudflare Workers, Vercel Edge, and serverless functions to query Postgres over stateless HTTP without persistent TCP connections or connection pool exhaustion.

## Architecture & Constraints

> Source: [Neon Data API](https://neon.com/docs/data-api/overview) (updated 2026-11-12) · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started) (updated 2026-11-11)

- **PostgREST compatibility**: Exposes Postgres tables, views, and functions as REST endpoints usable via standard HTTP clients (`cURL`, Postman) or client SDKs (`@neon/neon-js`, `@neon/postgrest-js`).
- **Connectionless scalability**: Short-lived, stateless HTTP requests replace persistent TCP connections, scaling to thousands of concurrent users without connection pool exhaustion.
- **No independent permission layer**: The Data API acts purely as a gateway. Every request is authorized exclusively by PostgreSQL `GRANT` privileges and Row-Level Security (RLS) policies, driven by JWT verification via the `pg_session_jwt` extension.
- **CI/CD branching**: The [Neon Create Branch GitHub Action](https://github.com/marketplace/actions/neon-create-branch-github-action) retrieves branch-specific Data API URLs for isolated dev/test/preview environments.

### Endpoint URL Anatomy

| Endpoint Type | Example Format | Notes |
| - | - | - |
| **Data API URL** | `https://ep-example.apirest.us-east-1.aws.neon.tech/neondb/rest/v1` | Returned by Console or `neon data-api get`. |
| **Managed Better Auth URL** | `https://ep-example.neonauth.us-east-1.aws.neon.tech/neondb/auth` | Interactive OpenAPI UI available at `.../auth/reference`. |
| **Single Neon Database URL** | `https://ep-example.c-2.us-east-1.aws.neon.tech/neondb` | Passed to `createClient()` in `@neon/neon-js` (no credentials or query params). Derived by removing `.apirest` + `/rest/v1` or `.neonauth` + `/auth` while keeping the cell label (if present), region, and database path. |

### Scope & Limitations

- **Branch & single-database scope**: Enabled at the **branch** level for a **single database**; each branch maintains its own Data API configuration.
- **PostgreSQL version**: Does **not** support Postgres 19 yet (depends on `pg_session_jwt`). Use Postgres 18 or earlier.
- **Networking controls**: Does **not** support projects with [IP Allow](https://neon.com/docs/introduction/ip-allow#ip-allow-and-other-neon-services) or [Private Networking](https://neon.com/docs/guides/neon-private-networking#private-networking-and-other-neon-services) enabled; those controls do not restrict Data API requests.
- **Compliance**: Not yet covered by Neon's [HIPAA compliance](https://neon.com/docs/security/hipaa); do not use with PHI in HIPAA-enabled projects.

## Access Control, Roles & Row-Level Security (RLS)

> Source: [Access control & security](https://neon.com/docs/data-api/access-control) (updated 2026-11-28) · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started) (updated 2026-11-11) · [Secure your app with RLS](https://neon.com/docs/guides/rls-tutorial) (updated 2026-11-10)

Data API security relies on two PostgreSQL layers:

1. **Layer 1 — Role Privileges (`GRANT`)**: Controls which schemas, tables, and sequences a role can touch.
2. **Layer 2 — Row-Level Security (RLS)**: Controls which specific rows a user can read or write.

### API Roles & `SET ROLE` Semantics

On each request, the Data API connects as the `authenticator` role, reads the JWT `role` claim (configured via `jwt_role_claim_key`, default `.role`), and runs `SET ROLE` to that PostgreSQL role. A valid JWT signature alone does **not** grant `authenticated`—the token must explicitly include `"role": "authenticated"`.

| Role | Trigger Condition | Default Privileges & Usage |
| - | - | - |
| `authenticated` | JWT carries `"role": "authenticated"` (added automatically by Managed Better Auth; must be configured on custom providers). | Target of default Console `GRANT`s on `public`. `sub` claim identifies the user; role grants define accessible tables. |
| `anonymous` | Token carries no `role` claim (or unauthenticated guest access). | **No permissions by default.** Explicitly `GRANT SELECT` to expose public read-only data. With Managed Better Auth, setting `allowAnonymous: true` in `createClient()` automatically fetches and caches a short-lived anonymous JWT from `GET /token/anonymous`. |
| Custom roles (e.g., `admin`) | JWT `role` claim names any other Postgres role. | Must exist in Postgres, be granted to `authenticator`, and hold table privileges. |

**Creating and wiring a custom role:**

```sql
CREATE ROLE admin NOLOGIN;
GRANT admin TO authenticator;
GRANT USAGE ON SCHEMA public TO admin;
GRANT SELECT ON your_table_name TO admin;
```

Failure modes for custom roles:
- Missing role: `22023 role "admin" does not exist`
- Not granted to `authenticator`: `42501 permission denied to set role "admin"`
- Missing table grant: `42501 permission denied for table ...`

### Layer 1: Table & Sequence Grants

Checking **Grant public schema access** during Console enablement (or passing `"add_default_grants": true` to the REST API) executes the following SQL for `authenticated`:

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

Run these manually (adjusting schema and role names) if you skipped default grants, added custom roles, or expose non-`public` schemas.

### Layer 2: RLS States, Identity Functions & Policy Patterns

| RLS State | Behavior |
| - | - |
| **RLS disabled** | No filtering—all authenticated users with table grants see every row. |
| **RLS enabled, no policies** | Default deny—all access is blocked (returns zero rows). |
| **RLS enabled + policies** | Rows filtered by policy expressions (typically using `auth.user_id()` or `auth.uid()`). |

**Identity helper functions:**
- `auth.user_id()`: Extracts the JWT `sub` claim as `text`.
- `auth.uid()`: Parses the JWT `sub` claim as `uuid` (returns `NULL` if invalid).
- `authUid(col)` (Drizzle helper from `drizzle-orm/neon`): Evaluates to `sql\`(select auth.user_id() = <col>)\``.

> **Security pitfall**: `auth.user_id()` returns `NULL` when a token has no `sub` claim (e.g., anonymous requests). Never write `USING (auth.user_id() IS NULL OR auth.user_id() = user_id)`, which leaks all rows to unauthenticated callers. Direct equality (`auth.user_id() = user_id`) evaluates to `NULL` (falsy) when `auth.user_id()` is `NULL`.

**SQL pattern (default ownership + RLS):**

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

**Drizzle ORM patterns (`crudPolicy` & `pgPolicy`):**

Drizzle's `crudPolicy` consolidates `SELECT`, `INSERT`, `UPDATE`, and `DELETE` policies for a role, while `pgPolicy` handles per-operation or cross-table rules (such as child-table ownership checks or shared-read access):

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

**Defense-in-depth & verification:**
- Keep explicit application-level filters (e.g., `.eq('owner_id', session.data.user.id)`) alongside RLS so Postgres can build better query plans and leverage indexes; RLS acts as a database-level backstop if application filters are omitted.
- Inspect active policies in Postgres with `SELECT policyname, cmd, qual, with_check FROM pg_policies WHERE tablename = 'notes';`.

## Authentication & Custom Providers (JWKS)

> Source: [Custom authentication providers](https://neon.com/docs/data-api/custom-authentication-providers) (updated 2026-10-30) · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started) (updated 2026-11-11)

The Data API works with **Managed Better Auth** (default) or any external identity provider that issues JWTs backed by a **JWKS (JSON Web Key Set)** URL.

### JWT Validation Flow & Required Claims

1. Client authenticates with the auth provider and obtains a JWT.
2. Client sends the JWT in `Authorization: Bearer <token>` to the Data API.
3. Data API fetches public signing keys from the configured JWKS URL and validates the signature (and `aud` claim if JWT Audience is configured).
4. Data API reads the `role` claim to execute `SET ROLE` and exposes `sub` to RLS via `pg_session_jwt` (`auth.user_id()` / `auth.uid()`).

- **`role` claim**: Required to run as `authenticated` (or a custom role). Omitting it falls back to `anonymous`, causing `42501 permission denied for table ...` if `anonymous` lacks grants.
- **`sub` claim**: Required for user-scoped RLS policies.
- **`aud` claim (JWT Audience)**: Optional for most providers, but **required** for **Firebase/GCP** (Firebase Project ID) and **Google Identity** (OAuth 2.0 Client ID), and may be required for **Azure AD** or **Keycloak** depending on configuration.

### Supported Custom Providers & JWKS URL Formats

| Provider | JWKS URL Format | Notes |
| - | - | - |
| **Auth0** | `https://{YOUR_AUTH0_DOMAIN}/.well-known/jwks.json` | Domain from Auth0 app Settings. |
| **Clerk** | `https://{YOUR_CLERK_DOMAIN}/.well-known/jwks.json` | Dedicated Neon template available under **Configure > JWT Templates**. |
| **AWS Cognito** | `https://cognito-idp.{REGION}.amazonaws.com/{USER_POOL_ID}/.well-known/jwks.json` | Listed as **Token signing key URL** in User Pool. |
| **Azure AD** | `https://login.microsoftonline.com/{TENANT_ID}/discovery/v2.0/keys` | May require JWT Audience. |
| **Descope** | `https://api.descope.com/{PROJECT_ID}/.well-known/jwks.json` | Project ID from Project Settings. |
| **Firebase / GCP** | `https://www.googleapis.com/service_accounts/v1/jwk/securetoken@system.gserviceaccount.com` | **JWT Audience required** (Firebase Project ID). |
| **Google Identity** | `https://www.googleapis.com/oauth2/v3/certs` | **JWT Audience required** (OAuth 2.0 Client ID). |
| **Keycloak** | `https://{DOMAIN}/auth/realms/{REALM}/protocol/openid-connect/certs` | Configure a **single signing algorithm** (`RS256` or `ES256`). May require JWT Audience. |
| **PropelAuth** | `https://{YOUR_PROPEL_AUTH_URL}/.well-known/jwks.json` | Auth URL from Backend Integration settings. |
| **Stack Auth** | `https://api.stack-auth.com/api/v1/projects/{PROJECT_ID}/.well-known/jwks.json` | — |
| **Stytch** | `https://test.stytch.com/v1/sessions/jwks/{PROJECT_ID}` | Use `live.stytch.com` in production. |
| **SuperTokens** | `{CORE_CONNECTION_URI}/.well-known/jwks.json` | Core connection URI from Core Management. |
| **WorkOS** | `https://api.workos.com/sso/jwks/{CLIENT_ID}` | Client ID from Overview page. |

### Testing with Managed Better Auth

To obtain a JWT without building a frontend, use either the interactive OpenAPI UI at `<AUTH_URL>/reference` or `cURL`:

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

## Client SDKs, Query Patterns & Developer Tools

### JavaScript / TypeScript SDK (`@neon/neon-js` & `@neon/postgrest-js`)

> Source: [Managed Better Auth and Data API SDK](https://neon.com/docs/reference/javascript-sdk) (updated 2026-12-01) · [Neon Data API tutorial](https://neon.com/docs/data-api/demo) (updated 2026-10-13)

Neon publishes three TypeScript packages:
- **`@neon/neon-js`**: Combined Managed Better Auth + Data API client with automatic JWT injection.
- **`@neon/postgrest-js`**: Standalone PostgREST Data API client for custom JWT providers (uses `fetchWithToken`).
- **`@neon/auth`**: Standalone Managed Better Auth client without Data API methods.

**Initialization patterns:**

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

**Auth adapters & error handling:**

| Adapter | Import / Usage | Auth Return / Error Model | Sign In / Sign Up Methods |
| - | - | - | - |
| `BetterAuthVanillaAdapter` (default) | Default in `createClient()` | Resolves `{ data }`; throws on error (narrow with `isAuthError(err)` and `err.code`, e.g., `invalid_credentials`). | `auth.signIn.email()` / `auth.signUp.email()` |
| `BetterAuthReactAdapter` | `@neon/neon-js/auth/react/adapters` | Same throw model; adds React hooks like `useSession()`. | `auth.signIn.email()` / `auth.signUp.email()` |
| `SupabaseAuthAdapter` | `createClient` from `@neon/neon-js/supabase` | Returns `{ data, error }` (Supabase-compatible). | `auth.signInWithPassword()` / `auth.signUp()` |

Database query methods (`client.from()`, `.rpc()`, etc.) always return `{ data, error }` across all adapters.

**Managed Better Auth SDK methods (`BetterAuthVanillaAdapter`):**

| Category | Method | Key Parameters |
| - | - | - |
| Account & Session | `auth.signUp.email()` | `email`*, `name`*, `password`*, `image`, `callbackURL` |
| | `auth.signIn.email()` | `email`*, `password`*, `rememberMe`, `callbackURL` |
| | `auth.signIn.social()` | `provider`*, `callbackURL`, `newUserCallbackURL`, `errorCallbackURL`, `disableRedirect`, `idToken`, `scopes`, `requestSignUp`, `loginHint`, `additionalData` |
| | `auth.signOut()` | Clears local cache & syncs across browser tabs |
| | `auth.getSession()` | Returns cached session; auto-refreshes expired tokens; `null` if inactive |
| | `auth.updateUser()` | `name`, `image` (password changes require reset flow) |
| Email OTP | `auth.emailOtp.sendVerificationOtp()` | `email`*, `type`* (`"email-verification" \| "sign-in" \| "forget-password"`) |
| | `auth.signIn.emailOtp()` | `email`*, `otp`* |
| | `auth.emailOtp.verifyEmail()` | `email`*, `otp`* |
| | `auth.emailOtp.checkVerificationOtp()` | `email`*, `type`*, `otp`* |
| Verification & Reset | `auth.sendVerificationEmail()` | `email`*, `callbackURL` |
| | `auth.verifyEmail()` | `query`* (`{ token, callbackURL }`) |
| | `auth.requestPasswordReset()` | `email`*, `redirectTo` |

*\* Required parameters.*

**Database query methods, filters & modifiers:**

| Group | Method | Example |
| - | - | - |
| **CRUD & RPC** | `.from(t).select(cols)` | `client.from('todos').select('*, owner:users(*)')` |
| | `.from(t).insert(rows)` | `client.from('notes').insert({ title }).select('id, paragraphs(*)').single()` |
| | `.from(t).update(vals)` | `client.from('todos').update({ completed: true }).eq('id', 1).select()` |
| | `.from(t).delete(opts)` | `client.from('todos').delete({ count: 'exact' }).eq('id', 1)` |
| | `.rpc(fn, params)` | `client.rpc('get_user_stats', { user_id: 123, start_date: '2024-01-01' })` |
| **Filters** | `.eq()` / `.neq()` | `.eq('completed', true)` / `.neq('status', 'archived')` |
| | `.gt()` / `.lt()` / `.gte()` / `.lte()` | `.gte('priority', 5).lte('priority', 10)` |
| | `.like()` / `.ilike()` | `.like('title', '%groceries%')` / `.ilike('title', '%groceries%')` |
| | `.is()` / `.not()` | `.is('deleted_at', null)` / `.not('completed_at', 'is', null)` |
| | `.in()` / `.contains()` | `.in('status', ['pending', 'in-progress'])` / `.contains('tags', ['urgent'])` |
| **Modifiers** | `.order()` / `.limit()` / `.single()` | `.order('created_at', { ascending: false }).limit(10)` |

**Relational & foreign-key patterns:**
- Chain `.select('..., child_table(...)').single()` after `.insert()` to insert and return the row with nested relations in one round trip.
- Deleting parent rows that have referencing child rows fails under default foreign keys unless `ON DELETE CASCADE` is configured on the child foreign key constraint.

**Direct HTTP requests (PostgREST syntax):**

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

### TypeScript Type Generation

> Source: [Generate TypeScript types from your database schema](https://neon.com/docs/data-api/generate-types) (updated 2026-10-30)

Introspect your Postgres schema via a **Direct Connection String** to generate `Database`, `Tables`, `TablesInsert`, and `TablesUpdate` types. Because `@neon/neon-js` does not bundle the generator, invoke it from `@neondatabase/neon-js` (compatible with both `@neon/neon-js` and `@neon/postgrest-js`):

```bash
npx @neondatabase/neon-js gen-types \
  --db-url "postgresql://user:pass@ep-id.region.neon.tech/neondb" \
  --output src/types/database.ts
```

| Flag | Alias | Description | Default |
| - | - | - | - |
| `--db-url` | — | PostgreSQL direct connection string (Required). | — |
| `--output` | `-o` | Output file path. | `database.types.ts` |
| `--schema` | `-s` | Schema to introspect (repeatable, e.g., `-s public -s auth`). | `public` |
| `--postgrest-v9-compat` | — | Disables one-to-one relationship detection. | `false` |
| `--query-timeout` | — | Introspection query timeout (e.g., `30s`, `1m`). | `15s` |

Pass `Database` to `createClient<Database>(url)` or `new NeonPostgrestClient<Database>({ dataApiUrl })` for table/column autocomplete and automatic response inference, and import helper types (`Tables<'notes'>`, `TablesInsert<'notes'>`, `TablesUpdate<'notes'>`) for component props and functions. Automate regeneration via a `package.json` script (`"generate-types": "npx @neondatabase/neon-js gen-types --db-url \"$DATABASE_URL\" --output src/types/database.ts"`).

### SQL to PostgREST Converter

> Source: [SQL to PostgREST Converter](https://neon.com/docs/data-api/sql-to-rest) (updated 2026-06-05)

Neon provides an interactive [SQL to PostgREST Converter](https://neon.com/docs/data-api/sql-to-rest) that translates SQL `SELECT` statements—including filtering, sorting, pagination, joins, and aggregations—into equivalent PostgREST URL parameters and REST API calls with real-time preview.

## Data API Advisors

> Source: [Data API Advisors](https://neon.com/docs/data-api/database-advisor) (updated 2026-11-11)

Data API Advisors scan API-exposed schemas and configuration for security and performance issues (based on Apache 2.0 open-source database lints from Supabase).

- **Prerequisites**: Target compute must be active (not suspended) and Data API must be enabled on the branch.
- **Console**: Navigate to **Monitoring > Data API Advisors** (includes an **Ask Assistant** action for schema-specific SQL fixes).
- **REST API**: `GET /projects/{project_id}/advisors` with optional query parameters:
  - `branch_id` (defaults to primary branch)
  - `database_name` (required if the branch has multiple databases)
  - `category` (`SECURITY` or `PERFORMANCE`)
  - `min_severity` (`INFO`, `WARN`, or `ERROR`)

### Security Checks

| Check | Severity | Trigger & Remediation |
| - | - | - |
| `rls_disabled_in_public` | ERROR | Exposed table lacks RLS. Run `ALTER TABLE <schema>.<table> ENABLE ROW LEVEL SECURITY;` or remove schema from exposed schemas. |
| `policy_exists_rls_disabled` | ERROR | RLS policies exist but RLS is disabled. Enable RLS on the table. |
| `sensitive_columns_exposed` | ERROR | Exposed table without RLS has exact-match sensitive column names (case-insensitive, `-` treated as `_`, e.g., `password`, `api_key`, `jwt`, `ssn`, `credit_card`, `health_record`, `ssh_key`). Enable RLS, split table, or unexpose schema. |
| `security_definer_view` | ERROR | View defaults to `SECURITY DEFINER`, bypassing caller RLS (PG 15+ check). Recreate `WITH (security_invoker=on)`. |
| `neon_auth_users_exposed` | ERROR | View or materialized view exposes `neon_auth.user` (cannot add triggers/RLS to `neon_auth` tables). Create a `public.profiles` table referencing `neon_auth.user ON DELETE CASCADE` (synced on signup or via `user.created` webhook) with RLS, or query `neon_auth.user` server-side only. |
| `rls_references_neon_auth_metadata` | ERROR | RLS policy references user-editable `neon_auth.user.role` or `neon_auth.organization.metadata`. Base policies on stable identifiers such as `id`. |
| `fk_to_neon_auth_unique_constraint` | ERROR | Foreign key references a unique constraint in `neon_auth` instead of a primary key. Recreate FK referencing `neon_auth.user(id)`. |
| `rls_policy_always_true` | WARN | Write policy (`INSERT`/`UPDATE`/`DELETE`) uses `USING (true)` or `WITH CHECK (true)` (`SELECT`-only `USING (true)` is excluded). Replace with user checks or `AS RESTRICTIVE` write policies. |
| `function_search_path_mutable` | WARN | Function lacks explicit `search_path`. Add `SET search_path = ''` and schema-qualify all object references. |
| `extension_in_public` | WARN | Extension installed in `public` exposes internal objects. Move via `ALTER EXTENSION <ext> SET SCHEMA <non_exposed_schema>;`. |
| `extension_versions_outdated` | WARN | Extension not on default version. Check `pg_catalog.pg_available_extensions` and run `ALTER EXTENSION <ext> UPDATE;` (test in a dev branch first). |
| `materialized_view_in_api` | WARN | Materialized views do not support RLS. `REVOKE SELECT ON <schema>.<mv> FROM public, anonymous, authenticated;`. |
| `foreign_table_in_api` | WARN | Foreign tables do not support RLS. Revoke `SELECT` from API roles, or move to a private schema and expose filtered access via an RPC function with `SET search_path = ''`. |
| `unsupported_reg_types` | WARN | Columns using `regcollation`, `regconfig`, `regdictionary`, `regnamespace`, `regoper`, `regoperator`, `regproc`, or `regprocedure` block `pg_upgrade`. Store object names as `text`. |
| `rls_enabled_no_policy` | INFO | RLS enabled with zero policies (blocks all API access). Add access policies or an explicit `USING (false)` deny policy. |

### Performance Checks

| Check | Severity | Trigger & Remediation |
| - | - | - |
| `auth_rls_initplan` | WARN | Direct calls to `auth.uid()`, `auth.role()`, `auth.jwt()`, `auth.email()`, or `current_setting()` in RLS policies re-evaluate per row. Wrap in a scalar subquery: `(SELECT auth.uid()) = user_id`. |
| `multiple_permissive_policies` | WARN | Multiple permissive policies for the same table, role, and action are evaluated with `OR` per row. Consolidate conditions into one policy where readable. |
| `duplicate_index` | WARN | Identical indexes on the same table add write overhead. Drop redundant indexes. |
| `unindexed_foreign_keys` | INFO | Foreign key columns without covering indexes slow joins. Add a B-tree index (`CREATE INDEX ON <table>(<fk_col>);`). |
| `unused_index` | INFO | Non-unique, non-PK indexes with zero scans in `pg_stat_user_indexes`. **Caveat**: stats reset on compute restart/suspend/failover; wait for representative traffic before dropping. |
| `no_primary_key` | INFO | Table lacks a primary key. Add a single or composite primary key (`int`, `bigint`, or `uuid`). |
| `table_bloat` | INFO | Excessive dead-tuple space. Run `VACUUM`, `VACUUM FULL` (locks table), or `pg_repack` (online alternative); check size via `pg_table_size()`. |

## Lifecycle Management & Configuration

> Source: [Manage Data API](https://neon.com/docs/data-api/manage) (updated 2026-11-24) · [Getting started with Neon Data API](https://neon.com/docs/data-api/get-started) (updated 2026-11-11)

The Data API can be provisioned and managed via the Neon Console (**Postgres database > Data API**), **Neon CLI** (`neon` v2.22.2+), **Neon REST API**, declarative `neon.ts` (`neon config add data-api`), or the **Neon MCP Server** (`provision_neon_data_api`).

### Authentication Provider Management

Only **one** authentication provider can be active at a time. To switch providers, remove the existing one first, then add the new one.

- **Console**: **Settings** tab -> **Authentication** (**Add provider** / remove from dropdown).
- **REST API**:
  - Add: `POST /projects/{project_id}/jwks` with `{ "jwks_url", "provider_name", "branch_id", "jwt_audience"? }`
  - List: `GET /projects/{project_id}/jwks`
  - Remove: `DELETE /projects/{project_id}/jwks/{jwks_id}`

> **Warning**: Removing an authentication provider immediately invalidates all tokens it issued (`401 Unauthorized`).

### Advanced Settings Reference

| Console Setting | API Field | Default | Behavior |
| - | - | - | - |
| **Exposed schemas** | `db_schemas` | `["public"]` | Schemas exposed as REST endpoints. Roles still require `USAGE` and table `GRANT`s. |
| **Extra search path schemas** | `db_extra_search_path` | Empty | Added to Postgres `search_path` for exposed objects (e.g., extension schemas) without exposing them as endpoints. |
| **Anonymous role** | `db_anon_role` | `"anonymous"` | Postgres role used for unauthenticated requests / tokens without a `role` claim. |
| **Maximum rows per request** | `db_max_rows` | Empty | Hard cap on rows per response to prevent slow queries and egress spikes. |
| **JWT role claim key** | `jwt_role_claim_key` | `".role"` | JSON path in JWT for the Postgres role name. **Required** in REST API `PATCH` payloads. |
| **JWT cache max lifetime** | `jwt_cache_max_lifetime` | Empty | Maximum seconds validated JWTs are cached to reduce JWKS fetches. |
| **CORS allowed origins** | — | Empty (`*`) | Restrict to specific origins (e.g., `https://myapp.com`) in production. |
| **OpenAPI specification** | — | Disabled | Serves OpenAPI 3 schema at `/rest/v1/openapi.json` (**requires valid Bearer JWT**). |
| **Server timing headers** | — | Disabled | Emits `Server-Timing` HTTP headers with DB execution and internal processing timings. |
| *(API response field)* | `db_aggregates_enabled` | `true` | Controls PostgREST aggregate support in the `settings` object. |

### REST API & CLI Lifecycle Operations

Base REST path: `https://console.neon.tech/api/v2/projects/{project_id}/branches/{branch_id}/data-api/{database_name}`

| Action | REST API | Neon CLI (`neon` v2.22.2+) | Notes |
| - | - | - | - |
| **Enable** | `POST` (returns `201` + `url`) | `neon data-api create --database neondb --auth-provider neon_auth` | REST body supports `auth_provider` (`neon_auth` or `external`), `jwks_url`, `add_default_grants` (default `false`), and `settings`. CLI uses `--jwks-url` for `external`. |
| **Inspect** | `GET` (returns `200`) | `neon data-api get --database neondb` | Returns `url`, `status`, `settings`, `available_schemas`, and provider metadata (`auth_provider`, `provider_name`, `jwks_url`, `jwt_audience`; omitted if unrecorded or compute suspended). |
| **Update config** | `PATCH` (returns `201`, `{}`) | `neon data-api update --database neondb --db-max-rows 1000` | **REST `PATCH` replaces `settings` entirely** (not merged; omitted fields reset to defaults; `jwt_role_claim_key` required). **CLI merges by default**; pass `--replace` to overwrite all settings. |
| **Refresh schema cache** | `PATCH` with `{}` | `neon data-api refresh-schema --database neondb` | Required after DDL changes (new tables, columns, type changes). Also available via **Refresh schema cache** button in Console. |
| **Disable** | `DELETE` (returns `200`, `{}`) | `neon data-api delete --database neondb` | Immediately terminates active connections and blocks requests. Re-enabling starts fresh with default settings. |

## Troubleshooting

> Source: [Data API troubleshooting](https://neon.com/docs/data-api/troubleshooting) (updated 2026-11-09)

| Symptom / Error | Root Cause | Resolution |
| - | - | - |
| `unknown internal server error` when enabling on Postgres 19 | `pg_session_jwt` is not yet available on Postgres 19. | Use Postgres 18 or earlier. |
| `Request failed: database CREATE permission is required for neon_superuser` | Database was created via direct SQL (`CREATE DATABASE`) rather than Console or Neon API. | Run `GRANT ALL PRIVILEGES ON DATABASE your_database_name TO neon_superuser;`. Create future databases via Console or Neon API. |
| JWT Audience validation failed | Token `aud` claim does not match configured **JWT Audience**. | Inspect token at `jwt.io`, match `aud` exactly, or remove JWT Audience if the provider omits `aud`. |
| RLS fails due to missing `sub` claim | Custom JWT omits `sub` claim. | Configure auth provider to include unique user ID in `sub`. |
| `42501 permission denied for table <name>` | Missing `GRANT` on table, or custom provider JWT omits `role` claim (falling back to `anonymous`). | Grant `SELECT, UPDATE, INSERT, DELETE` (and `ALTER DEFAULT PRIVILEGES`) to `authenticated`; verify JWT includes `"role": "authenticated"` (or configured custom role). |
| Authenticated users see all rows | RLS is disabled on the table. | Run `ALTER TABLE <table> ENABLE ROW LEVEL SECURITY;` (or click **Enable RLS** in Console) and add policies. |
| RLS enabled, but queries return zero rows | No RLS policies exist (default deny). | Create `FOR SELECT` / `FOR INSERT` / `FOR ALL` policies matching `auth.user_id() = user_id`. |
| `{"message":"Entry 'openapi.json' not found"}` | OpenAPI schema toggle is disabled. | Enable **OpenAPI schema** in **Data API > Settings**. |
| Auth error fetching `/openapi.json` | OpenAPI endpoint requires authentication like any Data API route. | Send `Authorization: Bearer YOUR_JWT_TOKEN`. |
| New table/column not found or missing from OpenAPI | Stale Data API schema cache. | Click **Refresh schema cache** in Console, run `neon data-api refresh-schema`, or send `PATCH` with `{}`. |
| `{"message":"JWT token has expired (exp=...)"}` | JWT lifespan (~15 minutes) elapsed. | Re-authenticate or refresh token via your auth provider / Managed Better Auth session flow. |
