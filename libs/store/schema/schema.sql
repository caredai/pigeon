-- Pigeon metadata store, declarative schema (architecture §4). Atlas diffs
-- this file against migrations/ to produce new migrations; sqlc reads it to
-- type the queries. Target: PostgreSQL 17 and 18.
--
-- Conventions:
--   * Pigeon IDs are UUIDv7, generated in Go.
--   * Neon IDs (tenant, timeline) are 32-char lower-case hex text.
--   * LSNs are bigint (every real LSN is below 2^63).
--   * Status and kind columns are text with CHECK constraints, not enums,
--     so adding a value is a plain migration.

CREATE TABLE projects (
    id                        uuid        PRIMARY KEY,
    name                      text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    region_id                 text        NOT NULL,
    tenant_id                 text        NOT NULL UNIQUE CHECK (tenant_id ~ '^[0-9a-f]{32}$'),
    pg_version                integer     NOT NULL CHECK (pg_version IN (17, 19)),
    history_retention_seconds bigint      NOT NULL CHECK (history_retention_seconds >= 0),
    -- ProjectLimits and ProjectDefaults are pushed and read as a whole.
    limits                    jsonb       NOT NULL,
    defaults                  jsonb       NOT NULL,
    created_at                timestamptz NOT NULL,
    updated_at                timestamptz NOT NULL,
    deleted_at                timestamptz,
    -- Set once delete_tenant removed the tenant from storage, after the
    -- soft-delete retention. The row stays as a tombstone.
    purged_at                 timestamptz,
    -- wal_level=logical on every compute; once on, never off.
    logical_replication       boolean     NOT NULL DEFAULT false,
    protected_child_passwords boolean     NOT NULL DEFAULT false,
    -- core.MaintenanceWindow ({"weekdays", "start", "end"}); NULL uses the
    -- server's default window.
    maintenance_window        jsonb,
    -- Start of the window in which maintenance restarts computes, set once
    -- notice was given.
    maintenance_scheduled_for timestamptz,
    -- Authenticated caller that created the project (JWT principal; empty
    -- for projects created with the static API key).
    owner_principal           text        NOT NULL DEFAULT '',
    -- Latest metered storage total across the project's timelines and
    -- snapshots (bytes), updated by usage_aggregator for storage_quota_bytes
    -- enforcement.
    storage_used_bytes        bigint      NOT NULL DEFAULT 0 CHECK (storage_used_bytes >= 0),
    -- Per-project shared_preload_libraries (after neon); NULL uses the
    -- server's default --preload-libraries.
    preload_libraries         text[],
    -- Per-project cron.database_name GUC; empty uses the extension default.
    cron_database_name        text        NOT NULL DEFAULT '',
    CONSTRAINT projects_purged_check CHECK (purged_at IS NULL OR deleted_at IS NOT NULL)
);

-- The purge sweep scans soft-deleted projects whose tenant still exists.
CREATE INDEX projects_purge_idx ON projects (deleted_at) WHERE deleted_at IS NOT NULL AND purged_at IS NULL;
-- Per-principal listing filters live/deleted projects by owner.
CREATE INDEX projects_owner_idx ON projects (owner_principal, id) WHERE owner_principal <> '';

-- Immutable storage objects. A branch points at its current timeline;
-- restores create a new timeline and swap the pointer.
CREATE TABLE timelines (
    timeline_id          text        PRIMARY KEY CHECK (timeline_id ~ '^[0-9a-f]{32}$'),
    project_id           uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    ancestor_timeline_id text        REFERENCES timelines (timeline_id),
    ancestor_lsn         bigint      CHECK (ancestor_lsn >= 0),
    archived             boolean     NOT NULL DEFAULT false,
    -- The snapshot a restore from a snapshot created the timeline from;
    -- kept after the timeline is detached from the snapshot's.
    source_snapshot_id   uuid,
    -- creating: recorded, not yet created in storage; ready: created by
    -- the create_timeline Operation. deleted_at marks it gone from storage.
    state                text        NOT NULL DEFAULT 'creating' CHECK (state IN ('creating', 'ready')),
    -- Set on restored timelines (and after 40h idle slot GC) so the next
    -- primary compute drops inherited/stale logical replication slots.
    drop_slots_pending   boolean     NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL,
    deleted_at           timestamptz,
    CHECK ((ancestor_timeline_id IS NULL) = (ancestor_lsn IS NULL))
);

