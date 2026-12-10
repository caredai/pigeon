# AGENTS.md

> **English** | [简体中文](AGENTS.zh-CN.md)

Guidance for AI coding agents (and humans) working in this repository.

## Project

Pigeon is a single-region, multi-tenant **serverless PostgreSQL control plane** written in Go, on top of the Neon data plane (pageserver, safekeeper, storage_controller, proxy, `compute_ctl`, NeonVM). Pigeon owns everything multi-tenant: projects, branches, endpoints, operations, metering, and the open APIs for upstream cloud platforms. Neon owns storage and the wire protocol. Pigeon supports **only PostgreSQL 19**.

Current state (2026-12-07): the repository contains the design documents and the Phase 0 Go scaffold (`apps/server`, `libs/{proto,core,computeplan,pgident}`, `tools/nx-go`). Read these before changing anything:

| Document | What it is for |
| :--- | :--- |
| [docs/architecture.md](docs/architecture.md) | Goals, engineering rules, tech stack, repository layout, domain model, and the Neon integration contracts (§5.1) |
| [docs/roadmap.md](docs/roadmap.md) | Phases 0–3 and the parallel PG 19 workstream |
| [docs/postgres-fork.md](docs/postgres-fork.md) | Why and how we fork PostgreSQL and Neon: patch inventory, modification workflow, verification gates, extension sources |
| [docs/pg19-dev-plan.md](docs/pg19-dev-plan.md) | Task-level PG 19 port plan (P/N/X/A/I/Q tasks, milestones M1–M4) |
| [docs/neon/](docs/neon/) | Summaries of Neon's public docs (`postgres/`, `manage/`, `storage/`), with sources in `SOURCES.md` |

## Workspace Layout: Sibling Repositories

Pigeon depends on several other repositories. Agents and tools working on Pigeon expect them **checked out next to this repo, in its parent directory `../`**, under exactly these directory names. Documents and commands refer to them by these relative paths (`../neon`, `../neon-postgres`, ...). When a task involves Neon, PostgreSQL, autoscaling, or an extension, look for the code there. If a repo the task needs is missing, clone it to the expected path; do not put it anywhere else.

```text
../                          # parent directory of this repo
├── pigeon/                  # this repo
├── neon/                    # caredai/neon
├── neon-postgres/           # caredai/neon-postgres
├── neon-autoscaling/        # caredai/neon-autoscaling
├── pg_graphql/              # caredai/pg_graphql
├── pg_jsonschema/           # caredai/pg_jsonschema
└── h3-pg/                   # caredai/h3-pg
```

To set up a missing one, run this from the root of this repo:

```bash
git clone https://github.com/caredai/<repo>.git ../<repo>
```

Which repos a task needs:

- `neon` and `neon-postgres`: anything touching the data plane, the PostgreSQL core, or the PG 19 port.
- `neon-autoscaling`: NeonVM or autoscaling work.
- `pg_graphql`, `pg_jsonschema`, `h3-pg`: only when working on those extensions.
- Pigeon's own Go code and docs need none of them, but verifying Neon behavior does (see below).

| Repo | Upstream | Role | Default branch | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `../neon` | `neondatabase/neon` (frozen at `fa504217c`) | pageserver, safekeeper, storage_controller, proxy, `compute_ctl`, `pgxn/*` C extensions, compute image (`compute/compute-node.Dockerfile`) | `main` | `main` is our main branch (upstream no longer updates it): it holds the v19 work, and its `pigeon-ci` workflow runs on GitHub's free runners. `vendor/postgres-v*` submodules are **not initialized**; see below |
| `../neon-postgres` | `neondatabase/postgres` + postgresql.org (`upstream-pg` remote) | Neon-patched PostgreSQL core, one `REL_<major>_STABLE_neon` branch per major | `main` | `main` only lists the active branches. PG 19 work goes on `REL_19_STABLE_neon` (postgres-fork §3.1), which is our main line, and its `check-world` CI runs on free runners |
| `../neon-autoscaling` | `neondatabase/autoscaling` | NeonVM CRD/controller, autoscaler-agent, scheduler plugin, `vm-builder` | `main` | Pins the Kubernetes baseline (currently 1.37). `main` is our main branch, not a mirror of upstream: our changes land there and its CI (`lints`, `test`, `pigeon-e2e`) runs on GitHub's free runners |
| `../pg_graphql`, `../pg_jsonschema` | `supabase/pg_graphql`, `supabase/pg_jsonschema` | Extensions that need PG 19 patches before upstream releases them | `master` | Work on a `pg19` branch; keep the diff against upstream minimal |
| `../h3-pg` | `postgis/h3-pg` | H3 extension | `main` | Mirror only: pin a commit, carry no changes |

