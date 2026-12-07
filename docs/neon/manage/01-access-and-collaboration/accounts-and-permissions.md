---
title: "Accounts, Permissions, Database Access & API Keys"
category: "Access & Collaboration"
lang: en
canonical: "./accounts-and-permissions.md"
fetched_at: "2026-12-06"
sources:
  - title: "Accounts"
    url: "https://neon.com/docs/manage/accounts"
    last_updated: "2026-10-28"
  - title: "Get started with project permissions"
    url: "https://neon.com/docs/manage/project-permissions-get-started"
    last_updated: "2026-11-29"
  - title: "User permissions"
    url: "https://neon.com/docs/manage/user-permissions"
    last_updated: "2026-11-29"
  - title: "Project collaboration"
    url: "https://neon.com/docs/guides/project-collaboration-guide"
    last_updated: "2026-11-09"
  - title: "Manage database access"
    url: "https://neon.com/docs/manage/database-access"
    last_updated: "2026-12-01"
  - title: "Manage API Keys"
    url: "https://neon.com/docs/manage/api-keys"
    last_updated: "2026-11-25"
  - title: "Account recovery"
    url: "https://neon.com/docs/manage/account-recovery"
    last_updated: "2026-06-05"
---

# Accounts, Permissions, Database Access & API Keys

> Languages: **English** | [简体中文](./accounts-and-permissions.zh-CN.md)

---

## 1. Personal Accounts & Authentication