CREATE INDEX timelines_project_idx ON timelines (project_id);
CREATE INDEX timelines_ancestor_idx ON timelines (ancestor_timeline_id) WHERE ancestor_timeline_id IS NOT NULL;
-- The orphan sweep scans the timelines not deleted yet by age.
CREATE INDEX timelines_live_idx ON timelines (created_at) WHERE deleted_at IS NULL;

CREATE TABLE branches (
    id                  uuid        PRIMARY KEY,
    project_id          uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                text        NOT NULL CHECK (length(name) BETWEEN 1 AND 256),
    kind                text        NOT NULL CHECK (kind IN ('standard', 'schema_only', 'backup', 'anonymized')),
    parent_id           uuid        REFERENCES branches (id),
    current_timeline_id text        NOT NULL REFERENCES timelines (timeline_id),
    is_default          boolean     NOT NULL DEFAULT false,
    protected           boolean     NOT NULL DEFAULT false,
    archived            boolean     NOT NULL DEFAULT false,
    expires_at          timestamptz,
    ttl_seconds         bigint      CHECK (ttl_seconds > 0 AND ttl_seconds <= 2592000),
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    deleted_at          timestamptz,
    -- When the branch last got a snapshot's data (a restore from a
    -- snapshot): its children cannot be reset from it during the snapshot
    -- restore cooldown (architecture §4.1).
    snapshot_restored_at timestamptz,
    CHECK ((expires_at IS NULL) = (ttl_seconds IS NULL)),
    CHECK (NOT (expires_at IS NOT NULL AND (is_default OR protected))),
    CHECK (kind <> 'schema_only' OR parent_id IS NULL)
);