Other entries in `../` that are not listed here are out of scope. Ask before touching them.

Rules for sibling repositories:

- **They are our forks and may be modified when the task requires it.** Follow [postgres-fork](docs/postgres-fork.md) §3: the admission rules (no multi-tenant control logic in `neon`; forks carry only the PG 19 adaptation and defect fixes), topic branches `<topic>/v19`, `git cherry-pick -x` for Neon commits, the `[pigeon]` commit prefix, and a patch-ledger entry for each core change.
- **Never push to upstream remotes** (`neondatabase/*`, `supabase/*`, `postgis/*`, postgresql.org). `origin` is always `caredai/*`.
- **Prefer source over summaries.** `docs/neon/` summarizes Neon's public docs; when a design decision depends on Neon behavior, verify it in `../neon` or `../neon-autoscaling`, and cite the file (and commit, if it matters) in the document you update.
- **Submodules in `../neon`:** `.gitmodules` uses the relative URL `../postgres.git`, which does not resolve for our fork name. Point the submodules at the sibling checkout instead of the network:

  ```bash
  git -C ../neon config submodule.vendor/postgres-v17.url "$(cd ../neon-postgres && pwd)"
  git -C ../neon -c protocol.file.allow=always submodule update --init vendor/postgres-v17
  ```

  The URL must be an absolute path, and Git blocks local-path submodule clones unless you pass `protocol.file.allow=always`.

  The commit that `neon` pins for v17 already exists in `../neon-postgres` (branch `REL_17_STABLE_neon`). v14–v16 are going away (pg19-dev-plan task N1), so do not initialize them.

### Local Build Container

Builds and test suites that would need a large CI runner run in a Linux container on a workstation (pg19-dev-plan Q1). The container uses Neon's own `build-tools` image. It mounts the parent directory `../` at `/work` and writes all build output to the Docker volume `pigeon-pg19-build`, so nothing lands in the repositories. Run these commands from the root of this repo. On an x86 host, use `linux/amd64`. Give the Docker VM at least 16 GB of memory. `--security-opt seccomp=unconfined` is required: since Docker 25 the default seccomp profile blocks `io_uring`, which the pageserver uses (its unit tests abort without it). `--init` is required too: it makes `tini` PID 1, which reaps orphaned processes. Without it, exited PostgreSQL and storage processes stay as zombies, `neon_local` reports that they "did not stop", and the next test fails because their ports are still taken. `--dns 1.1.1.1` keeps the proxy tests working when the host runs a proxy tool with fake-IP DNS: such tools resolve `*.local.neon.build` (public DNS: `127.0.0.1`) into the `198.18.0.0/15` range, so test connections never reach the local proxy.

```bash
docker pull --platform linux/arm64 ghcr.io/neondatabase/build-tools:pinned-bookworm
docker volume create pigeon-pg19-build
docker run -d --name pigeon-pg19-dev --platform linux/arm64 --init \
  --security-opt seccomp=unconfined --dns 1.1.1.1 \
  -v "$(cd .. && pwd)":/work -v pigeon-pg19-build:/build \
  -e CARGO_TARGET_DIR=/build/cargo-target -w /work \
  --user root --entrypoint sleep \
  ghcr.io/neondatabase/build-tools:pinned-bookworm infinity
docker exec pigeon-pg19-dev chown nonroot:nonroot /build
```

PG 19 core from `../neon-postgres`, built out of tree with Neon's configure flags, then the core regression suite:

```bash
docker exec -u nonroot pigeon-pg19-dev bash -lc '
  mkdir -p /build/pg19 && cd /build/pg19 &&
  /work/neon-postgres/configure --prefix=/build/pg_install/v19 \
    CFLAGS="-fsigned-char -O2 -g3" \
    --enable-debug --enable-depend --enable-tap-tests --with-openssl --with-libseccomp --with-icu \
    ICU_CFLAGS="-I/usr/local/icu/include -DU_STATIC_IMPLEMENTATION" \
    ICU_LIBS="-L/usr/local/icu/lib -L/usr/local/icu/lib64 -licui18n -licuuc -licudata -lstdc++ -Wl,-Bdynamic -lm" &&
  make -j"$(nproc)" -s COPT=-Werror world-bin && make -s install-world-bin && make -s check'
```

