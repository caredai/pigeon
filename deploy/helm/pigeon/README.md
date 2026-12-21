# pigeon Helm chart

Pigeon's control plane on Kubernetes: the `pigeon` binary as two
Deployments, one per role (`api`, `worker`), with the NeonVM compute runtime.
The Neon data plane it drives comes from the sibling chart
[`deploy/helm/neon`](../neon/README.md). Design background:
[architecture](../../../docs/architecture.md) §5.1, §5.2 and §6.

Status 2026-12-08: `helm lint --strict` and `helm template` pass with the
default values, with `examples/values-production.yaml`, and with it plus
`examples/values-platform-auth.yaml` (the TLS and JWT values were rendered
and linted only, not installed); the rendered
manifests pass `kubectl apply --dry-run=server` on Kubernetes 1.31.6 (the
k3d NeonVM cluster built from `../neon-autoscaling`); the chart was
installed there with a throwaway PostgreSQL 17 (see "Validation").

## Contents

| Resource | Purpose |
| :--- | :--- |
| Deployment `<release>-api` | `pigeon serve --role api`: public API, data-plane hooks, metering ingestion |
| Deployment `<release>-worker` | `pigeon serve --role worker`: Operations (River), periodic sweeps, webhooks |
| Service `<release>-api` | Public API (Connect, gRPC, gRPC-Web, REST) on 8080, bearer `PIGEON_API_TOKEN` or platform JWT; with `api.tls.enabled` on its own TLS/mTLS port (8443); optional Ingress |
| Service `<release>-hooks` | Same api pods and port, cluster-internal: proxy `cplane-v1` (`/proxy/api/v1`), `compute_ctl` spec pull (`/compute/api/v2`), storage_controller hooks (`/storcon`) |
| Service `<release>-metering` | `--metering-addr` (8081): `/metering/v1/{pageserver,proxy,autoscaler/usage_events}`, unauthenticated |
| Service `<release>-metrics` | Headless, Prometheus `/metrics` of both roles (9464); optional ServiceMonitor |
| NetworkPolicy `<release>-api` | Admits the API/hooks port from anyone, the metering port only from the data plane |
| PodDisruptionBudgets | api `minAvailable: 1`, worker `maxUnavailable: 1` |
| HorizontalPodAutoscaler | Optional, api only (CPU) |
| ServiceAccount, Role, RoleBinding | `vm.neon.tech/virtualmachines` get/list/watch/create/patch/delete in `neonvm.namespace` (runtime `neonvm`; watch for the informer, patch for live resizes, 2026-12-08) |
| Role, RoleBinding `<release>-data-api` | With `dataAPI.enabled`: `apps/deployments` get/list/create/update/delete, `services` and `secrets` get/create/update/delete in `dataAPI.namespace` (the per-branch PostgREST) |
| ConfigMap + Job `<release>-migrate` | Helm pre-install/pre-upgrade hook: Atlas migrations, then River's |

## Prerequisites

- Kubernetes within version skew of 1.31, the neon-autoscaling baseline
  (architecture §6); the chart itself needs 1.30+ (`preStop.sleep`).
- NeonVM installed (CRD `virtualmachines.vm.neon.tech`), see the neon chart's
  README, and the namespace of the compute VMs (`neonvm.namespace`).
- A PostgreSQL 17 or 18 database for Pigeon's metadata (e.g. CloudNativePG),
  reachable from the cluster.
- An HA Valkey (see "Valkey").
- The Secret below.

## Secrets

Nothing secret goes into values. The pods read one existing Secret
(`secrets.existingSecret`, default `pigeon`) in the release namespace; the key
names are configurable under `secrets.keys`.

| Key (default) | Variable | Role | Content |
| :--- | :--- | :--- | :--- |
| `database-url` | `PIGEON_DATABASE_URL` | both, migrations | `postgres://user:password@host:5432/pigeon?sslmode=require` |
| `signing-key.pem` | file, `--signing-key-file` | both | Ed25519 private key, PKCS #8 PEM; the same key in every process |
| `api-token` | `PIGEON_API_TOKEN` | api (optional with `api.jwt.enabled`) | static bearer token of the public API |
| `proxy-token` | `PIGEON_PROXY_TOKEN` | api | equals the neon chart's `proxy-token` |
| `storcon-hook-token` | `PIGEON_STORCON_HOOK_TOKEN` | api, optional | equals the neon chart's `storcon-hook-token` (`--topology storcon`) |
| `webhook-secret` | `PIGEON_WEBHOOK_SECRET` | worker, optional | `whsec_<base64>` (with `config.webhook-url`) |
| `secrets-key` | `PIGEON_SECRETS_KEY` | both, optional | base64 of 32 random bytes; seals stored secrets such as tenant telemetry export headers (exports with headers are refused without it). Losing it loses those secrets |
| `valkey-url` | `PIGEON_VALKEY_URL` | both, optional | `redis://[user:password@]host:port`; without it the cache bus falls back to PostgreSQL `LISTEN/NOTIFY` |

Values are used verbatim, so create them without a trailing newline:

```bash
openssl genpkey -algorithm ed25519 -out signing-key.pem
kubectl -n pigeon create secret generic pigeon \
  --from-literal=database-url='postgres://pigeon:...@metadb-rw.pigeon:5432/pigeon?sslmode=require' \
  --from-file=signing-key.pem=signing-key.pem \
  --from-literal=api-token="$(openssl rand -hex 32)" \
  --from-literal=proxy-token="$(openssl rand -hex 32)" \
  --from-literal=storcon-hook-token="$(openssl rand -hex 32)" \
  --from-literal=webhook-secret="whsec_$(openssl rand -base64 32)" \
  --from-literal=secrets-key="$(openssl rand -base64 32)" \
  --from-literal=valkey-url='redis://:...@valkey-primary.valkey:6379'
```

The storage services' public key and tokens are derived from the same signing
key; the neon chart's README shows how (`pigeon token`).

## Configuration

Every flag of `pigeon serve` is set through `config` (both roles) and
`api.config` / `worker.config` (one role), keyed by the flag name:
`spec-url: …` becomes `PIGEON_SPEC_URL`, lists are joined with commas. The
chart derives `role`, `http-addr` (`:8080`), `runtime`, `neonvm-namespace`,
`signing-key-file`, `metering-addr` (api, with `metering.enabled`) and
`spec-url` (the hooks Service, which compute VMs reach); a key in `config`
overrides them. The binary validates the result per role and exits with the
missing settings (architecture §6, "Pigeon rollout and configuration");
`examples/values-production.yaml` sets what a storcon-driven region needs.
`pigeon serve --help` lists every flag.

The probes match what the server exposes: `startupProbe` and `livenessProbe`
on `GET /healthz`, `readinessProbe` on `GET /readyz`, which answers 503 until
the process is ready and again from SIGTERM on. The api pods sleep
`api.preStopSleepSeconds` before SIGTERM so endpoints drain first; the server
then has 30 s to finish requests and running Operations
(`terminationGracePeriodSeconds` 45).

## Migrations

`pigeon serve` does not migrate the metadata schema: it checks Atlas's
revision table and refuses to start while a migration it ships is missing
(`--skip-migration-check` overrides). Worker processes do apply River's
migrations at startup. With `migrations.enabled` (default) a Helm hook Job
runs before every install and upgrade:

1. `atlas migrate apply` (init container, `arigaio/atlas`) with the migration
   files shipped in the chart. `files/migrations` is a symlink to
   `libs/store/migrations`; Helm follows it when it loads or packages the
   chart, so a packaged chart carries the files of its commit. The ConfigMap
   holds them as `binaryData`, byte for byte, because `atlas.sum` hashes them.
2. `pigeon migrate`: River's tables, after the Atlas check.

Old pods keep running against the new schema until the rollout replaces them,
so a migration must stay compatible with the previous release. To migrate
outside Helm (GitOps tools that skip hooks, or a DBA-run change window), set
`migrations.enabled=false` and run the same two steps yourself before the
rollout.

## Valkey

Production needs Valkey (architecture §6): the proxies subscribe to Pigeon's
cache invalidations there, and api replicas invalidate each other's caches
through it. Neither Pigeon (`--valkey-url`) nor the Neon proxy
(`--redis-plain`) speaks the Sentinel protocol, so the HA setup must expose
one stable address that always points at the primary: a primary/replica
deployment with Sentinel and a primary Service that follows failover, or a
managed Valkey/Redis with a primary endpoint. This chart does not vendor or
depend on a Valkey chart (no `helm dependency build`, no chart download); run
it as its own release and put its URL into both Secrets. For example, with the
Bitnami `valkey` chart (check the value names of the chart version you use):

```yaml
# valkey-values.yaml
architecture: replication
auth:
  enabled: true
  existingSecret: valkey-auth
replica:
  replicaCount: 3
sentinel:
  enabled: true
  primaryService:
    enabled: true   # a Service that tracks the current primary
```

Failover drops the subscriptions; the proxies resubscribe, and the entries
cached meanwhile expire after their TTL (`--access-cache-ttl` on Pigeon's
side).

## Platform authentication

Upstream cloud platforms authenticate with short-lived JWTs over mTLS
(architecture §5.2 item 2); `examples/values-platform-auth.yaml` shows the
settings.

- `api.tls.enabled` moves the public API to its own port (`api.tls.port`,
  `--api-addr`) with the certificate of the `kubernetes.io/tls` Secret
  `api.tls.secretName`; the hooks stay plain HTTP on 8080, and the `api`
  Service (port name `https`), the Ingress backend and the NetworkPolicy
  (`httpFrom`) follow the new port. `api.tls.clientCA.secretName` adds
  client certificate verification against that CA bundle (`clientAuth`
  `require`, or `verify-if-given`). The Secrets are mounted as directories,
  so renewals (cert-manager) reach the pods, and Pigeon reloads changed
  files within 10 s. With mTLS, TLS has to reach the pods: use a
  LoadBalancer Service or an ingress with TLS passthrough.