CREATE UNIQUE INDEX branches_name_idx ON branches (project_id, name) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX branches_default_idx ON branches (project_id) WHERE is_default AND deleted_at IS NULL;
CREATE INDEX branches_parent_idx ON branches (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX branches_expiry_idx ON branches (expires_at) WHERE expires_at IS NOT NULL AND deleted_at IS NULL;
-- Which branches a timeline is current on (the orphan sweep).
CREATE INDEX branches_timeline_idx ON branches (current_timeline_id);

CREATE TABLE endpoints (
    id                      text             PRIMARY KEY CHECK (id ~ '^ep-[a-z0-9-]+$' AND length(id) <= 56),
    project_id              uuid             NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    branch_id               uuid             NOT NULL REFERENCES branches (id),
    type                    text             NOT NULL CHECK (type IN ('read_write', 'read_only')),
    min_cu                  double precision NOT NULL CHECK (min_cu > 0),
    max_cu                  double precision NOT NULL CHECK (max_cu >= min_cu),
    suspend_timeout_seconds bigint           NOT NULL CHECK (suspend_timeout_seconds >= -1),
    -- Allowlisted user pg_settings, name → value.
    pg_settings             jsonb            NOT NULL DEFAULT '{}',
    state                   text             NOT NULL CHECK (state IN ('init', 'starting', 'active', 'suspending', 'idle', 'restarting', 'failed')),
    generation              bigint           NOT NULL DEFAULT 0,
    compute_id              text,
    image_version           text,
    last_started_at         timestamptz,
    created_at              timestamptz      NOT NULL,
    updated_at              timestamptz      NOT NULL,
    deleted_at              timestamptz
);

CREATE UNIQUE INDEX endpoints_primary_idx ON endpoints (branch_id) WHERE type = 'read_write' AND deleted_at IS NULL;
CREATE UNIQUE INDEX endpoints_compute_idx ON endpoints (compute_id) WHERE compute_id IS NOT NULL;
CREATE INDEX endpoints_project_idx ON endpoints (project_id) WHERE deleted_at IS NULL;
-- The scale-to-zero worker scans running computes.
CREATE INDEX endpoints_running_idx ON endpoints (state) WHERE state IN ('starting', 'active', 'restarting', 'suspending');
-- A failed compute keeps its compute_id because its VM may still exist; the
-- reaper scans these and moves them through suspending to idle.
CREATE INDEX endpoints_failed_idx ON endpoints (updated_at) WHERE state = 'failed';

-- Branch-scoped roles. Only SCRAM-SHA-256 verifiers are stored. A deleted
-- role keeps its row as a tombstone (deleted_at): every spec sent to the
-- branch's primary carries it as a delete_role delta operation, so the role
-- is dropped even if no compute ran when it was deleted. Creating the name
-- again clears the tombstone.
CREATE TABLE roles (
    branch_id      uuid        NOT NULL REFERENCES branches (id) ON DELETE CASCADE,
    name           text        NOT NULL CHECK (length(name) BETWEEN 1 AND 63),
    scram_verifier text        NOT NULL CHECK (scram_verifier LIKE 'SCRAM-SHA-256$%'),
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    deleted_at     timestamptz,
    PRIMARY KEY (branch_id, name)
);

-- Databases are tombstoned like roles (delete_db delta operations).
CREATE TABLE databases (
    branch_id  uuid        NOT NULL,
    name       text        NOT NULL CHECK (length(name) BETWEEN 1 AND 63),
    owner_name text        NOT NULL,
    created_at timestamptz NOT NULL,
    deleted_at timestamptz,
    PRIMARY KEY (branch_id, name),
    FOREIGN KEY (branch_id, owner_name) REFERENCES roles (branch_id, name) ON DELETE RESTRICT
);

-- pattern is a Neon proxy allowed_ips entry: a single address, an a-b
-- range, or a CIDR. cidr cannot hold ranges; the application validates the
-- text with pgident.ParseIPPattern before it writes it.
CREATE TABLE ip_allow_rules (
    project_id               uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    pattern                  text        NOT NULL CHECK (length(pattern) BETWEEN 1 AND 100),
    protected_branches_only  boolean     NOT NULL DEFAULT false,
    created_at               timestamptz NOT NULL,
    PRIMARY KEY (project_id, pattern)
);

-- Where a project's tenant telemetry goes (architecture §4.6): an OTLP/HTTP
-- base URL and the headers sent with it. The header values are secrets:
-- sealed_headers is their JSON object under Pigeon's envelope encryption,
-- with the project ID as associated data; header_names lists the names
-- for display.
CREATE TABLE project_telemetry_exports (
    project_id     uuid        PRIMARY KEY REFERENCES projects (id) ON DELETE CASCADE,
    otlp_endpoint  text        NOT NULL CHECK (length(otlp_endpoint) BETWEEN 1 AND 2048),
    protocol       text        NOT NULL DEFAULT 'otlp_http' CHECK (protocol IN ('otlp_http', 'otlp_grpc', 'datadog')),
    header_names        text[]      NOT NULL DEFAULT '{}',
    sealed_headers      bytea,
    resource_attributes jsonb       NOT NULL DEFAULT '{}'::jsonb,
    metrics             boolean     NOT NULL,
    logs           boolean     NOT NULL,
    created_at     timestamptz NOT NULL,
    updated_at     timestamptz NOT NULL,
    CHECK (metrics OR logs)
);

-- A branch's managed Data API (architecture §4.7): one PostgREST serving
-- one database, run by the apply_data_api Operation. A disabled one stays
-- so later specs drop its login roles. The sealed passwords are those of
-- the authenticator and of Pigeon's internal admin role, under Pigeon's
-- envelope encryption with the branch and role as associated data.
CREATE TABLE data_apis (
    branch_id                     uuid        PRIMARY KEY REFERENCES branches (id) ON DELETE CASCADE,
    project_id                    uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    database                      text        NOT NULL,
    provider_name                 text        NOT NULL DEFAULT '',
    jwks_urls                     text[]      NOT NULL DEFAULT '{}',
    jwks                          bytea,
    jwt_audience                  text        NOT NULL DEFAULT '',
    jwt_audiences                 text[]      NOT NULL DEFAULT '{}',
    schemas                       text[]      NOT NULL CHECK (cardinality(schemas) > 0),
    anon_role                     text        NOT NULL,
    max_rows                      integer     NOT NULL DEFAULT 0 CHECK (max_rows >= 0),
    schema_auto_reload            boolean     NOT NULL DEFAULT false,
    status                        text        NOT NULL CHECK (status IN ('provisioning', 'ready', 'failed', 'disabled')),
    error                         text        NOT NULL DEFAULT '',
    generation                    bigint      NOT NULL,
    authenticator_verifier        text        NOT NULL,
    sealed_authenticator_password bytea       NOT NULL,
    admin_verifier                text        NOT NULL,
    sealed_admin_password         bytea       NOT NULL,
    created_at                    timestamptz NOT NULL,
    updated_at                    timestamptz NOT NULL,
    CHECK (cardinality(jwks_urls) > 0 OR jwks IS NOT NULL)
);

CREATE INDEX data_apis_project_idx ON data_apis (project_id);

-- Request deduplication for Idempotency-Key. Written in the same
-- transaction as the business write and its Operations.
CREATE TABLE idempotency_keys (
    principal    text        NOT NULL,
    key          text        NOT NULL CHECK (length(key) BETWEEN 1 AND 255),
    request_hash bytea       NOT NULL,
    response     bytea       NOT NULL,
    created_at   timestamptz NOT NULL,
    expires_at   timestamptz NOT NULL,
    PRIMARY KEY (principal, key)
);

CREATE INDEX idempotency_keys_expiry_idx ON idempotency_keys (expires_at);

-- Operations are also the audit log, so they keep no foreign keys to
-- branches or endpoints that may be deleted. depends_on is an earlier
-- Operation of the same request whose failure makes this one pointless:
-- the job runner skips it if that Operation failed or was cancelled.
CREATE TABLE operations (
    id          uuid        PRIMARY KEY,
    project_id  uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    branch_id   uuid,
    endpoint_id text,
    action      text        NOT NULL,
    status      text        NOT NULL CHECK (status IN ('scheduling', 'running', 'finished', 'skipped', 'failed', 'error', 'cancelling', 'cancelled')),
    error       text        NOT NULL DEFAULT '',
    attempt     integer     NOT NULL DEFAULT 0,
    depends_on  uuid        REFERENCES operations (id) ON DELETE CASCADE CHECK (depends_on < id),
    created_at  timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL
);

CREATE INDEX operations_project_idx ON operations (project_id, id DESC);
-- Lock checks look only at unfinished Operations.
CREATE INDEX operations_unfinished_idx ON operations (project_id, branch_id)
    WHERE status IN ('scheduling', 'running', 'error', 'cancelling');
-- The stuck-operation sweep scans unfinished Operations by age.
CREATE INDEX operations_stale_idx ON operations (updated_at)
    WHERE status IN ('scheduling', 'running', 'error', 'cancelling');

-- A restore of a branch (restore_branch Operation): the timeline it creates
-- and the one it replaces. The Operation swaps the branch onto
-- new_timeline_id once storage has created it. With a backup branch, that
-- branch keeps old_timeline_id; without one, the branch's delete_timeline
-- Operation deletes old_timeline_id after the swap, and the orphan sweep
-- finds the timelines of failed restores through this table.
CREATE TABLE branch_restores (
    operation_id       uuid        PRIMARY KEY REFERENCES operations (id) ON DELETE CASCADE,
    project_id         uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    branch_id          uuid        NOT NULL REFERENCES branches (id),
    source_branch_id   uuid        REFERENCES branches (id),
    old_timeline_id    text        NOT NULL REFERENCES timelines (timeline_id),
    new_timeline_id    text        NOT NULL UNIQUE REFERENCES timelines (timeline_id),
    backup_branch_id   uuid,
    backup_branch_name text        CHECK (length(backup_branch_name) BETWEEN 1 AND 256),
    created_at         timestamptz NOT NULL,
    -- A restore from a snapshot has no source branch.
    source_snapshot_id uuid,
    CHECK ((backup_branch_id IS NULL) = (backup_branch_name IS NULL)),
    CHECK ((source_branch_id IS NULL) <> (source_snapshot_id IS NULL))
);

CREATE INDEX branch_restores_branch_idx ON branch_restores (branch_id);
CREATE INDEX branch_restores_old_timeline_idx ON branch_restores (old_timeline_id);

-- Snapshots (architecture §4.1): a point of a root branch kept on its own
-- timeline, which branches from the source branch's timeline at the
-- snapshot's LSN (timelines.ancestor_lsn) and is archived in storage. The
-- snapshot outlives its source branch. Deleting it sets deleted_at; its
-- timeline is then an orphan owned by the source branch, deleted by the
-- delete_snapshot Operation or the orphan sweep.
CREATE TABLE snapshots (
    id                  uuid        PRIMARY KEY,
    project_id          uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                text        NOT NULL CHECK (length(name) BETWEEN 1 AND 256),
    source_branch_id    uuid        NOT NULL REFERENCES branches (id),
    timeline_id         text        NOT NULL UNIQUE REFERENCES timelines (timeline_id),
    source_timestamp    timestamptz,
    -- The backup schedule that took it; NULL for a manual snapshot.
    frequency           text        CHECK (frequency IN ('daily', 'weekly', 'monthly')),
    expires_at          timestamptz,
    operation_id        uuid        NOT NULL UNIQUE REFERENCES operations (id) ON DELETE CASCADE,
    delete_operation_id uuid        UNIQUE REFERENCES operations (id) ON DELETE CASCADE,
    created_at          timestamptz NOT NULL,
    updated_at          timestamptz NOT NULL,
    deleted_at          timestamptz,
    -- The logical size of its timeline, read by create_snapshot before it
    -- archives the timeline; reported as snapshot_storage_bytes. NULL
    -- while unknown (not read yet, or storage did not answer).
    logical_size        bigint      CHECK (logical_size >= 0),
    -- Incremental bytes of a scheduled snapshot relative to the prior
    -- scheduled snapshot (or parent); when set, metered instead of full
    -- logical_size.
    incremental_size    bigint      CHECK (incremental_size >= 0)
);

CREATE INDEX snapshots_project_idx ON snapshots (project_id) WHERE deleted_at IS NULL;
-- The snapshot expiry scans live snapshots by expiry.
CREATE INDEX snapshots_expiry_idx ON snapshots (expires_at) WHERE expires_at IS NOT NULL AND deleted_at IS NULL;
-- Owners of deleted snapshots' timelines (the orphan sweep).
CREATE INDEX snapshots_deleted_timeline_idx ON snapshots (timeline_id) WHERE deleted_at IS NOT NULL;

ALTER TABLE timelines ADD CONSTRAINT timelines_source_snapshot_fk
    FOREIGN KEY (source_snapshot_id) REFERENCES snapshots (id);
ALTER TABLE branch_restores ADD CONSTRAINT branch_restores_source_snapshot_fk
    FOREIGN KEY (source_snapshot_id) REFERENCES snapshots (id);

-- Backup schedules (architecture §4.1): per root branch, at most one entry
-- per frequency. The scheduler takes a snapshot of the branch's head at
-- next_at, expiring retention_seconds later, and moves next_at to the
-- next slot.
CREATE TABLE backup_schedules (
    branch_id         uuid        NOT NULL REFERENCES branches (id) ON DELETE CASCADE,
    project_id        uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    frequency         text        NOT NULL CHECK (frequency IN ('daily', 'weekly', 'monthly')),
    hour              smallint    NOT NULL CHECK (hour BETWEEN 0 AND 23),
    weekday           smallint    NOT NULL DEFAULT 0 CHECK (weekday BETWEEN 0 AND 7),
    day_of_month      smallint    NOT NULL DEFAULT 0 CHECK (day_of_month BETWEEN 0 AND 28),
    retention_seconds bigint      NOT NULL CHECK (retention_seconds BETWEEN 3600 AND 31622400),
    next_at           timestamptz NOT NULL,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    PRIMARY KEY (branch_id, frequency),
    CHECK ((frequency = 'weekly') = (weekday > 0)),
    CHECK ((frequency = 'monthly') = (day_of_month > 0))
);

CREATE INDEX backup_schedules_next_idx ON backup_schedules (next_at);

-- Schema-only branches (architecture §4.1): the state of each one's
-- create_schema_only_branch Operation, which dumps the source branch's
-- schema through a read-only compute at source_lsn and loads it into a
-- primary on the branch's own (bootstrap) timeline. role_verifier is the
-- SCRAM verifier of the internal restore role, cleared when the copy
-- finishes.
CREATE TABLE schema_branch_copies (
    branch_id          uuid        PRIMARY KEY REFERENCES branches (id) ON DELETE CASCADE,
    operation_id       uuid        NOT NULL UNIQUE REFERENCES operations (id) ON DELETE CASCADE,
    project_id         uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    source_branch_id   uuid        NOT NULL REFERENCES branches (id),
    source_timeline_id text        REFERENCES timelines (timeline_id),
    source_lsn         bigint      CHECK (source_lsn > 0),
    source_compute_id  text        UNIQUE,
    target_compute_id  text        UNIQUE,
    role_verifier      text,
    load_started_at    timestamptz,
    loaded_at          timestamptz,
    finished_at        timestamptz,
    created_at         timestamptz NOT NULL,
    CHECK ((source_timeline_id IS NULL) = (source_lsn IS NULL))
);

CREATE INDEX schema_branch_copies_source_idx ON schema_branch_copies (source_branch_id);

-- Anonymized branches (architecture §4.1): the static masking state of
-- each one. rules is the JSON array of core.MaskingRule; rules_pending
-- says the API replaced it since the last masking run. compute_id is the
-- temporary compute of the running initialize_anonymized_branch or
-- anonymize_branch step and role_verifier the SCRAM verifier of the
-- internal role on it, both cleared when the step ends. masked_lsn is
-- the WAL flush LSN of the masking compute when the last successful
-- masking run ended: the branch's history from there on holds only
-- masked data.
CREATE TABLE branch_anonymizations (
    branch_id         uuid        PRIMARY KEY REFERENCES branches (id) ON DELETE CASCADE,
    project_id        uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    source_branch_id  uuid        NOT NULL REFERENCES branches (id),
    state             text        NOT NULL CHECK (state IN ('created', 'initialized', 'initialization_error', 'anonymizing', 'anonymized', 'error')),
    status_message    text        NOT NULL DEFAULT '',
    failed_at         timestamptz,
    rules             jsonb       NOT NULL DEFAULT '[]',
    rules_pending     boolean     NOT NULL DEFAULT false,
    init_operation_id uuid        NOT NULL UNIQUE REFERENCES operations (id) ON DELETE CASCADE,
    operation_id      uuid        REFERENCES operations (id) ON DELETE SET NULL,
    compute_id        text        UNIQUE,
    role_verifier     text,
    started_at        timestamptz,
    anonymized_at     timestamptz,
    masked_lsn        bigint      CHECK (masked_lsn > 0),
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    CHECK ((failed_at IS NOT NULL) = (state IN ('initialization_error', 'error'))),
    CHECK (jsonb_typeof(rules) = 'array')
);

CREATE INDEX branch_anonymizations_source_idx ON branch_anonymizations (source_branch_id);

-- Time Travel computes (architecture §4.4): read-only computes at a fixed
-- LSN of an endpoint's branch, started for proxy connections with neon_lsn
-- or neon_timestamp and stopped after a short idle period. A row lives as
-- long as its compute may run; the reaper deletes it after stopping it.
CREATE TABLE time_travel_computes (
    compute_id  text        PRIMARY KEY,
    endpoint_id text        NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    project_id  uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    branch_id   uuid        NOT NULL REFERENCES branches (id) ON DELETE CASCADE,
    timeline_id text        NOT NULL REFERENCES timelines (timeline_id) ON DELETE CASCADE,
    lsn         bigint      NOT NULL CHECK (lsn > 0),
    runtime_key text        NOT NULL UNIQUE,
    created_at  timestamptz NOT NULL,
    UNIQUE (endpoint_id, timeline_id, lsn)
);

CREATE INDEX time_travel_computes_created_idx ON time_travel_computes (created_at);

-- Compute start/suspend/CU events, kept so metering can replay history.
CREATE TABLE compute_events (
    id          uuid             PRIMARY KEY,
    project_id  uuid             NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    branch_id   uuid             NOT NULL,
    endpoint_id text             NOT NULL,
    compute_id  text             NOT NULL,
    kind        text             NOT NULL CHECK (kind IN ('start', 'suspend', 'cu_change')),
    cu          double precision CHECK (cu > 0),
    at          timestamptz      NOT NULL
);

CREATE INDEX compute_events_project_idx ON compute_events (project_id, at);

-- Where storage_controller attached each tenant shard (notify-attach,
-- architecture §5.1). Keyed by tenant, not project: storage may report a
-- tenant before or after Pigeon knows it. Each notification replaces all
-- rows of its tenant, so the per-tenant columns repeat on every row.
CREATE TABLE tenant_shards (
    tenant_id      text        NOT NULL CHECK (tenant_id ~ '^[0-9a-f]{32}$'),
    shard_number   smallint    NOT NULL CHECK (shard_number >= 0 AND shard_number < 256),
    -- 0: unsharded (one shard, number 0).
    shard_count    smallint    NOT NULL CHECK (shard_count = 0 OR shard_count BETWEEN 2 AND 255),
    stripe_size    bigint      NOT NULL CHECK (stripe_size >= 0 AND stripe_size < 4294967296),
    node_id        bigint      NOT NULL CHECK (node_id > 0),
    pageserver_url text        NOT NULL,
    preferred_az   text        NOT NULL DEFAULT '',
    updated_at     timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, shard_number),
    CONSTRAINT tenant_shards_number_check CHECK (shard_number < greatest(shard_count, 1))
);

