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
example mTLS/JWT or the Data API). The proxy and the API are NodePort
Services, which the host reaches on any k3d node container's IP, so no
`kubectl port-forward` sits in the path of latency measurements.

## End-to-end tests

`apps/server/e2e` runs against this stack with `PIGEON_E2E_RUNTIME=neonvm`
(it then counts new VirtualMachines instead of Docker events). From
`apps/server`:

```bash
NODE=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' k3d-neonvm-$USER-server-0)
API_PORT=$(kubectl -n pigeon get svc pigeon-api -o jsonpath='{.spec.ports[0].nodePort}')
PROXY_PORT=$(kubectl -n neon get svc neon-proxy -o jsonpath='{.spec.ports[?(@.name=="postgres")].nodePort}')
kubectl -n neon port-forward svc/neon-storage-controller 1234:1234 &
PIGEON_TEST_E2E=1 PIGEON_E2E_RUNTIME=neonvm \
  PIGEON_E2E_API_URL=http://$NODE:$API_PORT PIGEON_API_TOKEN=$(cat ~/k3d-secrets/api-token) \
  PIGEON_E2E_PROXY_HOST=$NODE PROXY_PORT=$PROXY_PORT \
  PIGEON_E2E_STORCON_URL=http://127.0.0.1:1234 PIGEON_E2E_SIGNING_KEY_FILE=$HOME/k3d-secrets/signing-key.pem \
  PIGEON_E2E_MAX_COLD_WAKE=15s \
  go test -count=1 -v -timeout 60m ./e2e/
```

`PIGEON_E2E_COLD_RUNS=100` adds the cold-start measurement (`TestColdStart`).
