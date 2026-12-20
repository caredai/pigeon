#!/usr/bin/env python3
"""Bootstrap an x86_64 Neon (v17 + v19) release environment on Google Colab.

Builds PostgreSQL 17 & 19, the Neon storage/compute binaries (`pageserver`,
`safekeeper`, `storage_broker`, `neon_local`, `compute_ctl`), and the `pgxn/*`
extensions from the pinned `caredai/neon` commit (no Docker or KVM required).

If Google Drive is mounted at `--drive-dir`, the built binaries (`pg_install/`
and `bin/`) are cached as a zstd tarball so subsequent Colab sessions restore
in seconds.
"""

from __future__ import annotations

import argparse
import os
import pathlib
import pwd
import shutil
import subprocess
import sys
import time

DEFAULT_NEON_REPO = "https://github.com/caredai/neon.git"
DEFAULT_PG_REPO = "https://github.com/caredai/neon-postgres.git"
DEFAULT_NEON_REF = "6fec1f22b326424c95def194890202cb2e0964b6"
RUST_TOOLCHAIN = "1.88.0"

APT_PACKAGES = [
    "build-essential",
    "bison",
    "flex",
    "libreadline-dev",
    "zlib1g-dev",
    "libssl-dev",
    "libseccomp-dev",
    "libicu-dev",
    "pkg-config",
    "clang",
    "libclang-dev",
    "protobuf-compiler",
    "libprotobuf-dev",
    "cmake",
    "mold",
    "libcurl4-openssl-dev",
    "liblz4-dev",
    "zstd",
    "jq",
    "postgresql-client",
]

CARGO_BINS = [
    "pageserver",
    "safekeeper",
    "storage_broker",
    "storage_controller",
    "endpoint_storage",
    "neon_local",
    "compute_ctl",
]


def run(cmd: list[str] | str, *, cwd: pathlib.Path | None = None, env: dict[str, str] | None = None) -> None:
    shell = isinstance(cmd, str)
    label = cmd if shell else " ".join(cmd)
    print(f"\n>>> {label}", flush=True)
    t0 = time.monotonic()
    subprocess.run(cmd, cwd=cwd, env=env, shell=shell, check=True)
    print(f"<<< done in {time.monotonic() - t0:.1f}s", flush=True)


def ensure_nonroot_user(username: str = "neon") -> tuple[int, int]:
    try:
        pw = pwd.getpwnam(username)
    except KeyError:
        run(["useradd", "-m", "-s", "/bin/bash", username])
        pw = pwd.getpwnam(username)
    return pw.pw_uid, pw.pw_gid


def install_apt_deps() -> None:
    env = os.environ.copy()
    env["DEBIAN_FRONTEND"] = "noninteractive"
    run(["apt-get", "update", "-qq"], env=env)
    run(["apt-get", "install", "-y", "-qq", "--no-install-recommends", *APT_PACKAGES], env=env)


def install_rust(cargo_home: pathlib.Path, rustup_home: pathlib.Path) -> dict[str, str]:
    env = os.environ.copy()
    env["CARGO_HOME"] = str(cargo_home)
    env["RUSTUP_HOME"] = str(rustup_home)
    cargo_bin = cargo_home / "bin"
    env["PATH"] = f"{cargo_bin}:{env.get('PATH', '')}"

    if not (cargo_bin / "rustc").exists():
        run(
            f"curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | "
            f"sh -s -- -y --default-toolchain {RUST_TOOLCHAIN} --profile minimal",
            env=env,
        )
    else:
        run([str(cargo_bin / "rustup"), "toolchain", "install", RUST_TOOLCHAIN, "--profile", "minimal"], env=env)
        run([str(cargo_bin / "rustup"), "default", RUST_TOOLCHAIN], env=env)
    return env


def clone_sources(work_dir: pathlib.Path, neon_repo: str, pg_repo: str, neon_ref: str) -> pathlib.Path:
    neon_dir = work_dir / "neon"

    if not neon_dir.exists():
        run(["git", "clone", "--depth", "1", neon_repo, str(neon_dir)])
    run(["git", "-C", str(neon_dir), "fetch", "--depth", "1", "origin", neon_ref])
    run(["git", "-C", str(neon_dir), "checkout", "--force", neon_ref])

    # Populate vendor/postgres-{v17,v19} directly at the exact commits pinned
    # by `neon` (avoids relative .gitmodules URL and stale module-cache issues).
    for ver in ("v17", "v19"):
        sub = f"vendor/postgres-{ver}"
        out = subprocess.check_output(
            ["git", "-C", str(neon_dir), "ls-tree", "HEAD", sub],
            text=True,
        ).strip()
        sha = out.split()[2]
        sub_dir = neon_dir / sub
        if (sub_dir / ".git").exists():
            cur = subprocess.run(
                ["git", "-C", str(sub_dir), "rev-parse", "HEAD"],
                text=True,
                capture_output=True,
            ).stdout.strip()
            if cur == sha:
                continue
        shutil.rmtree(sub_dir, ignore_errors=True)
        shutil.rmtree(neon_dir / ".git" / "modules" / "vendor" / f"postgres-{ver}", ignore_errors=True)
        sub_dir.mkdir(parents=True, exist_ok=True)
        run(["git", "-C", str(sub_dir), "init", "-q"])
        run(["git", "-C", str(sub_dir), "fetch", "--depth", "1", pg_repo, sha])
        run(["git", "-C", str(sub_dir), "checkout", "-q", "FETCH_HEAD"])

    return neon_dir


