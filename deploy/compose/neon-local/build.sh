#!/bin/sh
# Builds neon:local (or $1) from the storage binaries and PostgreSQL 19
# already built in the pigeon-pg19-dev container: cargo release binaries
# from /build/cargo-target/release (the release build of AGENTS.md; the
# image built on 2026-12-08 had --features testing) and
# /build/neon/pg_install/{v19,v17}. Run from anywhere; nothing is written to the
# repository.
set -eu
tag=${1:-neon:local}
container=${PIGEON_BUILD_CONTAINER:-pigeon-pg19-dev}
here=$(cd "$(dirname "$0")" && pwd)
ctx=$(mktemp -d)
trap 'rm -rf "$ctx"' EXIT
mkdir -p "$ctx/bin"
for b in pageserver pagectl safekeeper storage_broker storage_controller proxy endpoint_storage neon_local; do
  docker cp "$container:/build/cargo-target/release/$b" "$ctx/bin/$b"
done
for v in v19 v17; do
  docker cp "$container:/build/neon/pg_install/$v" "$ctx/$v"
done
cp "$here/Dockerfile" "$ctx/Dockerfile"
docker build --pull=false -t "$tag" "$ctx"
