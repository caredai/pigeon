---
title: "Branching Automation (CLI, API) and Authentication"
category: "Branching"
lang: en
canonical: "./automation-and-auth.md"
fetched_at: "2026-12-06"
sources:
  - title: "Test queries on a branch"
    url: "https://neon.com/docs/guides/branching-test-queries"
    last_updated: "2026-11-13"
  - title: "Branching with the Neon CLI"
    url: "https://neon.com/docs/guides/branching-neon-cli"
    last_updated: "2026-12-01"
  - title: "Branching with the Neon API"
    url: "https://neon.com/docs/guides/branching-neon-api"
    last_updated: "2026-12-01"
  - title: "Branching authentication"
    url: "https://neon.com/docs/auth/branching-authentication"
    last_updated: "2026-09-16"
---

# Branching Automation (CLI, API) and Authentication

> Languages: **English** | [简体中文](./automation-and-auth.zh-CN.md)

## Testing Queries Safely on Ephemeral Branches

> Source: [Test queries on a branch](https://neon.com/docs/guides/branching-test-queries) (updated 2026-11-13)

Before executing destructive DML (`DELETE`, `UPDATE`) or DDL schema migrations against production, fork an ephemeral copy-on-write branch, validate the query against real production data, and delete the branch afterward:

```bash
# 1. Create an isolated test branch from the default branch
neon branches create --project-id <project-id> --name my_test_branch

# 2. Run and verify queries via SQL Editor or psql against my_test_branch

# 3. Clean up
neon branches delete my_test_branch --project-id <project-id>
```

For confidential workloads where production rows must not be copied, use `--schema-only` instead.

---

## Branching with the Neon CLI

> Source: [Branching with the Neon CLI](https://neon.com/docs/guides/branching-neon-cli) (updated 2026-12-01)

### Authentication, Context, and Output

- **Authentication**: Authenticate interactively via browser, set `export NEON_API_KEY=<key>` (automatically detected by the CLI), or pass `--api-key "$NEON_API_KEY"` per command.
- **Default project context**: Run `neon set-context --project-id <project-id>` to avoid repeating `--project-id` in subsequent commands.
- **Output formats**: Defaults to `table`; pass `--output json` or `--output yaml` for scripting.
- **Hiding secrets in CI logs**: Pass `--no-secrets` (Neon CLI **4.9.0+**) on `neon branches create` to omit the connection URI from terminal scrollback and CI logs (ignored by older CLI versions).

### Core CLI Operations

```bash
# List projects and branches
neon projects list
neon branches list --project-id <project-id>

# Create a branch from a non-default parent with optional TTL
neon branches create \
  --project-id <project-id> \
  --name hotfix/critical-fix \
  --parent development \
  --expires-at "2026-12-01T18:02:16Z" \
  --no-secrets

# Retrieve connection string programmatically
neon connection-string hotfix/critical-fix --project-id <project-id>

# Update or remove expiration (omit --expires-at to clear)
neon branches set-expiration <branch-id> --expires-at "2026-12-05T12:00:00Z" --project-id <project-id>
neon branches set-expiration <branch-id> --project-id <project-id>

# Reset branch to parent HEAD (pass --preserve-under-name if branch has children)
neon branches reset feature/user-auth --parent \
  --preserve-under-name feature/user-auth-backup --project-id <project-id>

# Restore branch to a point in its own or another branch's history
neon branches restore production ^self@2026-05-06T10:00:00.000Z \
  --preserve-under-name production_restore_backup_2026-05-06 --project-id <project-id>

# Delete by branch ID or name
neon branches delete br-lucky-mud-123456 --project-id <project-id>
```

> **Note:** Resetting an expiring branch restarts its expiration countdown from the reset time using its preserved `ttl_interval_seconds`.

---

## Branching with the Neon API

> Source: [Branching with the Neon API](https://neon.com/docs/guides/branching-neon-api) (updated 2026-12-01)

All REST endpoints use base URL `https://console.neon.tech/api/v2` and require `Authorization: Bearer $NEON_API_KEY`. Branch IDs carry a `br-` prefix.

### Endpoint Reference

| Method & Path | Behavior & Key Notes |
| :--- | :--- |
| `POST /projects/{project_id}/branches` | Creates a branch. An empty body branches from the default branch **without** creating a compute. Include `endpoints` (`read_write`, or `read_only` for a read replica) to attach compute. Returns `branch`, `endpoints`, and async `operations` (`create_branch`, `start_compute`). |
| `GET /projects/{project_id}/branches` | Lists all branches in the project (`id`, `parent_id`, `parent_lsn`, `current_state`, `logical_size`, `physical_size`). |
| `DELETE /projects/{project_id}/branches/{branch_id}` | Deletes a branch and initiates `suspend_compute` and `timeline_archive` operations. |
| `POST /projects/{project_id}/branches/{branch_id}/restore` | Restores a branch to its own history, another branch's history, or its parent's HEAD. |

### Representative API Payloads

```bash
# Create a branch with a read_write compute and TTL (RFC 3339, future, max 30 days)
curl -X POST "https://console.neon.tech/api/v2/projects/<project_id>/branches" \
  -H "Accept: application/json" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "branch": {
      "name": "feature-test-branch",
      "parent_id": "br-super-mode-w371g4od",
      "expires_at": "2026-11-20T18:02:16Z"
    },
    "endpoints": [{"type": "read_write"}]
  }'
```

```bash
# Create a schema-only branch (Beta; requires parent_id, init_source, and read_write endpoint)
curl -X POST "https://console.neon.tech/api/v2/projects/<project_id>/branches" \
  -H "Accept: application/json" \
  -H "Authorization: Bearer $NEON_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "endpoints": [{"type": "read_write"}],
    "branch": {
      "parent_id": "br-super-mode-w371g4od",
      "name": "my_schema_only_branch",
      "init_source": "schema-only"
    }
  }'
```

```bash
# Delete a branch
curl -X DELETE "https://console.neon.tech/api/v2/projects/<project_id>/branches/<branch_id>" \
  -H "Accept: application/json" \
  -H "Authorization: Bearer $NEON_API_KEY"
```

---

## Branching Authentication (Managed Better Auth)

> Source: [Branching authentication](https://neon.com/docs/auth/branching-authentication) (updated 2026-09-16)

Because **Managed Better Auth** stores users, sessions, configuration, OAuth provider credentials, JWKS keys, and organizations directly inside your database's `neon_auth` schema, creating a database branch automatically clones authentication state alongside application data.

- **Database & compute requirement**: Managed Better Auth uses the branch's default database (typically `neondb`) unless `database_name` is specified when enabling Auth via API. It requires a `read_write` endpoint.

### Three-Layer Isolation

| Layer | Behavior After Branching |
| :--- | :--- |
| **Data Isolation** | Users, sessions, and organizations are copied at branch time; subsequent writes (user creation, deletion, password updates) remain isolated to each branch. |
| **Config Isolation** | Auth settings (email templates, token settings, OAuth providers) are independent copies that can be modified without affecting the parent. |
| **Endpoint Isolation** | Each branch gets a unique Auth API URL (e.g., `https://ep-<id>.neonauth.<region>.aws.neon.tech/neondb/auth`). Tokens issued by one branch are invalid in all other branches. |

### Session Behavior Across Branches

Sessions **do not transfer** between branches: although pre-existing session records are copied into the child branch, browser session cookies are scoped to the originating domain. Users must sign in again on staging or preview domains, preventing accidental cross-environment session leakage.

### Key Workflows

- **Developer isolation**: Each developer creates a personal branch (`dev-alice`, `dev-bob`) to test destructive user flows (e.g., account deletion) in parallel without separate auth tenants or mocks.
- **Safe OAuth & auth config testing**: Point `.env.local` (`VITE_NEON_AUTH_URL`) to a test branch's Auth URL to validate new OAuth providers, email verification, or password reset flows before applying them to production.
- **PR preview environments**: In CI/CD (e.g., GitHub Actions):
  1. Create a Neon branch for the PR.
  2. Deploy the preview app and inject the branch's Auth URL into environment variables.
  3. Register the preview URL as a trusted redirect domain via the Managed Better Auth API (`add-branch-neon-auth-trusted-domain`).
- **RBAC / RLS policy refactoring**: Modify Row-Level Security policies on a branch containing real production users and role assignments without risking production lockouts or data exposure.
- **Major "v2" betas**: Fork production into a `v2-beta` branch so existing users can log in immediately with their existing credentials (hashed passwords are cloned in `neon_auth`), while password changes after branching remain separate between v1 and v2.
- **AI agent ephemeral sandboxes**: Agents provision a branch via API, receive a dedicated Auth URL, run end-to-end browser tests (Playwright/Puppeteer) against real auth/RLS flows, and delete the branch on completion. Because agents do not have real users' browser cookies, maintain dedicated test accounts with known credentials in production (auto-cloned to branches) or have the agent run a sign-up flow.
