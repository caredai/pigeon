#!/usr/bin/env bash
# Steps of .github/workflows/images.yml.
set -euo pipefail

case "${1:?subcommand}" in
make-room)
  # The compute image with every extension needs tens of GB of BuildKit
  # state. Drop toolchains the build does not use, and move Docker's data
  # root to /mnt when that disk has more room than /.
  sudo rm -rf /usr/share/dotnet /usr/local/lib/android /opt/ghc /opt/hostedtoolcache/CodeQL || true
  avail() { df --output=avail -k "$1" | tail -1; }
  if [ -d /mnt ] && [ "$(avail /mnt)" -gt "$(avail /)" ]; then
    sudo mkdir -p /mnt/docker
    conf=/etc/docker/daemon.json
    [ -s "$conf" ] || echo '{}' | sudo tee "$conf" >/dev/null
    jq '. + {"data-root": "/mnt/docker"}' "$conf" | sudo tee "$conf.new" >/dev/null
    sudo mv "$conf.new" "$conf"
    sudo systemctl restart docker
  fi
  # Swap absorbs the peaks of the C++ and Rust stages that run in parallel.
  swap=/swapfile-images
  [ -d /mnt ] && [ "$(avail /mnt)" -gt "$(avail /)" ] && swap=/mnt/swapfile-images
  if [ ! -e "$swap" ]; then
    sudo fallocate -l 8G "$swap" && sudo chmod 600 "$swap" && sudo mkswap -q "$swap" && sudo swapon "$swap" || true
  fi
  free -h
  df -h / /mnt 2>/dev/null || df -h /
  docker info --format 'Docker root: {{.DockerRootDir}}'
  ;;
args)
  # Prints file= and build-args= for $GITHUB_OUTPUT.
  : "${IMAGE:?}" "${ARCH:?}" "${BUILD_TAG:?}" "${GIT_VERSION:?}"
  args="GIT_VERSION=$GIT_VERSION
BUILD_TAG=$BUILD_TAG
DEBIAN_VERSION=bookworm"
  case "$IMAGE" in
  neon)
    echo "file=Dockerfile"
    # Upstream's flags for Graviton 2+ and Ampere Altra.
    if [ "$ARCH" = arm64 ]; then
      args="$args
ADDITIONAL_RUSTFLAGS=-Ctarget-feature=+lse -Ctarget-cpu=neoverse-n1"
    fi
    ;;
  compute-node-v*)
    echo "file=compute/compute-node.Dockerfile"
    args="$args
PG_VERSION=${IMAGE#compute-node-}"
    ;;
  *)
    echo "unknown image $IMAGE" >&2
    exit 2
    ;;
  esac
  printf 'build-args<<EOF_ARGS\n%s\nEOF_ARGS\n' "$args"
  ;;
*)
  echo "unknown subcommand $1" >&2
  exit 2
  ;;
esac