-- The safekeepers of each timeline and their membership generation
-- (notify-safekeepers, architecture §5.1). Keyed by timeline, not branch,
-- and without a foreign key, like tenant_shards. Each notification with a
-- newer generation replaces all rows of its timeline.
CREATE TABLE timeline_safekeepers (
    timeline_id text        NOT NULL CHECK (timeline_id ~ '^[0-9a-f]{32}$'),
    node_id     bigint      NOT NULL CHECK (node_id > 0),
    tenant_id   text        NOT NULL CHECK (tenant_id ~ '^[0-9a-f]{32}$'),
    generation  bigint      NOT NULL CHECK (generation > 0 AND generation < 4294967296),
    -- host:port of the safekeeper's libpq listener for computes.
    addr        text        NOT NULL CHECK (addr <> ''),
    updated_at  timestamptz NOT NULL,
    PRIMARY KEY (timeline_id, node_id)
);

-- PurgeProject forgets a tenant's timelines.
CREATE INDEX timeline_safekeepers_tenant_idx ON timeline_safekeepers (tenant_id);

-- Usage pushed by the pageserver, the proxy and the autoscaler-agent
-- (architecture §5.1 item 6), resolved to a project at insert. Each source
-- drops a batch it could not deliver and may resend one it could, so a
-- sample is stored once per (source, idempotency_key). The aggregator
-- counts samples in receipt order and marks them; aggregated samples are
-- purged after the metering retention.
CREATE TABLE usage_samples (
    id              bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source          text        NOT NULL CHECK (source IN ('pageserver', 'proxy', 'autoscaler')),
    idempotency_key text        NOT NULL CHECK (idempotency_key <> ''),
    metric          text        NOT NULL,
    -- No foreign keys: usage outlives a purged project's rows only as
    -- long as the retention, and a sample must not block a purge.
    project_id      uuid        NOT NULL,
    branch_id       uuid,
    endpoint_id     text,
    timeline_id     text        CHECK (timeline_id ~ '^[0-9a-f]{32}$'),
    -- NULL for absolute metrics; at is then the time of the value.
    start_time      timestamptz,
    at              timestamptz NOT NULL,
    value           bigint      NOT NULL CHECK (value >= 0),
    received_at     timestamptz NOT NULL,
    aggregated_at   timestamptz,
    UNIQUE (source, idempotency_key)
);

CREATE INDEX usage_samples_pending_idx ON usage_samples (id) WHERE aggregated_at IS NULL;
CREATE INDEX usage_samples_aggregated_idx ON usage_samples (aggregated_at) WHERE aggregated_at IS NOT NULL;

-- Outbound Standard Webhooks messages (architecture §5.2 item 4), written
-- in the transaction that produced them and delivered by the webhook
-- sender. body is the exact payload that is signed.
CREATE TABLE webhook_messages (
    id              uuid        PRIMARY KEY,
    type            text        NOT NULL CHECK (type <> ''),
    body            bytea       NOT NULL,
    created_at      timestamptz NOT NULL,
    status          text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'abandoned')),
    attempts        integer     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL,
    finished_at     timestamptz,
    last_error      text        NOT NULL DEFAULT '',
    CHECK ((status = 'pending') = (finished_at IS NULL))
);

CREATE INDEX webhook_messages_pending_idx ON webhook_messages (created_at, id) WHERE status = 'pending';
CREATE INDEX webhook_messages_finished_idx ON webhook_messages (finished_at) WHERE finished_at IS NOT NULL;
