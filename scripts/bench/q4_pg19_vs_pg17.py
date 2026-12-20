#!/usr/bin/env python3
"""Q4 Benchmark Suite: PostgreSQL 19 vs PostgreSQL 17 on Neon (pg19-dev-plan Q4/N9).

Runs alternating rounds of v17 and v19 on fresh `neon_local` instances with
production-like compute settings (`shared_buffers=128MB`, `1 GB` LFC,
`wal_level=replica`, PG 19 default `io_method=worker`), measuring:

  1. pgbench:
     - `pgbench -i -s <scale>` initialization time (s)
     - `simple-update` (-N) throughput (TPS)
     - `select-only` (-S) throughput (TPS)
  2. Bulk ingestion & cold scan:
     - `CREATE TABLE AS` of 5,000,000 rows (s)
     - `CREATE INDEX` on 5,000,000 rows (s)
     - Client `COPY ... FROM STDIN` of 2,000,000 rows (s)
     - Cold full table scan after endpoint restart with cleared LFC (s)
  3. Cold start / scale-from-zero latency:
     - Stop + start endpoint N times, measuring wall-clock start-to-SELECT-1 (ms)

Outputs `results.json`, `results.csv`, and a Markdown summary table checking
the M3 gate (regression <= 5%).
"""

from __future__ import annotations

import argparse
import csv
import ctypes
import json
import os
import pathlib
import platform
import pwd
import re
import shutil
import statistics
import subprocess
import sys
import time
from typing import Any


def io_uring_supported() -> bool:
    try:
        libc = ctypes.CDLL("libc.so.6", use_errno=True)

        class _Params(ctypes.Structure):
            _fields_ = [("buf", ctypes.c_byte * 120)]

        p = _Params()
        fd = libc.syscall(425, 4, ctypes.byref(p))  # __NR_io_uring_setup on x86_64
        if fd >= 0:
            os.close(fd)
            return True
    except Exception:
        pass
    return False


def drop_privs_kwargs(run_as: str | None) -> dict[str, Any]:
    if not run_as or os.getuid() != 0:
        return {}
    pw = pwd.getpwnam(run_as)
    return {"user": pw.pw_uid, "group": pw.pw_gid}