- `api.jwt.enabled` accepts platform JWTs: the JWKS comes from
  `api.jwt.jwksUrl` (https) or a ConfigMap (`api.jwt.jwksConfigMap`), and
  tokens must carry `iss` = `issuer`, `aud` containing `audience`,
  `region_id` = `config.region-id`, `sub`, and `iat`/`exp` at most `maxTTL`
  apart; `requireCertBinding` also requires `cnf."x5t#S256"` of the client
  certificate. The `api-token` key of the Secret becomes optional; if it is
  present, the static key keeps working next to the JWTs.

## Metering and the NetworkPolicy

With `metering.enabled` the api role serves usage ingestion on its own port
(8081) for the pageserver, the proxy and the autoscaler-agent. None of them
sends credentials (architecture §5.1 item 6), so the NetworkPolicy admits
that port only from `networkPolicy.meteringFrom`: by default pods labeled
`app.kubernetes.io/component` `pageserver` or `proxy` in namespace `neon`
(the neon chart) and the upstream `autoscaler-agent` DaemonSet pods
(`name: autoscaler-agent`) in `kube-system`. Adjust it when the neon release
lives elsewhere. Because a selected pod denies every port no rule admits,
the policy also admits the API/hooks port (`httpFrom`, default anyone: every
request is authenticated) and the metrics port (`metricsFrom`, default
anyone). It needs a CNI that enforces NetworkPolicy. The neon chart's
`pigeon.meteringURL` must name the `<release>-metering` Service.

## Tenant telemetry

Projects export their computes' metrics and Postgres logs to their own
OTLP/HTTP receivers (`TelemetryService`, architecture §4.6). The worker
scrapes the computes' exporters every `tenantTelemetry.metricsInterval`
(default `1m`, `0s` turns it off). With `tenantTelemetry.logs.enabled` (needs
`runtime: neonvm`), the worker pods also run a syslog receiver behind Service
`<fullname>-logs` on `tenantTelemetry.logs.port` (default 10514), and computes
of projects that export logs forward their Postgres log there
(`logs_export_host`). The stream is plain TCP without credentials, so the
receiver accepts only the addresses of running computes whose project exports
logs; the compute VMs must be able to reach the worker pods on that port.

The worker calls the tenants' receivers on the internet: it needs egress to
them, and it refuses private, loopback and link-local addresses and plain
http.

## Data API

With `dataAPI.enabled` (needs `runtime: neonvm` and `secrets.keys.secretsKey`),
a branch that enables the Data API (`DataAPIService`, architecture §4.7) gets
a PostgREST Deployment, Service and Secret named `data-api-<branch_id>` in
`dataAPI.namespace` (default: the VMs' namespace); the chart grants the
ServiceAccount those three kinds there. PostgREST reaches its database
through the Neon proxy at `dataAPI.proxyAddr`, so its pods need egress to the
proxy, and the api pods serve the gateway under the path of `dataAPI.url` on
their HTTP port, so they need egress to the PostgREST Services on 3000 and
3001. The worker stops Deployments whose Data API is gone every
`dataAPI.reapInterval` (default `5m`), and restarts PostgREST with the keys a
JWKS URL now serves every `dataAPI.keyRefreshInterval` (default `10m`).

## Metrics

`metrics.enabled` (default) sets `OTEL_METRICS_EXPORTER=prometheus` and
serves the OpenTelemetry metrics on 9464 in both roles; the `-metrics`
Service and the optional ServiceMonitor (`monitoring.coreos.com/v1`, needs the
Prometheus Operator CRDs) scrape them. Traces and logs go through the
standard `OTEL_*` variables in `extraEnv`.

## Validation

On 2026-12-08, against the k3d cluster `k3d-neonvm-ridewindx` (three nodes,
Kubernetes v1.31.6+k3s1, Cilium, NeonVM from `../neon-autoscaling` @
`618e9f5c`):

- `helm lint --strict` and `helm template` (Helm 4.0.4) with the default
  values and `examples/values-production.yaml`; `kubectl apply
  --dry-run=server` accepted every rendered object (the ServiceMonitor left
  out: the cluster has no Prometheus Operator CRDs).
- Installed with a Pigeon image built from commit `446fe42`, `postgres:17`
  and `arigaio/atlas:1.0.0-community`: the migration Job applied the Atlas and
  River migrations, two api pods and the worker became ready, `helm upgrade`
  re-ran the Job (no pending migrations) and rolled the worker. From pods in
  the cluster: `/healthz` and `/readyz` answered 200, the REST API 401 without
  and 200 with the token, the metering port answered 200 to a pod labeled
  `app.kubernetes.io/component=proxy` in namespace `neon` and was unreachable
  from other pods (Cilium enforced the policy); `/metrics` served River and
  database metrics; the ServiceAccount could get, list, create and delete
  VirtualMachines in the compute namespace only, and nothing else. No compute
  was started (no Neon data plane was installed); the release and namespaces
  were removed afterwards.

`pnpm nx run-many -t lint -p helm-pigeon helm-neon` runs the lint checks.
