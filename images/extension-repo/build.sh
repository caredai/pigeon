#!/usr/bin/env bash
# Builds the remote extension bundles of one PostgreSQL major version and
# architecture (pg19-dev-plan X7), in the layout compute_ctl downloads from
# (neon compute_tools/src/extension_server.rs, libs/compute_api/src/spec.rs):
#
#   OUT/<BUILD_TAG>/<arch>/v<PG>/extensions/<ext>.tar.zst
#   OUT/<BUILD_TAG>/<arch>/v<PG>/ext_index.json     (a RemoteExtSpec)
#
# Usage: build.sh NEON_DIR PG_VERSION(v19|v17) ARCH(amd64|arm64) BUILD_TAG OUT [CACHE_REF]
#
# Each extension is one *-build stage of the compute image's extension set
# (extensions-all-<PG>); its bundle holds what the stage adds to
# /usr/local/pgsql under share/extension and lib, the two directories
# compute_ctl moves into place. CACHE_REF is the registry cache the image
# build wrote (ghcr.io/caredai/compute-node-v19:cache-<arch>), so the stages
# are not rebuilt.
set -euo pipefail
neon=$(cd "$1" && pwd) pg=$2 arch=$3 tag=$4 out=$5 cache=${6:-}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

dockerfile=$neon/compute/compute-node.Dockerfile
stages=$(awk -v s="extensions-all-$pg" '
  $1 == "FROM" && $NF == s { p = 1; next }
  p && $1 == "FROM" { exit }
  p && /^COPY --from=.*-build \/usr\/local\/pgsql/ { sub(/^COPY --from=/, ""); print $1 }' "$dockerfile" | sort -u)
# STAGES limits the run to some stages (for testing).
stages=${STAGES:-$stages}
[ -n "$stages" ] || { echo "no extension stages for $pg in $dockerfile" >&2; exit 1; }

# The bake file: the neon stages, and one bundle target per stage.
python3 - "$neon" "$here" "$pg" "$arch" "$tag" "$cache" "$work" $stages >"$work/bake.json" <<'PY'
import json, sys
neon, here, pg, arch, tag, cache, work, *stages = sys.argv[1:]
common = {
    "context": neon,
    "dockerfile": "compute/compute-node.Dockerfile",
    "platforms": [f"linux/{arch}"],
    "args": {"PG_VERSION": pg, "BUILD_TAG": tag, "DEBIAN_VERSION": "bookworm"},
}
if cache:
    common["cache-from"] = [f"type=registry,ref={cache}"]
targets = {"pg-build": dict(common, target="pg-build")}
for s in stages:
    targets[s] = dict(common, target=s)
    targets[f"bundle-{s}"] = {
        "context": here,
        "dockerfile": "bundle.Dockerfile",
        "platforms": [f"linux/{arch}"],
        "contexts": {"base": "target:pg-build", "ext": f"target:{s}"},
        "output": [f"type=local,dest={work}/stages/{s}"],
    }
print(json.dumps({"group": {"default": {"targets": [f"bundle-{s}" for s in stages]}},
                  "target": targets}, indent=2))
PY
docker buildx bake -f "$work/bake.json" --progress plain \
  --allow=fs.read="$neon" --allow=fs.read="$here" --allow=fs.write="$work"

python3 "$here/index.py" "$work/stages" "$out/$tag/$arch/$pg" "$tag" "$arch" "$pg"
