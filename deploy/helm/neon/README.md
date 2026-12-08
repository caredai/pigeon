# neon Helm chart

The Neon data plane for one Pigeon region: storage_controller, pageservers,
safekeepers, proxy, storage broker and endpoint_storage, wired to Pigeon's
hooks and metering endpoints. It also optionally owns the autoscaler-agent's
ConfigMap, which carries Pigeon's billing URL. NeonVM and the rest of
autoscaling are not templated here; they come from the upstream rendered
manifests (see [NeonVM and autoscaling](#neonvm-and-autoscaling)).

Pigeon's side is the [pigeon chart](../pigeon/README.md). Background is in
[architecture](../../../docs/architecture.md) §5.1 (Neon integration
contracts) and §6 (deployment).

## Contents

| Object | Notes |
| :--- | :--- |
| `<rel>-storage-broker` Deployment + Service (50051) | One replica: the broker is an in-memory pub/sub, so two replicas split publishers and subscribers. `Recreate` strategy. |
| `<rel>-storage-controller` Deployment + Service (1234) | One replica (`Recreate`), strict mode: `--control-plane-url=<pigeon.hooksURL>/storcon`, JWT auth on every API. Keys and tokens come from the Secret through the environment (`DATABASE_URL`, `PUBLIC_KEY`, `PAGESERVER_JWT_TOKEN`, `SAFEKEEPER_JWT_TOKEN`, `CONTROL_PLANE_JWT_TOKEN`). Probes `/ready` and `/status`. |
| `<rel>-storcon-init` Job (post-install/post-upgrade hook) | Waits for `/ready`, then registers each safekeeper (`POST /control/v1/safekeeper/<id>`) and sets it `Active`. Idempotent. |
| `<rel>-pageserver-<zone>` StatefulSet per zone + headless Service + PDB | Writes `identity.toml`, `metadata.json` (pod FQDN, ports, zone) and `pageserver.toml` at start, then self-registers with the storage controller through the `re-attach` upcall. PVC per pod. |
| `<rel>-safekeeper-<zone>` StatefulSet per zone + headless Service + PDB | `--advertise-pg` is the pod FQDN; required hostname anti-affinity; PDB `maxUnavailable: 1` (quorum is 2 of 3). |
| `<rel>-proxy` Deployment + Service (LoadBalancer, 5432/443) + `<rel>-proxy-internal` (7000/7001) + PDB | `--auth-backend=cplane-v1 --auth-endpoint=<pigeon.hooksURL>/proxy/api/v1`, TLS from a `kubernetes.io/tls` Secret, optional `--wss`, optional Valkey (`--redis-plain`), optional usage reporting. |
| `<rel>-endpoint-storage` Deployment + Service (51243) | LFC state offload and prewarm; validates Pigeon's JWTs with `public.pem`. |
| `autoscaler-agent-config` ConfigMap in `kube-system` (off by default) | See [NeonVM and autoscaling](#neonvm-and-autoscaling). |
| ServiceAccount | Shared by all components; annotate it for workload identity (IRSA, Workload Identity) instead of S3 keys. |

**Zones and IDs.** `zones` lists the availability zones (default three). The
pageservers and safekeepers each run one StatefulSet per zone, `replicasPerZone`
pods each. With `pinToZones: true` (the default) each StatefulSet is pinned with
`topology.kubernetes.io/zone`. Node IDs are `(zoneIndex + 1) * 100 + ordinal`
(`100, 101, ... 200, 201, ... 300, ...`), so they are stable across restarts and
never collide between zones. The pageserver and safekeeper ID spaces are separate
in Neon. Do not reorder `zones` once deployed: that renumbers the nodes.

Remote storage is one region-aligned S3-compatible bucket (`remoteStorage`), with
the prefixes `/pageserver/`, `/safekeeper/` and `/endpoint_storage/`.

## Prerequisites

- Kubernetes 1.30 or later (the baseline is neon-autoscaling's, currently 1.31),
  with a default StorageClass or `persistence.storageClassName` set.
- A PostgreSQL database for the storage controller (for example a small CNPG
  cluster). It is not the Pigeon MetaDB.
- An S3 bucket in the region, and IAM for it.
- A Neon image with the storage binaries (`storage_controller`, `pageserver`,
  `safekeeper`, `proxy`, `storage_broker`, `endpoint_storage`) and PostgreSQL
  under `/usr/local/v<major>` (the pageserver's `pg_distrib_dir` is `/usr/local/`). The upstream
  `neondatabase/neon` image layout works. The local compose image `neon:local`
  has no `endpoint_storage` and runs as uid 1001 instead of 1000; set
  `endpointStorage.enabled=false` and `podSecurityContext.runAsUser=1001` with it.
- The pigeon chart installed (or about to be), with `metering.enabled=true` if
  usage should reach Pigeon.

## Secrets

Nothing secret goes through values. The chart reads keys from
`secrets.existingSecret` (default `neon-auth`):

| Key | Contents | Used by |
| :--- | :--- | :--- |
| `public.pem` | Pigeon's Ed25519 public key | storcon, pageservers, safekeepers, endpoint_storage (token validation) |
| `pageserverapi.jwt` | `pageserverapi` scope | storcon → pageservers |
| `safekeeperdata.jwt` | `safekeeperdata` scope | storcon and pageservers → safekeepers |
| `generations_api.jwt` | `generations_api` scope | pageservers → storcon upcalls |
| `admin.jwt` | `admin` scope | storcon-init → storcon |
| `storcon-hook-token` | Same value as Pigeon's `PIGEON_STORCON_HOOK_TOKEN` | storcon → Pigeon `/storcon/*` hooks |
| `proxy-token` | Same value as Pigeon's `PIGEON_PROXY_TOKEN` | proxy → Pigeon `/proxy/api/v1/*` |
| `storcon-database-url` | `postgres://…/storage_controller` | storcon |
| `valkey-url` | `redis://…`, the same Valkey Pigeon uses | proxy (`proxy.valkey.enabled`) |

Derive the key and the JWTs from Pigeon's signing key (the one in the pigeon
chart's Secret) with `pigeon token`. It writes `<scope>.jwt` and `public.pem`:

```bash
pigeon token --signing-key-file signing-key.pem --out-dir auth \
  --scope pageserverapi --scope safekeeperdata --scope generations_api --scope admin
kubectl -n neon create secret generic neon-auth \
  --from-file=auth/public.pem --from-file=auth/pageserverapi.jwt \
  --from-file=auth/safekeeperdata.jwt --from-file=auth/generations_api.jwt \
  --from-file=auth/admin.jwt \
  --from-literal=storcon-hook-token="$STORCON_HOOK_TOKEN" \
  --from-literal=proxy-token="$PROXY_TOKEN" \
  --from-literal=storcon-database-url="$STORCON_DATABASE_URL" \
  --from-literal=valkey-url="$VALKEY_URL"
```

Also needed:

- `secrets.s3.existingSecret` (default `neon-s3`) with `AWS_ACCESS_KEY_ID` and
  `AWS_SECRET_ACCESS_KEY`. Set it to `""` when using workload identity, and
  annotate `serviceAccount` instead (see `examples/values-production.yaml`).
- `proxy.tls.secretName` (default `neon-proxy-tls`), a `kubernetes.io/tls` Secret
  for `*.<proxy domain>`, for example issued by cert-manager with a DNS-01
  wildcard.

When the signing key rotates, regenerate the Secret and restart the workloads:
JWTs are read at startup.

## Wiring with Pigeon

| Direction | Setting |
| :--- | :--- |
| proxy → Pigeon | `pigeon.hooksURL` + `/proxy/api/v1` |
| storcon → Pigeon | `pigeon.hooksURL` + `/storcon` (`notify-attach`, `notify-safekeepers`) |
| pageservers, proxy, autoscaler-agent → Pigeon metering | `pigeon.meteringURL` + `/metering/v1/{pageserver,proxy,autoscaler}` (empty: no usage reported) |
| Pigeon → data plane | `helm install` prints the pigeon chart's `config` values: `storcon-url`, `topology: storcon`, `storage-auth: true`, the fallback `pageserver-url`, `safekeepers`, `endpoint-storage-addr` |

The pigeon chart's NetworkPolicy admits metering traffic only from pods labeled
`app.kubernetes.io/component` `pageserver` or `proxy` in this chart's namespace,
and from the autoscaler-agent pods in `kube-system`. If the release namespace is
not `neon`, adjust the pigeon chart's `networkPolicy.meteringFrom`.

Trace export: set `tracing.otlpEndpoint` to an OTLP/HTTP collector. When it is
empty the chart sets `OTEL_SDK_DISABLED=true`; otherwise every component keeps
retrying `localhost:4318` and logs export errors.

## NeonVM and autoscaling

NeonVM (CRDs, controller, vxlan-controller, runner image loader,
`generic-device-plugin` for `/dev/kvm` and `/dev/net/tun`), Multus, whereabouts,
the autoscale scheduler and the autoscaler-agent are **referenced, not
templated**. Apply neon-autoscaling's rendered manifests
(`../neon-autoscaling/rendered_manifests/`, checked at `618e9f5c`, 2026-12-08)
in the order `make deploy` uses:

1. `multus-<variant>.yaml` (`eks`, `aks`, or `dev` for k3d/kind)
2. `whereabouts.yaml`
3. `neonvm-runner-image-loader.yaml`
4. `neonvm.yaml` (CRDs, webhooks, `generic-device-plugin` DaemonSet; needs cert-manager)
5. `neonvm-controller.yaml`
6. `neonvm-vxlan-controller.yaml`
7. `autoscale-scheduler.yaml`
8. `autoscaler-agent.yaml`

Why they are not in this chart:

- They are generated by kustomize upstream and released as one versioned set.
  A copy in Helm templates would drift with every autoscaling bump.
- They include CRDs and cert-manager–backed admission webhooks. Helm does not
  upgrade CRDs, and their lifecycle (cluster-scoped, shared by every release)
  differs from the per-region data plane.
- They are pinned to the Kubernetes baseline that neon-autoscaling tests
  (currently 1.31), and are upgraded together with the cluster, not with
  Pigeon or Neon releases.
- The k3d development cluster already runs them (`make deploy`).

The one part Pigeon needs to own is the agent's configuration: the billing URL
and the compute unit. Enable `autoscalerAgentConfig` and the chart renders
`kube-system/autoscaler-agent-config` from the upstream defaults plus:

- `billing.clients.http.url` = `<pigeon.meteringURL>/metering/v1/autoscaler`
  (the agent appends `/usage_events`), with the `billingPush` settings;
- `scalingEvents.regionName` = `regionId`;
- anything in `overrides`.

`scaling.computeUnit` defaults to 0.25 vCPU / 1 GiB, Pigeon's CU ratio
(1 CU = 1 vCPU + 4 GiB) at quarter-CU steps. The ConfigMap already exists from
`autoscaler-agent.yaml`, so Helm must adopt it before the first install, and the
agent reads it only at startup:

```bash
kubectl -n kube-system annotate configmap autoscaler-agent-config \
  meta.helm.sh/release-name=neon meta.helm.sh/release-namespace=neon --overwrite
kubectl -n kube-system label configmap autoscaler-agent-config \
  app.kubernetes.io/managed-by=Helm --overwrite
helm upgrade --install neon deploy/helm/neon -n neon -f values.yaml
kubectl -n kube-system rollout restart daemonset/autoscaler-agent
```

Re-applying `autoscaler-agent.yaml` later overwrites the ConfigMap. After an
autoscaling upgrade, run `helm upgrade` again (and restart the agent), or drop
the ConfigMap from the rendered file before applying it.

## Egress NAT IP planning

Customer databases call out (foreign data wrappers, `dblink`, logical
replication to external targets, `http`-style extensions), and customers
allowlist those calls by source IP. Plan the egress addresses per region before
the first customer:

- **Path.** A NeonVM guest's default route leaves through the runner pod's
  primary interface (the pod network), not the Multus overlay. The node then
  SNATs it to its own address. So the egress IP of a compute is the egress IP of
  whatever its node uses: in a private-subnet VPC, the NAT gateway of the node's
  zone.
- **Static IPs per zone.** Put the compute node pools in private subnets behind
  one NAT gateway per zone, each with Elastic IPs (or the cloud's equivalent)
  that are allocated once and never released. A zone outage then only takes out
  that zone's IPs, and the set does not change when nodes scale.
- **Isolate computes from the rest.** Run computes on dedicated node pools
  (their own subnets, hence their own NAT gateways), so the published set is not
  shared with Pigeon, the storage nodes or other workloads. Where subnets cannot
  be split, a Cilium egress gateway policy that selects the NeonVM runner pods
  (`vm.neon.tech/name` label) and pins them to gateway nodes with fixed IPs gives
  the same result.
- **Publish ahead and keep reserves.** Publish the full per-region list (all
  zones) in the docs and through the API before it is used, and allocate one or
  two extra addresses per zone up front, so that adding NAT capacity never
  changes the list customers already allowlisted.
- **Port exhaustion.** A NAT address gives about 64k concurrent connections per
  destination IP and port. Size for peak computes per zone × the connections each
  keeps to the same external endpoint (connection-pooling FDWs are the usual
  culprit), and add addresses (from the reserve) before a zone gets near the
  limit. Watch the NAT gateway's port-allocation-error metric.
- **Address plan.** The NeonVM overlay (`10.100.0.0/16`,
  `neonvm/config/network` in neon-autoscaling) must not overlap the VPC, pod and
  service CIDRs, or anything reachable through peering or VPN. Reserve it in the
  region's IP plan.
- **Ingress is separate.** The proxy's LoadBalancer addresses (inbound
  `*.<proxy domain>`) are a different list from the egress list. Customers who
  allowlist inbound traffic on their side need the egress list only.

## Limitations

- The storage controller and storage broker run one replica each. Storage
  controller leader election (`--start-as-candidate`) and broker sharding are not
  wired yet. Both restart in seconds and the data path keeps working while they
  are down, but placement changes wait.
- The chart has no NetworkPolicy of its own. The pigeon chart restricts who can
  reach metering; restricting who can reach the storage APIs (only Pigeon, the
  proxy and computes) is future work.
- Safekeepers are registered by the hook Job. Scaling `replicasPerZone` down does
  not deregister them: decommission them through the storage controller first.
- `pinToZones` uses the `topology.kubernetes.io/zone` label. Clusters without it
  must set `pinToZones: false`.

## Validation (2026-12-08)

- `helm lint --strict` with the default values and `examples/values-production.yaml`
  (Nx target `helm-neon:lint`, `project.json`).
- `kubectl apply --dry-run=server` of both renders against the k3d cluster
  `neonvm-ridewindx` (Kubernetes v1.31.6+k3s1): every object accepted.
- Installed on that cluster in a throwaway namespace with `neon:local`, a
  `postgres:17` for the storage controller, RustFS as S3, one pageserver zone and
  three safekeeper zones, and endpoint_storage off. The storage controller started in
  strict mode. The pageserver registered itself (node 100, `Active`). storcon-init
  registered safekeepers 100/200/300 as `Active`. All `/v1/status` and `/metrics`
  probes passed, and a `helm upgrade` (rolling restart, Job re-run) went through cleanly. The
  release and namespace were removed afterwards. No compute was started, and the
  autoscaler-agent ConfigMap was dry-run only.