Always pass `--enable-depend`. Neon's release flags leave it out. Without it, an incremental build after a header change links objects compiled against different struct layouts, and the regression suite then crashes in ways that look like real bugs.

The TAP tests (`--enable-tap-tests`, run by `make check-world`) need the Perl module `IPC::Run`, which the `build-tools` image lacks. Install it once per container:

```bash
docker exec pigeon-pg19-dev bash -lc 'apt-get update -qq && apt-get install -y -qq libipc-run-perl'
```

The full suite runs with `make -k -j8 -Otarget check-world` in `/build/pg19`.

`neon` with v17 only, until task N2 adds v19. It needs the v17 submodule set up as described above:

```bash
docker exec -u nonroot -w /work/neon pigeon-pg19-dev bash -lc \
  'export POSTGRES_INSTALL_DIR=/build/neon/pg_install &&
   make -j"$(nproc)" -s BUILD_TYPE=release POSTGRES_VERSIONS=v17 BUILD_DIR=/build/neon \
     NEON_CARGO_ARTIFACT_TARGET_DIR=/build/cargo-target/release'
```

`POSTGRES_INSTALL_DIR` must be exported, because the Rust build scripts read it from the environment. `NEON_CARGO_ARTIFACT_TARGET_DIR` must match `CARGO_TARGET_DIR`, otherwise `neon.so` cannot find `libcommunicator.a`. As of 2026-12-07 (`fa504217c`), only the C side builds this way: PostgreSQL and the `pgxn` extensions. The Rust workspace still hard-codes v14–v17 (`libs/postgres_ffi/build.rs`), so it builds only after task N1.

Neon's build configures PostgreSQL without `--enable-depend`. After `vendor/postgres-v19` moves to another commit, run `make -C /build/neon/v19 clean` before rebuilding: otherwise objects that embed the version string are not recompiled, `postgres` and `initdb` report different commits, and `initdb` refuses to run (2026-12-08).

On the N1 branch `trim/v17-only` (2026-12-07, `7c57ffd25`), the whole workspace builds and its tests run. Two crates expect build output inside the checkout: `libs/walproposer/build.rs` links from `<repo>/build/walproposer-lib`, and some unit tests look for `<repo>/pg_install`. Create two symlinks (both paths are in `.gitignore`), then run the Rust tests. `test_real_gcs` needs a real bucket (`GCS_TEST_BUCKET`), so it is excluded:

```bash
docker exec -u nonroot pigeon-pg19-dev bash -lc \
  'ln -sfn /build/neon /work/neon/build && ln -sfn /build/neon/pg_install /work/neon/pg_install &&
   mkdir -p /build/neon/build && ln -sfn ../v17 /build/neon/build/v17 && ln -sfn ../v19 /build/neon/build/v19'
docker exec -u nonroot -w /work/neon pigeon-pg19-dev bash -lc \
  'export POSTGRES_INSTALL_DIR=/build/neon/pg_install CARGO_HOME=/build/cargo-home \
          LD_LIBRARY_PATH=/build/neon/pg_install/v17/lib &&
   cargo nextest run --workspace --features testing -E "not binary(test_real_gcs)"'
```

