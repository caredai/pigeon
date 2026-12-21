# Single-host k3d test cluster

Installs the Neon data plane (`deploy/helm/neon`) and Pigeon
(`deploy/helm/pigeon`) on the k3d cluster that neon-autoscaling creates,
with NeonVM computes. Used for the Phase 1b acceptance runs on a KVM host
(roadmap Phase 1b). Development only: fixed passwords, one replica of each
dependency, self-signed proxy certificate.

| File | What it is |
| :--- | :--- |
| `deps.yaml` | Namespace `pigeon-deps`: PostgreSQL 17 (databases `pigeon` and `storage_controller`), Valkey, RustFS (S3) with a bucket Job, and `pigeon webhook-sink` |
| `values-neon.yaml` | neon chart values: three zones without node pinning, two pageservers, ClusterIP proxy, RustFS as remote storage, autoscaler-agent config adopted by Helm |
| `values-pigeon.yaml` | pigeon chart values: NeonVM runtime (namespace `pigeon-computes`), storcon topology, metering to webhook-sink, short test intervals |
| `install.sh` | Generates the signing key, tokens and proxy certificate into `$SECRETS_DIR` (default `~/k3d-secrets`), creates the Secrets, applies `deps.yaml` and installs both charts |

## Prerequisites

On a Linux x86_64 host with `/dev/kvm`:

1. In `../neon-autoscaling`: `make kernel k3d-setup deploy` (cluster
   `k3d-neonvm-<user>`, NeonVM, scheduler, autoscaler-agent).
2. Images imported into the cluster with `k3d image import`:
   `ghcr.io/caredai/neon:<tag>`, `vm-compute-node-v19:<tag>` (`vm-builder`
   with `../neon/compute/vm-image-spec-bookworm.yaml` from
   `ghcr.io/caredai/compute-node-v19:<tag>`), `pigeon:<tag>`
   (`apps/server/Dockerfile`), `postgres:17`, `valkey/valkey:8`,
   `rustfs/rustfs:1.0.7`, `arigaio/atlas:1.0.0-community`,
   `postgrest/postgrest:v16.7`.

## Install

```bash
NEON_TAG=6fec1f22b326 PIGEON_TAG=$(git rev-parse --short=12 HEAD) deploy/k3d/install.sh
```

`NEON_EXTRA_VALUES` and `PIGEON_EXTRA_VALUES` name extra values files (for
example mTLS/JWT or the Data API). Reach the API and the proxy with
`kubectl port-forward`:

```bash
kubectl -n pigeon port-forward svc/pigeon-api 8080:8080 &
kubectl -n neon port-forward svc/neon-proxy 5432:5432 &
```

The API key is `~/k3d-secrets/api-token`; endpoint hostnames are
`<endpoint_id>.localtest.me`, which resolve to 127.0.0.1.