def run_cmd(
    cmd: list[str],
    *,
    env: dict[str, str],
    run_as: str | None = None,
    input_data: str | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    r = subprocess.run(
        cmd,
        env=env,
        text=True,
        input=input_data,
        capture_output=True,
        check=False,
        **drop_privs_kwargs(run_as),
    )
    if check and r.returncode != 0:
        raise RuntimeError(
            f"Command {cmd} failed (rc={r.returncode}):\n"
            f"--- stdout ---\n{r.stdout}\n--- stderr ---\n{r.stderr}"
        )
    return r


def psql_bin(pg_distrib: pathlib.Path, ver: int) -> str:
    return str(pg_distrib / f"v{ver}" / "bin" / "psql")


def pgbench_bin(pg_distrib: pathlib.Path, ver: int) -> str:
    return str(pg_distrib / f"v{ver}" / "bin" / "pgbench")


def psql_exec(
    pg_distrib: pathlib.Path,
    ver: int,
    port: int,
    sql: str,
    *,
    env: dict[str, str],
    run_as: str | None,
) -> tuple[float, str]:
    t0 = time.perf_counter()
    r = run_cmd(
        [psql_bin(pg_distrib, ver), "-h", "127.0.0.1", "-p", str(port), "-U", "cloud_admin", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-At", "-c", sql],
        env=env,
        run_as=run_as,
    )
    return time.perf_counter() - t0, r.stdout.strip()


def parse_pgbench_tps(output: str) -> float:
    m = re.search(r"tps\s*=\s*([0-9]+(?:\.[0-9]+)?)", output)
    if not m:
        raise RuntimeError(f"Could not parse TPS from pgbench output:\n{output}")
    return float(m.group(1))


def configure_pageserver_std_fs(repo_dir: pathlib.Path) -> None:
    ps_toml = repo_dir / "pageserver_1" / "pageserver.toml"
    if not ps_toml.exists():
        return
    txt = ps_toml.read_text()
    if "virtual_file_io_engine" not in txt:
        txt += '\nvirtual_file_io_engine = "std-fs"\n'
        ps_toml.write_text(txt)


def configure_endpoint_gucs(repo_dir: pathlib.Path, ep_id: str, ver: int) -> None:
    conf = repo_dir / "endpoints" / ep_id / "postgresql.conf"
    lines = [
        "",
        "# Q4 benchmark settings",
        "shared_buffers = '128MB'",
        "neon.max_file_cache_size = '1GB'",
        "neon.file_cache_size_limit = '1GB'",
        "wal_level = 'replica'",
    ]
    if ver >= 19:
        lines.append("io_method = 'worker'")
    with conf.open("a") as f:
        f.write("\n".join(lines) + "\n")


def clear_lfc(repo_dir: pathlib.Path, ep_id: str) -> None:
    ep_dir = repo_dir / "endpoints" / ep_id
    for name in ("file_cache", "pgdata/file_cache"):
        p = ep_dir / name
        if p.exists():
            p.unlink()


def run_one_round(
    *,
    ver: int,
    round_idx: int,
    dist_dir: pathlib.Path,
    base_dir: pathlib.Path,
    port: int,
    pgbench_scale: int,
    pgbench_time: int,
    pgbench_clients: int,
    ctas_rows: int,
    copy_rows: int,
    cold_starts: int,
    use_std_fs: bool,
    run_as: str | None,
) -> dict[str, Any]:
    neon_bin = dist_dir / "bin"
    pg_distrib = dist_dir / "pg_install"
    neon_local = str(neon_bin / "neon_local")

    repo_dir = base_dir / f"round{round_idx}_v{ver}"
    if repo_dir.exists():
        shutil.rmtree(repo_dir)

    env = os.environ.copy()
    env["NEON_REPO_DIR"] = str(repo_dir)
    env["NEON_BIN"] = str(neon_bin)
    env["POSTGRES_DISTRIB_DIR"] = str(pg_distrib)
    env["PATH"] = f"{neon_bin}:{pg_distrib / f'v{ver}' / 'bin'}:{env.get('PATH', '')}"
    env["LD_LIBRARY_PATH"] = str(pg_distrib / f"v{ver}" / "lib")

    ep_id = "main"
    metrics: dict[str, Any] = {
        "pg_version": ver,
        "round": round_idx,
        "io_engine": "std-fs" if use_std_fs else "tokio-epoll-uring",
    }

    print(f"\n=== Round {round_idx} | PG {ver} (repo={repo_dir}) ===", flush=True)
    try:
        run_cmd([neon_local, "init"], env=env, run_as=run_as)
        if use_std_fs:
            configure_pageserver_std_fs(repo_dir)
        run_cmd([neon_local, "start", "--start-timeout", "60s"], env=env, run_as=run_as)
        run_cmd([neon_local, "tenant", "create", "--pg-version", str(ver), "--set-default"], env=env, run_as=run_as)
        run_cmd(
            [neon_local, "endpoint", "create", ep_id, "--pg-version", str(ver), "--pg-port", str(port)],
            env=env,
            run_as=run_as,
        )
        configure_endpoint_gucs(repo_dir, ep_id, ver)
        run_cmd([neon_local, "endpoint", "start", ep_id, "--start-timeout", "60s"], env=env, run_as=run_as)

        _, server_ver = psql_exec(pg_distrib, ver, port, "SHOW server_version;", env=env, run_as=run_as)
        _, sb = psql_exec(pg_distrib, ver, port, "SHOW shared_buffers;", env=env, run_as=run_as)
        _, lfc = psql_exec(pg_distrib, ver, port, "SHOW neon.file_cache_size_limit;", env=env, run_as=run_as)
        print(f"  Connected: PG {server_ver}, shared_buffers={sb}, lfc_limit={lfc}", flush=True)

        # 1. pgbench -i
        t0 = time.perf_counter()
        run_cmd(
            [pgbench_bin(pg_distrib, ver), "-h", "127.0.0.1", "-p", str(port), "-U", "cloud_admin", "-i", "-s", str(pgbench_scale), "postgres"],
            env=env,
            run_as=run_as,
        )
        metrics["pgbench_init_s"] = round(time.perf_counter() - t0, 3)
        print(f"  pgbench -i -s {pgbench_scale}: {metrics['pgbench_init_s']:.3f}s", flush=True)

        # 2. pgbench simple-update (-N)
        r_upd = run_cmd(
            [
                pgbench_bin(pg_distrib, ver),
                "-h", "127.0.0.1", "-p", str(port), "-U", "cloud_admin",
                "-c", str(pgbench_clients), "-j", str(min(4, pgbench_clients)),
                "-T", str(pgbench_time), "-N", "postgres",
            ],
            env=env,
            run_as=run_as,
        )
        metrics["pgbench_simple_update_tps"] = round(parse_pgbench_tps(r_upd.stdout), 2)
        print(f"  pgbench simple-update: {metrics['pgbench_simple_update_tps']:.2f} TPS", flush=True)

        # 3. pgbench select-only (-S) with brief warmup to avoid post-update jitter
        run_cmd(
            [
                pgbench_bin(pg_distrib, ver),
                "-h", "127.0.0.1", "-p", str(port), "-U", "cloud_admin",
                "-c", str(pgbench_clients), "-j", str(min(4, pgbench_clients)),
                "-T", "5", "-S", "postgres",
            ],
            env=env,
            run_as=run_as,
        )
        r_sel = run_cmd(
            [
                pgbench_bin(pg_distrib, ver),
                "-h", "127.0.0.1", "-p", str(port), "-U", "cloud_admin",
                "-c", str(pgbench_clients), "-j", str(min(4, pgbench_clients)),
                "-T", str(pgbench_time), "-S", "postgres",
            ],
            env=env,
            run_as=run_as,
        )
        metrics["pgbench_select_only_tps"] = round(parse_pgbench_tps(r_sel.stdout), 2)
        print(f"  pgbench select-only:   {metrics['pgbench_select_only_tps']:.2f} TPS", flush=True)

        # 4. Bulk CREATE TABLE AS
        ctas_s, _ = psql_exec(
            pg_distrib,
            ver,
            port,
            f"CREATE TABLE bulk_ctas AS SELECT g AS id, (g % 10000)::bigint AS v, repeat('x', 40) AS pad FROM generate_series(1, {ctas_rows}) AS g;",
            env=env,
            run_as=run_as,
        )
        metrics["bulk_ctas_s"] = round(ctas_s, 3)
        print(f"  bulk CTAS ({ctas_rows} rows): {ctas_s:.3f}s", flush=True)

        # 5. CREATE INDEX
        idx_s, _ = psql_exec(
            pg_distrib,
            ver,
            port,
            "CREATE INDEX bulk_ctas_v_idx ON bulk_ctas (v);",
            env=env,
            run_as=run_as,
        )
        metrics["bulk_create_index_s"] = round(idx_s, 3)
        print(f"  bulk CREATE INDEX:     {idx_s:.3f}s", flush=True)

        # 6. Client COPY FROM STDIN
        psql_exec(
            pg_distrib,
            ver,
            port,
            "CREATE TABLE bulk_copy (id bigint, v bigint, pad text);",
            env=env,
            run_as=run_as,
        )
        copy_file = repo_dir / "copy_input.tsv"
        with copy_file.open("w") as f:
            pad = "y" * 40
            for i in range(1, copy_rows + 1):
                f.write(f"{i}\t{i % 10000}\t{pad}\n")
        if run_as and os.getuid() == 0:
            pw = pwd.getpwnam(run_as)
            os.chown(copy_file, pw.pw_uid, pw.pw_gid)

        t0 = time.perf_counter()
        with copy_file.open("r") as f_in:
            subprocess.run(
                [
                    psql_bin(pg_distrib, ver),
                    "-h", "127.0.0.1", "-p", str(port), "-U", "cloud_admin", "-d", "postgres",
                    "-v", "ON_ERROR_STOP=1", "-c", "COPY bulk_copy FROM STDIN",
                ],
                stdin=f_in,
                env=env,
                capture_output=True,
                check=True,
                **drop_privs_kwargs(run_as),
            )
        metrics["bulk_copy_s"] = round(time.perf_counter() - t0, 3)
        copy_file.unlink(missing_ok=True)
        print(f"  bulk COPY ({copy_rows} rows): {metrics['bulk_copy_s']:.3f}s", flush=True)

        # 7. Cold full scan after endpoint restart + LFC cleared
        run_cmd([neon_local, "endpoint", "stop", ep_id], env=env, run_as=run_as)
        clear_lfc(repo_dir, ep_id)
        run_cmd([neon_local, "endpoint", "start", ep_id, "--start-timeout", "60s"], env=env, run_as=run_as)
        scan_s, scan_out = psql_exec(
            pg_distrib,
            ver,
            port,
            "SELECT count(*), sum(v) FROM bulk_ctas;",
            env=env,
            run_as=run_as,
        )
        metrics["cold_full_scan_s"] = round(scan_s, 3)
        print(f"  cold full scan:        {scan_s:.3f}s ({scan_out})", flush=True)

        # 8. Cold start latency (N stop/start cycles)
        start_ms_list: list[float] = []
        for i in range(cold_starts):
            run_cmd([neon_local, "endpoint", "stop", ep_id], env=env, run_as=run_as)
            clear_lfc(repo_dir, ep_id)
            t0 = time.perf_counter()
            run_cmd([neon_local, "endpoint", "start", ep_id, "--start-timeout", "60s"], env=env, run_as=run_as)
            psql_exec(pg_distrib, ver, port, "SELECT 1;", env=env, run_as=run_as)
            elapsed_ms = (time.perf_counter() - t0) * 1000.0
            start_ms_list.append(round(elapsed_ms, 1))
        metrics["cold_start_ms_samples"] = start_ms_list
        metrics["cold_start_median_ms"] = round(statistics.median(start_ms_list), 1)
        metrics["cold_start_mean_ms"] = round(statistics.mean(start_ms_list), 1)
        print(
            f"  cold start ({cold_starts}x):     median={metrics['cold_start_median_ms']:.1f}ms, "
            f"mean={metrics['cold_start_mean_ms']:.1f}ms, samples={start_ms_list}",
            flush=True,
        )

    finally:
        # Always stop neon_local and clean up repo_dir so disk stays clean.
        run_cmd([neon_local, "stop", "--mode", "immediate"], env=env, run_as=run_as, check=False)
        shutil.rmtree(repo_dir, ignore_errors=True)

    return metrics


def summarize(rows: list[dict[str, Any]], gate_pct: float = 5.0) -> tuple[str, bool]:
    # (metric_key, label, unit, higher_is_better)
    specs = [
        ("pgbench_init_s", "pgbench -i", "s", False),
        ("pgbench_simple_update_tps", "pgbench simple-update", "TPS", True),
        ("pgbench_select_only_tps", "pgbench select-only", "TPS", True),
        ("bulk_ctas_s", "Bulk CTAS (5M rows)", "s", False),
        ("bulk_create_index_s", "Bulk CREATE INDEX", "s", False),
        ("bulk_copy_s", "Bulk COPY (2M rows)", "s", False),
        ("cold_full_scan_s", "Cold full scan", "s", False),
        ("cold_start_median_ms", "Cold start (median)", "ms", False),
    ]
    v17_rows = [r for r in rows if r["pg_version"] == 17]
    v19_rows = [r for r in rows if r["pg_version"] == 19]

    lines = [
        "| Metric | PG 17 mean | PG 19 mean | Delta | Regression | Gate (<= 5%) |",
        "| :--- | ---: | ---: | ---: | ---: | :---: |",
    ]
    all_pass = True
    for key, label, unit, higher_is_better in specs:
        m17 = statistics.mean(r[key] for r in v17_rows)
        m19 = statistics.mean(r[key] for r in v19_rows)
        delta_pct = ((m19 - m17) / m17) * 100.0
        regression_pct = (-delta_pct) if higher_is_better else delta_pct
        passed = regression_pct <= gate_pct
        if not passed:
            all_pass = False
        status = "PASS" if passed else "FAIL"
        lines.append(
            f"| {label} ({unit}) | {m17:.2f} | {m19:.2f} | {delta_pct:+.2f}% | {regression_pct:+.2f}% | {status} |"
        )
    return "\n".join(lines), all_pass


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--dist-dir", type=pathlib.Path, default=pathlib.Path("/content/pigeon-bench/dist"))
    ap.add_argument("--out-dir", type=pathlib.Path, default=pathlib.Path("/content/pigeon-bench/results"))
    ap.add_argument("--work-dir", type=pathlib.Path, default=None, help="Directory for ephemeral neon_local repos (defaults to /dev/shm/pigeon-bench-runs if >= 8 GiB free, else /content/pigeon-bench/runs)")
    ap.add_argument("--rounds", type=int, default=3, help="Number of alternating rounds per version")
    ap.add_argument("--port", type=int, default=55432)
    ap.add_argument("--pgbench-scale", type=int, default=50)
    ap.add_argument("--pgbench-time", type=int, default=30)
    ap.add_argument("--pgbench-clients", type=int, default=8)
    ap.add_argument("--ctas-rows", type=int, default=5_000_000)
    ap.add_argument("--copy-rows", type=int, default=2_000_000)
    ap.add_argument("--cold-starts", type=int, default=10)
    ap.add_argument("--run-as", default="neon")
    ap.add_argument("--gate-pct", type=float, default=5.0)
    args = ap.parse_args()

    if args.work_dir is None:
        shm = pathlib.Path("/dev/shm")
        if shm.is_dir() and shutil.disk_usage(shm).free >= 8 * 1024**3:
            args.work_dir = shm / "pigeon-bench-runs"
        else:
            args.work_dir = pathlib.Path("/content/pigeon-bench/runs")

    args.out_dir.mkdir(parents=True, exist_ok=True)
    args.work_dir.mkdir(parents=True, exist_ok=True)
    if args.run_as and os.getuid() == 0:
        pw = pwd.getpwnam(args.run_as)
        os.chown(args.work_dir, pw.pw_uid, pw.pw_gid)

    use_std_fs = not io_uring_supported()
    print(f"Host: {platform.machine()}, CPUs={os.cpu_count()}, kernel={platform.release()}, io_engine={'std-fs' if use_std_fs else 'tokio-epoll-uring'}", flush=True)

    rows: list[dict[str, Any]] = []
    for r in range(1, args.rounds + 1):
        # Alternate order each round (17->19, 19->17, 17->19) to eliminate drift bias.
        order = (17, 19) if r % 2 == 1 else (19, 17)
        for ver in order:
            row = run_one_round(
                ver=ver,
                round_idx=r,
                dist_dir=args.dist_dir,
                base_dir=args.work_dir,
                port=args.port,
                pgbench_scale=args.pgbench_scale,
                pgbench_time=args.pgbench_time,
                pgbench_clients=args.pgbench_clients,
                ctas_rows=args.ctas_rows,
                copy_rows=args.copy_rows,
                cold_starts=args.cold_starts,
                use_std_fs=use_std_fs,
                run_as=args.run_as,
            )
            rows.append(row)

    payload = {
        "host": {
            "arch": platform.machine(),
            "cpus": os.cpu_count(),
            "kernel": platform.release(),
            "io_engine": "std-fs" if use_std_fs else "tokio-epoll-uring",
        },
        "config": {
            "rounds": args.rounds,
            "pgbench_scale": args.pgbench_scale,
            "pgbench_time": args.pgbench_time,
            "pgbench_clients": args.pgbench_clients,
            "ctas_rows": args.ctas_rows,
            "copy_rows": args.copy_rows,
            "cold_starts": args.cold_starts,
        },
        "rounds": rows,
    }
    (args.out_dir / "results.json").write_text(json.dumps(payload, indent=2) + "\n")

    fieldnames = [
        "round",
        "pg_version",
        "io_engine",
        "pgbench_init_s",
        "pgbench_simple_update_tps",
        "pgbench_select_only_tps",
        "bulk_ctas_s",
        "bulk_create_index_s",
        "bulk_copy_s",
        "cold_full_scan_s",
        "cold_start_median_ms",
        "cold_start_mean_ms",
    ]
    with (args.out_dir / "results.csv").open("w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=fieldnames, extrasaction="ignore")
        w.writeheader()
        w.writerows(rows)

    table, all_pass = summarize(rows, gate_pct=args.gate_pct)
    (args.out_dir / "summary.md").write_text(table + "\n")
    print("\n=== Q4 Summary (PG 19 vs PG 17) ===\n", flush=True)
    print(table, flush=True)
    print(f"\nOverall Q4 gate (<= {args.gate_pct:.1f}% regression): {'PASS' if all_pass else 'FAIL'}", flush=True)
    if not all_pass:
        sys.exit(1)


if __name__ == "__main__":
    main()
