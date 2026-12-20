#!/usr/bin/env python3
"""Stage 3 verification on Colab x86_64 (Q2 page compare, v19 snapshot, Q3 core suites).

Runs Neon's Python `test_runner/regress` suites natively on x86_64 Linux using
the `--testing` release binaries staged by `colab_setup.py --testing`:

  1. Q2: `test_wal_page_compare.py` (v19 byte-for-byte page comparison)
  2. Compatibility snapshot: `test_compatibility.py -k "test_create_snapshot and v19"`,
     packing the resulting snapshot as `v19-compat-snapshot-x86_64.tar.zst`
  3. Q3 core suites on v19: branching, PITR, read replicas, logical replication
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


def run(
    cmd: list[str],
    *,
    cwd: pathlib.Path,
    env: dict[str, str],
    run_as: str | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    kwargs: dict[str, object] = {}
    if run_as and os.getuid() == 0:
        pw = pwd.getpwnam(run_as)
        kwargs = {"user": pw.pw_uid, "group": pw.pw_gid}
    print(f"\n>>> {' '.join(cmd)}", flush=True)
    t0 = time.monotonic()
    r = subprocess.run(cmd, cwd=cwd, env=env, check=False, **kwargs)
    dt = time.monotonic() - t0
    print(f"<<< rc={r.returncode} in {dt:.1f}s", flush=True)
    if check and r.returncode != 0:
        raise RuntimeError(f"Command failed (rc={r.returncode}): {' '.join(cmd)}")
    return r


def ensure_poetry(neon_dir: pathlib.Path, work_dir: pathlib.Path, run_as: str) -> dict[str, str]:
    # Install poetry into system python if missing.
    if not shutil.which("poetry"):
        subprocess.run(
            ["pip3", "install", "-q", "--break-system-packages", "poetry"],
            check=True,
        )

    pw = pwd.getpwnam(run_as)
    venvs_dir = work_dir / "poetry-venvs"
    cache_dir = work_dir / "poetry-cache"
    for d in (venvs_dir, cache_dir):
        d.mkdir(parents=True, exist_ok=True)
        if os.getuid() == 0:
            os.chown(d, pw.pw_uid, pw.pw_gid)

    env = os.environ.copy()
    env["HOME"] = pw.pw_dir
    env["POETRY_VIRTUALENVS_PATH"] = str(venvs_dir)
    env["POETRY_CACHE_DIR"] = str(cache_dir)
    env["POETRY_NO_INTERACTION"] = "1"
    run(["poetry", "install", "--no-root", "--only", "main"], cwd=neon_dir, env=env, run_as=run_as)
    return env


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--work-dir", type=pathlib.Path, default=pathlib.Path("/content/pigeon-bench"))
    ap.add_argument("--run-as", default="neon")
    ap.add_argument("--workers", type=int, default=4)
    args = ap.parse_args()

    work_dir = args.work_dir
    neon_dir = work_dir / "neon"
    dist_dir = work_dir / "dist"
    out_dir = work_dir / "stage3_output"
    shutil.rmtree(out_dir, ignore_errors=True)
    out_dir.mkdir(parents=True, exist_ok=True)

    pw = pwd.getpwnam(args.run_as)
    if os.getuid() == 0:
        os.chown(out_dir, pw.pw_uid, pw.pw_gid)

    env = ensure_poetry(neon_dir, work_dir, args.run_as)
    env.update(
        {
            "NEON_BIN": str(dist_dir / "bin"),
            "POSTGRES_DISTRIB_DIR": str(dist_dir / "pg_install"),
            "DEFAULT_PG_VERSION": "19",
            "BUILD_TYPE": "release",
            "TEST_OUTPUT": str(out_dir),
            "PAGESERVER_VIRTUAL_FILE_IO_ENGINE": "std-fs",
            "LD_LIBRARY_PATH": str(dist_dir / "pg_install" / "v19" / "lib"),
        }
    )

    pytest_base = ["poetry", "run", "pytest", "-v", "--tb=short"]

    suites: list[tuple[str, list[str]]] = [
        (
            "Q2_wal_page_compare_v19",
            [*pytest_base, "test_runner/regress/test_wal_page_compare.py"],
        ),
        (
            "v19_create_compatibility_snapshot",
            [*pytest_base, "test_runner/regress/test_compatibility.py", "-k", "test_create_snapshot and 19"],
        ),
        (
            "Q3_core_v19",
            [
                *pytest_base,
                f"-n{args.workers}",
                "--dist=loadgroup",
                "test_runner/regress/test_branching.py",
                "test_runner/regress/test_pitr_gc.py",
                "test_runner/regress/test_replica_promotes.py",
                "test_runner/regress/test_logical_replication.py",
            ],
        ),
    ]

    summary: list[tuple[str, int]] = []
    for name, cmd in suites:
        print(f"\n================ {name} ================", flush=True)
        r = run(cmd, cwd=neon_dir, env=env, run_as=args.run_as, check=False)
        summary.append((name, r.returncode))

    # Archive the generated v19 compatibility snapshot if present.
    snap_dirs = list(out_dir.glob("compatibility_snapshot_pg*"))
    if snap_dirs:
        archive = work_dir / "v19-compat-snapshot-x86_64.tar.zst"
        run(
            ["tar", "--zstd", "-cf", str(archive), "-C", str(out_dir), *[d.name for d in snap_dirs]],
            cwd=work_dir,
            env=env,
            run_as=args.run_as,
        )
        print(f"\nArchived compatibility snapshot: {archive} ({archive.stat().st_size / 1024 / 1024:.1f} MB)", flush=True)

    print("\n================ Stage 3 Summary ================", flush=True)
    failed = False
    for name, rc in summary:
        print(f"  {name}: {'PASS' if rc == 0 else f'FAIL (rc={rc})'}", flush=True)
        if rc != 0:
            failed = True
    if failed:
        sys.exit(1)


if __name__ == "__main__":
    main()