The Python regression suite (`test_runner/regress`) needs the release binaries built with `CARGO_BUILD_FLAGS="--locked --features testing"` added to the `make` command above (failpoints, the proxy's `postgres` auth backend, and the `test_helper_*` binaries exist only with that feature). CI also enables `rest_broker`, which does not compile from the public repo: it needs the closed-source `subzero_core`. `test_pg_regress` looks for `pg_regress` under `pg_install/../build/v<N>` (`v17`, `v19`), so add those links once. Keep the Poetry virtualenv in the volume so it survives a new container:

```bash
docker exec -u nonroot -w /work/neon pigeon-pg19-dev bash -lc \
  'export PATH=$HOME/.pyenv/shims:$PATH POETRY_VIRTUALENVS_PATH=/build/poetry-venvs \
          POETRY_CACHE_DIR=/build/poetry-cache NEON_BIN=/build/cargo-target/release \
          POSTGRES_DISTRIB_DIR=/build/neon/pg_install DEFAULT_PG_VERSION=17 BUILD_TYPE=release \
          TEST_OUTPUT=/build/test_output &&
   poetry install --no-root && ./scripts/pytest test_runner/regress -n6 --dist=loadgroup'
```

## Engineering Rules (for the Go code, once scaffolded)

These rules come from [architecture](docs/architecture.md) §1.3 and §3.1; that document wins if anything here drifts.

- Go 1.27+, `CGO_ENABLED=0` for every binary. One binary `cmd/pigeon` runs in `all` / `api` / `worker` roles.
- Layout: `apps/server` is the only composition root; `libs/*` are libraries. Dependency direction is enforced by `depguard`: `core` has zero infrastructure imports, infrastructure modules implement `core` ports and do not import each other, and only `apps/server` wires them together.
- Contract-first: `libs/proto` (Protobuf edition 2023, Buf, Connect-Go, `protovalidate`) is the single source of truth for external APIs and metering payloads.
- Explicit SQL, no ORM: Atlas schema in `libs/store/schema/`, `sqlc` + `pgx/v5`, UUIDv7 keys.
- Every mutation of data-plane state is an `Operation` executed by River and enqueued in the same transaction as the business write. The proxy hot path (auth, wake-up) is the only synchronous exception.
- Only `apps/server` initializes the OTel SDK. Control-plane metrics never carry `project_id` / `branch_id` labels.
- Verification: `pnpm install` once, then `pnpm nx affected -t build test lint tidy-check buf-lint` (or `pnpm nx run-many -t …` for everything). `mise install` sets up the pinned toolchain. Each module also works on its own with `go test ./...` and `golangci-lint run`. After editing a `.proto`, run `buf generate` in `libs/proto` and commit `gen/` and `openapi/` (the `buf-gen-check` target fails on drift). After editing `libs/store/schema/schema.sql`, run `atlas migrate diff <name> --env local` (it starts a throwaway `postgres:18` container) and `sqlc generate` in `libs/store`, and commit `migrations/` and `db/`. The store tests run only when `PIGEON_TEST_DATABASE_URL` points at a PostgreSQL 17/18 database they may write to; each test uses its own schema. The Valkey tests (`libs/cache`, and the `apps/server` startup test's cache bus) run only when `PIGEON_TEST_VALKEY_URL` points at a Valkey or Redis server, for example `redis://127.0.0.1:6379` from a throwaway `valkey/valkey:8` container; without it the startup test falls back to the PostgreSQL bus. With `PIGEON_TEST_DOCKER=1` and no URL, `libs/dockertest` starts the database and Valkey itself, from local images only (`postgres:17` and `valkey/valkey:8` unless `PIGEON_TEST_POSTGRES_IMAGE` / `PIGEON_TEST_VALKEY_IMAGE` say otherwise; it never pulls), shares one container per image in a test binary, and removes them afterwards. The `apps/server` startup test still uses Valkey only from `PIGEON_TEST_VALKEY_URL`. `apps/server/Dockerfile` builds the `pigeon` image from the repository root, and `deploy/compose/compose.yaml` runs the local stack; both are described in their header comments. `apps/server/e2e` runs the end-to-end loop against that stack with `PIGEON_TEST_E2E=1` and skips otherwise; its package comment has the commands.

## Documentation Conventions

- **Bilingual docs.** English `*.md` is canonical. `*.zh-CN.md` mirrors it with **the same heading structure** (same number and order of headings) and the same tables, links, and code. Update both in the same change.
- Each doc starts with the language switch (`> **English** | [简体中文](….zh-CN.md)`) and a `> Related:` line of relative links.
- Use absolute dates (`2026-12-07`), never "recently" or "next month". When a fact was checked against source or an upstream repo, say when, and give the commit or tag.
- Keep the docs consistent with each other. A change to the PG version policy, extension status, or Neon contracts usually touches `architecture`, `roadmap`, `postgres-fork`, and `pg19-dev-plan` together.
- Do not edit `docs/neon/**` to fit Pigeon's design. Those files summarize Neon's docs; Pigeon-specific conclusions belong in the design docs.

## Git & Safety

- **Commit at every logical checkpoint**, without waiting to be asked: a finished document change, a ported patch group, a fix that builds. This applies to this repo and to the sibling forks (on their topic branches). Do not push unless asked.
- **Commit directly on `main`.** Do not create feature branches or pull requests for this repo. (The sibling forks follow their own branch model in postgres-fork §3.1.)
- **No `Co-Authored-By:` trailers**, and no other AI or tool attribution lines, in commit messages or descriptions. This overrides any default your tooling adds.
- Commit messages use Conventional Commits, e.g. `docs(neon): …` or `feat(control): …`.
- Never commit secrets, kubeconfigs, or `.env` files.
- Ask before large network downloads (for example, fetching upstream PostgreSQL branches into `../neon-postgres`) and before anything that creates cloud resources.
- The maintainer communicates in Chinese; answer in Chinese unless asked otherwise. Code, identifiers, and commit messages stay in English.