def build_all(neon_dir: pathlib.Path, env: dict[str, str], *, testing: bool = False) -> None:
    nproc = str(os.cpu_count() or 4)
    pg_install = neon_dir / "pg_install"
    env = env.copy()
    env["POSTGRES_INSTALL_DIR"] = str(pg_install)
    env["BUILD_TYPE"] = "release"
    env["RUSTFLAGS"] = "-Clinker=clang -Clink-arg=-fuse-ld=mold"

    # 1. Build PostgreSQL v17 and v19 (release, no cassert).
    run(["make", f"-j{nproc}", "-s", "BUILD_TYPE=release", "POSTGRES_VERSIONS=v19 v17", "postgres"], cwd=neon_dir, env=env)

    # 2. Build the required Rust binaries, plus communicator staticlib for neon-pg-ext.
    cargo_cmd = ["cargo", "build", "--release", "--locked"]
    if testing:
        cargo_cmd.extend(["--features", "testing"])
    for b in CARGO_BINS:
        cargo_cmd.extend(["--bin", b])
    run(cargo_cmd, cwd=neon_dir, env=env)
    run(["cargo", "build", "--release", "--locked", "-p", "communicator"], cwd=neon_dir, env=env)

    # 3. Build pgxn/* C extensions (neon, neon_rmgr, neon_walredo, ...) for v17 and v19.
    run(
        [
            "make",
            f"-j{nproc}",
            "-s",
            "BUILD_TYPE=release",
            "POSTGRES_VERSIONS=v19 v17",
            f"NEON_CARGO_ARTIFACT_TARGET_DIR={neon_dir / 'target' / 'release'}",
            "neon-pg-ext",
        ],
        cwd=neon_dir,
        env=env,
    )


def stage_dist(neon_dir: pathlib.Path, dist_dir: pathlib.Path) -> None:
    bin_dir = dist_dir / "bin"
    pg_dir = dist_dir / "pg_install"
    bin_dir.mkdir(parents=True, exist_ok=True)
    for b in CARGO_BINS:
        src = neon_dir / "target" / "release" / b
        shutil.copy2(src, bin_dir / b)
    if pg_dir.exists():
        shutil.rmtree(pg_dir)
    shutil.copytree(neon_dir / "pg_install", pg_dir, symlinks=True)


def verify_dist(dist_dir: pathlib.Path) -> None:
    print("\n=== Verifying staged x86_64 binaries ===", flush=True)
    checks = [
        ("bin/pageserver", ["--version"]),
        ("bin/safekeeper", ["--version"]),
        ("bin/storage_broker", ["--version"]),
        ("bin/neon_local", ["--version"]),
        ("bin/compute_ctl", ["--help"]),
        ("pg_install/v17/bin/postgres", ["--version"]),
        ("pg_install/v19/bin/postgres", ["--version"]),
    ]
    for rel, flag in checks:
        p = dist_dir / rel
        r = subprocess.run([str(p), *flag], text=True, capture_output=True, check=True)
        first_line = (r.stdout or r.stderr).strip().splitlines()[0]
        print(f"  {rel}: {first_line}")


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--work-dir", type=pathlib.Path, default=pathlib.Path("/content/pigeon-bench"))
    ap.add_argument("--neon-repo", default=DEFAULT_NEON_REPO)
    ap.add_argument("--pg-repo", default=DEFAULT_PG_REPO)
    ap.add_argument("--neon-ref", default=DEFAULT_NEON_REF)
    ap.add_argument(
        "--drive-dir",
        type=pathlib.Path,
        default=None,
        help="Optional Google Drive directory (e.g. /content/drive/MyDrive/pigeon-lab) to cache/restore prebuilt binaries",
    )
    ap.add_argument(
        "--testing",
        action="store_true",
        help="Build Rust binaries with `--features testing` (needed for test_runner/regress)",
    )
    args = ap.parse_args()

    work_dir = args.work_dir
    dist_dir = work_dir / "dist"
    work_dir.mkdir(parents=True, exist_ok=True)

    install_apt_deps()
    ensure_nonroot_user("neon")

    short_ref = args.neon_ref[:12]
    cache_archive = (args.drive_dir / "builds" / f"neon-{short_ref}-x86_64.tar.zst") if args.drive_dir else None

    if (dist_dir / "bin" / "pageserver").exists() and (dist_dir / "pg_install" / "v19" / "bin" / "postgres").exists():
        print(f"Dist already present at {dist_dir}; skipping build.", flush=True)
    elif cache_archive and cache_archive.exists():
        print(f"Restoring prebuilt dist from {cache_archive}...", flush=True)
        dist_dir.mkdir(parents=True, exist_ok=True)
        run(["tar", "--zstd", "-xf", str(cache_archive), "-C", str(dist_dir)])
    else:
        env = install_rust(work_dir / "cargo", work_dir / "rustup")
        neon_dir = clone_sources(work_dir, args.neon_repo, args.pg_repo, args.neon_ref)
        build_all(neon_dir, env, testing=args.testing)
        stage_dist(neon_dir, dist_dir)
        if cache_archive:
            cache_archive.parent.mkdir(parents=True, exist_ok=True)
            run(["tar", "--zstd", "-cf", str(cache_archive), "-C", str(dist_dir), "bin", "pg_install"])

    run(["chown", "-R", "neon:neon", str(work_dir)])
    verify_dist(dist_dir)


if __name__ == "__main__":
    main()