> Source: [Accounts](https://neon.com/docs/manage/accounts) (updated 2026-10-28)

A **Neon account** is your personal identity across all organizations you belong to (managed at `https://console.neon.tech/app/settings`).

- **Login method switching**:
  - Social login (Google/GitHub) → Email/password: supported by changing your email and setting a password (unlinks the social account).
  - Email/password → Social login: not self-service; requires contacting Support.
- **Two-Factor Authentication (TOTP 2FA)**:
  - Uses standard 6-digit TOTP authenticator apps (Google Authenticator, Authy, 1Password).
  - **24-hour removal cooldown**: Removing 2FA requires a valid 6-digit code and enforces a 24-hour security delay (cancellable via email or Account settings).
  - **No recovery codes** are currently supported — back up/sync your authenticator app or contact Support if locked out.
  - Organizations enforcing 2FA accept either TOTP 2FA or a Passkey.
- **Passkeys**:
  - Supports device biometrics (Touch ID, Windows Hello) and hardware security keys; can coexist with TOTP 2FA.
  - **24-hour removal cooldown** also applies to passkey removal (verified with an existing passkey, cancellable during cooldown).
- **Account deletion**:
  - Requires leaving or deleting all organizations and projects first (promote another Admin before leaving if you are the sole Admin; remove all members & projects before deleting an org).
  - **30-day reactivation window**: Logging back in within 30 days restores personal profile info (but **not** revoked API keys). After 30 days, all data is permanently purged.

---

## 2. Two-Layer User Permissions & Project RBAC

> Source: [User permissions](https://neon.com/docs/manage/user-permissions) (updated 2026-11-29) · [Get started with project permissions](https://neon.com/docs/manage/project-permissions-get-started) (updated 2026-11-29)

Neon uses an **additive two-layer access model** (rolled out to new organizations; existing and Vercel-managed orgs remain on legacy permissions until migrated):

1. **Organization role (baseline)**: Applies across every project in the org.
2. **Per-project permission (explicit grant)**: Grants extra access on a single project.

**Core rules**:
- **Additive only**: Effective access = `max(org_role_default, explicit_project_grant)`. You **cannot** subtract access on a single project from a higher org baseline. To restrict someone (or an AI agent/contractor) to specific projects, assign the **Collaborator** org role and grant explicit per-project access.
- **Closed by default for Collaborators**: Without an explicit grant, projects are invisible (`404`).
- **Project creator rule**: Any org member except Collaborator can create a project and automatically becomes **Admin** on it (persists even if their org role later changes).
- **Billing/storage alerts**: Approaching-max-storage emails for org-owned projects go to **organization Admins only**.

### Organization Roles

| Action | Admin | Editor | Viewer | Collaborator |
| --- | :---: | :---: | :---: | :---: |
| Default project access | Admin | Editor | Viewer | None |
| Manage org members, roles, billing, rename/delete org | Yes | No | No | No |
| Create organization or project-scoped API keys | Yes | No | No | No |
| Transfer project **out** of the org | Yes | No | No | No |
| Transfer project **into** the org | Yes | Yes | Yes | No |
| See all org projects & create projects | Yes | Yes | Yes | No |

### Per-Project Permission Matrix

| Capability | Viewer | Editor | Admin |
| --- | :---: | :---: | :---: |
| View project metadata, branches, endpoints, DBs, roles, snapshots, Object Storage listings | Yes | Yes | Yes |
| Connection strings, SQL Editor, create/edit/delete branches/endpoints/DBs/roles/snapshots | No | Yes | Yes |
| Configure integrations (GitHub, Vercel) & project settings | No | Yes | Yes |
| Object Storage download/presigned URLs, upload/delete, private buckets; rotate Storage/AI Gateway creds | No | Yes | Yes |
| Deploy/update/delete Neon Functions & triggers; enable/disable/rotate Realtime | No | Yes | Yes |
| Create `public_read` Object Storage bucket; register/delete Functions custom domain | No | No | Yes |
| Manage project permissions & delete project | No | No | Yes |

- **API/HTTP denial semantics**: `403` with explicit codes for `OBJECT_DOWNLOAD_ACCESS_DENIED`, `PUBLIC_BUCKET_ADMIN_REQUIRED`, and `CUSTOM_DOMAIN_ADMIN_REQUIRED`; other denials return `404`.
- **Credential persistence**: Already-copied credentials remain valid after access revocation until expired, rotated, or revoked (presigned URLs up to 7 days). Organization/project-scoped API keys retain their existing write access and bypass user-level Admin checks.
- **Managed Better Auth**: Per-project permission support is still being rolled out.

### Managing Project Access via API

Requires a **user-backed credential** (personal API key or OAuth token of a project/org Admin). Organization API keys are rejected (`404`: `"Project permissions can only be managed by user-backed requests"`). Send roles in lowercase (`viewer`, `editor`, `admin`); permission fields in responses are uppercase (`VIEWER`, `EDITOR`, `ADMIN`).

```bash
# List project members & effective permissions
curl -H "Authorization: Bearer $PERSONAL_API_KEY" \
  "https://console.neon.tech/api/v2/projects/$PROJECT_ID/members"

# Grant or update explicit project role (or via CLI passthrough: neon api ...)
curl -X PUT -H "Authorization: Bearer $PERSONAL_API_KEY" -H "Content-Type: application/json" \
  -d '{"role": "editor"}' \
  "https://console.neon.tech/api/v2/projects/$PROJECT_ID/members/$MEMBER_ID/role"

# Revoke explicit grant (reverts to org baseline)
curl -X DELETE -H "Authorization: Bearer $PERSONAL_API_KEY" \
  "https://console.neon.tech/api/v2/projects/$PROJECT_ID/members/$MEMBER_ID/role"
```

Responses on `PUT`/`DELETE` include rotation hints: `credential_rotation_recommended` (when dropping from Editor/Admin to Viewer/none) and `org_api_key_rotation_recommended` (when removing Admin from a user who created project-scoped keys).

**Recommended pattern for AI Agents**: Assign org role **Collaborator** + explicit project grant + a **project-scoped API key** (`neon api-keys create --name analytics-agent --project-id $PROJECT_ID`).

---

## 3. Legacy Permissions & Project Collaboration (Deprecated)

> Source: [Project collaboration](https://neon.com/docs/guides/project-collaboration-guide) (updated 2026-11-09) · [User permissions](https://neon.com/docs/manage/user-permissions) (updated 2026-11-29)

- **Legacy model** (3 roles: Admin, Member, external project-sharing Collaborator) is being deprecated in favor of the two-layer model above. Migration preserves existing access (`Member` → `Editor`, project creator → project `Admin`, shared-project collaborator → project `Editor`).
- **Legacy project sharing** (still active on legacy & Vercel-managed orgs): Invites external Neon accounts by email via **Settings → Collaborators**; collaborators can access via Console/API/CLI, cannot delete the project, operate under the **owner's** plan limits, and all usage is billed to the owning account.

---

## 4. Database Access Control (Postgres Roles)

> Source: [Manage database access](https://neon.com/docs/manage/database-access) (updated 2026-12-01)

Every project starts with a default role (e.g., `neondb_owner`) assigned `neon_superuser`. Roles created via Console, API, or CLI (without `--access`) also receive `neon_superuser`. Reserve `neon_superuser` for administration and create **least-privilege SQL roles** for apps and developers.

- **Quick CLI read-only role**:
  ```bash
  neon roles create --name readonly_user1 --access read_only --database neondb
  ```
- **SQL Role-to-User Pattern** (grant privileges to a group role, assign to `LOGIN` user; passwords should be ≥12 chars with mixed case, digits, symbols; `NOLOGIN` supported):
  ```sql
  -- Read-only role
  CREATE ROLE readonly NOLOGIN;
  GRANT CONNECT ON DATABASE <db> TO readonly;
  GRANT USAGE ON SCHEMA <schema> TO readonly;
  GRANT SELECT ON ALL TABLES IN SCHEMA <schema> TO readonly;
  ALTER DEFAULT PRIVILEGES IN SCHEMA <schema> GRANT SELECT ON TABLES TO readonly;
  CREATE ROLE readonly_user1 WITH LOGIN PASSWORD '<password>';
  GRANT readonly TO readonly_user1;

  -- For read-write, also grant:
  -- GRANT USAGE, CREATE ON SCHEMA <schema> TO readwrite;
  -- GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES ... + ALTER DEFAULT PRIVILEGES
  -- GRANT USAGE ON ALL SEQUENCES ... + ALTER DEFAULT PRIVILEGES

  -- Revoke by removing role membership
  REVOKE readonly FROM readonly_user1;
  ```
- **Developer branch pattern**: Create a `dev_users` role with `ALL PRIVILEGES` on the **parent branch** (so all child branches inherit it), then create individual `dev_user1` login roles only on child dev branches.
- **`public` schema defaults**:
  - Postgres 14: `PUBLIC` has `CREATE` + `USAGE` on `public` → run `REVOKE CREATE ON SCHEMA public FROM PUBLIC;` to harden.
  - Postgres 15+: `PUBLIC` has `USAGE` only.
  - Run `REVOKE ALL ON DATABASE <db> FROM PUBLIC;` to block default connections. Note: `postgres` and `template1` are owned by `cloud_admin`, so `PUBLIC` `CONNECT` cannot be revoked on them (safe because `CONNECT` on one DB grants nothing in another).
- **Built-in `pg_catalog` & Large Object privileges**: `cloud_admin` owns all `pg_catalog` functions, so `REVOKE EXECUTE` on `lo_*` functions has no effect (`lo_compat_privileges` is permanently `off`). Control large objects per OID (`GRANT SELECT, UPDATE ON LARGE OBJECT <oid> TO <role>`).

---

## 5. API Keys Management

> Source: [Manage API Keys](https://neon.com/docs/manage/api-keys) (updated 2026-11-25)

Neon REST API keys are bearer tokens (`napi_` + 64 chars) that **never auto-expire** and remain valid until explicitly revoked. The secret is shown **once** at creation.

| Key Type | Creator | Scope | Lifecycle Notes |
| --- | --- | --- | --- |
| **Personal API Key** | Any user | All org projects user belongs to (bounded by user's role) | Loses org access if user leaves org |
| **Organization API Key** | Org Admin only | Admin-level access to all projects in the org | Rate-limited creation; owned by org |
| **Project-scoped API Key** | Org Admin only | **Editor** access on one project (cannot delete project, manage permissions, create projects, or mint keys) | Owned by org (list/revoke with `--org-id`); invalidated if project leaves org |

### Essential CLI & API Operations

```bash
# Create keys (Personal / Org / Project-scoped)
neon api-keys create --name dev-key
neon api-keys create --name org-key --org-id <org_id>
neon api-keys create --name proj-key --project-id <project_id>

# List & revoke (use numeric key ID; revocation is immediate & permanent -> 401)
neon api-keys list [--org-id <org_id>]
neon api-keys revoke <key_id> [--org-id <org_id>]
```

- **Personal key + org projects**: Calling `GET /api/v2/projects` with a personal key belonging to an org requires `?org_id=<org_id>` (otherwise `400 org_id is required`).
- **Zero-downtime rotation**: Create replacement key → update CI/Terraform/CLI/MCP callers → revoke old key. For compromised keys, revoke immediately first.

---

## 6. Account Recovery

> Source: [Account recovery](https://neon.com/docs/manage/account-recovery) (updated 2026-06-05)

When a former employee leaves without transferring ownership:

1. **Third-party IdP login (Google, GitHub, Microsoft, Hasura)**: Must recover through your organization's identity provider; Neon cannot bypass third-party auth.
2. **Email/password login**: Use **Forgot Password** via the employee's company mailbox, then update email, transfer projects, add Admins, and update billing.
3. **No access to original login/email (manual verification)**:
   - Open a Neon Support ticket with a signed statement on **company letterhead** + a second company contact.
   - Neon notifies the account email and waits **24 business hours (Mon–Fri)**, sends an e-sign document, and conducts a short **video call with government-issued ID** (ID is not stored or copied).
