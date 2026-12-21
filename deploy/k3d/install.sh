#!/usr/bin/env bash
# Installs the Neon data plane and Pigeon on the single-host k3d test cluster
# that neon-autoscaling's `make k3d-setup deploy` creates (deploy/k3d/README.md).
#
#   NEON_TAG=<tag> PIGEON_TAG=<tag> deploy/k3d/install.sh
#
# Expects the images below in the cluster (k3d image import), and kubectl
# and helm on PATH with the k3d context selected. Secrets (signing key,
# tokens, proxy certificate) are generated once into $SECRETS_DIR, outside
# the repository. Idempotent: rerun after changing values.
set -euo pipefail

: "${NEON_TAG:?NEON_TAG, tag of ghcr.io/caredai/neon and vm-compute-node-v19}"
: "${PIGEON_TAG:?PIGEON_TAG, tag of the local pigeon image}"
SECRETS_DIR=${SECRETS_DIR:-$HOME/k3d-secrets}
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
NEON_IMAGE=ghcr.io/caredai/neon:$NEON_TAG
PIGEON_IMAGE=pigeon:$PIGEON_TAG
COMPUTE_IMAGE=vm-compute-node-v19:$NEON_TAG

kubectl config current-context | grep -q '^k3d-' || { echo "not a k3d context" >&2; exit 1; }

# --- Secrets -------------------------------------------------------------
mkdir -p "$SECRETS_DIR/auth"
chmod 700 "$SECRETS_DIR"
cd "$SECRETS_DIR"
[ -s signing-key.pem ] || openssl genpkey -algorithm ed25519 -out signing-key.pem
for f in api-token proxy-token storcon-hook-token; do
  [ -s "$f" ] || openssl rand -hex 32 | tr -d '\n' > "$f"
done
[ -s secrets-key ] || openssl rand -base64 32 | tr -d '\n' > secrets-key
if [ ! -s auth/admin.jwt ]; then
  # `pigeon token` writes <scope>.jwt and public.pem; run as the host user
  # so signing-key.pem stays 0600 inside the 0700 secrets directory.
  docker run --rm -v "$SECRETS_DIR:/s" --user "$(id -u):$(id -g)" "$PIGEON_IMAGE" \
    token --signing-key-file /s/signing-key.pem --out-dir /s/auth \
    --scope pageserverapi --scope safekeeperdata --scope generations_api --scope admin
fi
if [ ! -s proxy-tls.crt ]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 365 \
    -subj '/CN=*.localtest.me' -addext 'subjectAltName=DNS:*.localtest.me' \
    -keyout proxy-tls.key -out proxy-tls.crt 2>/dev/null
fi

for ns in neon pigeon pigeon-computes; do
  kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f -
done

apply_secret() { kubectl create secret "$@" --dry-run=client -o yaml | kubectl apply -f -; }
DB=postgres://postgres:pigeon@postgres.pigeon-deps.svc.cluster.local:5432
apply_secret generic neon-auth -n neon \
  --from-file=auth/public.pem --from-file=auth/pageserverapi.jwt \
  --from-file=auth/safekeeperdata.jwt --from-file=auth/generations_api.jwt \
  --from-file=auth/admin.jwt \
  --from-file=storcon-hook-token=storcon-hook-token \
  --from-file=proxy-token=proxy-token \
  --from-literal=storcon-database-url="$DB/storage_controller?sslmode=disable" \
  --from-literal=valkey-url=redis://valkey.pigeon-deps.svc.cluster.local:6379
apply_secret generic neon-s3 -n neon \
  --from-literal=AWS_ACCESS_KEY_ID=rustfs --from-literal=AWS_SECRET_ACCESS_KEY=rustfs-dev-password
apply_secret tls neon-proxy-tls -n neon --cert=proxy-tls.crt --key=proxy-tls.key
apply_secret generic pigeon -n pigeon \
  --from-literal=database-url="$DB/pigeon?sslmode=disable" \
  --from-file=signing-key.pem=signing-key.pem \
  --from-file=api-token=api-token \
  --from-file=proxy-token=proxy-token \
  --from-file=storcon-hook-token=storcon-hook-token \
  --from-literal=webhook-secret="whsec_cGlnZW9uLWRldi13ZWJob29rLXNlY3JldC0zMmJ5dGVzIQ==" \
  --from-file=secrets-key=secrets-key \
  --from-literal=valkey-url=redis://valkey.pigeon-deps.svc.cluster.local:6379

# --- Dependencies --------------------------------------------------------
sed -e "s|NEON_IMAGE|$NEON_IMAGE|" -e "s|PIGEON_IMAGE|$PIGEON_IMAGE|" "$HERE/deps.yaml" | kubectl apply -f -
kubectl -n pigeon-deps rollout status statefulset/postgres --timeout=5m
kubectl -n pigeon-deps rollout status deployment/valkey deployment/rustfs deployment/webhook-sink --timeout=5m
kubectl -n pigeon-deps wait --for=condition=complete job/rustfs-init --timeout=5m

# --- Neon ----------------------------------------------------------------
# Helm adopts the autoscaler-agent ConfigMap that neon-autoscaling created.
kubectl -n kube-system annotate configmap autoscaler-agent-config \
  meta.helm.sh/release-name=neon meta.helm.sh/release-namespace=neon --overwrite
kubectl -n kube-system label configmap autoscaler-agent-config \
  app.kubernetes.io/managed-by=Helm --overwrite
helm upgrade --install neon "$ROOT/deploy/helm/neon" -n neon \
  -f "$HERE/values-neon.yaml" --set image.tag="$NEON_TAG" \
  ${NEON_EXTRA_VALUES:+-f "$NEON_EXTRA_VALUES"} --force-conflicts --wait --timeout 15m
kubectl -n kube-system rollout restart daemonset/autoscaler-agent

# --- Pigeon --------------------------------------------------------------
helm upgrade --install pigeon "$ROOT/deploy/helm/pigeon" -n pigeon \
  -f "$HERE/values-pigeon.yaml" \
  --set image.repository=pigeon --set image.tag="$PIGEON_TAG" \
  --set config.compute-image="$COMPUTE_IMAGE" \
  ${PIGEON_EXTRA_VALUES:+-f "$PIGEON_EXTRA_VALUES"} --wait --timeout 15m

kubectl get pods -n pigeon-deps -n neon -o wide 2>/dev/null || true
kubectl get pods -A -o wide | grep -E '^(neon|pigeon|pigeon-deps) '
