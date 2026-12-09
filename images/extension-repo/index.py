"""Turns the per-stage file trees from build.sh into bundles and ext_index.json.

stages/<stage>/files.tar holds what a stage added under /usr/local/pgsql.
Every control file in share/extension names an extension; each gets its own
archive (compute_ctl fetches <ext>.tar.zst by name), holding the stage's
share/extension and lib files. library_index maps each shared library to the
extension it belongs to, as compute_ctl expects for LOAD and
shared_preload_libraries.
"""
import io
import json
import pathlib
import re
import subprocess
import sys
import tarfile

stages_dir, out_dir, tag, arch, pg = sys.argv[1:]
stages_dir, out_dir = pathlib.Path(stages_dir), pathlib.Path(out_dir)
(out_dir / "extensions").mkdir(parents=True, exist_ok=True)

index = {"public_extensions": [], "library_index": {}, "extension_data": {}}
skipped = {}
for stage in sorted(p for p in stages_dir.iterdir() if p.is_dir()):
    with tarfile.open(stage / "files.tar") as src:
        members = [m for m in src.getmembers() if m.isfile() or m.issym()]
        keep = [m for m in members if m.name.startswith(("share/extension/", "lib/"))]
        other = [m.name for m in members if m not in keep]
        if other:
            skipped[stage.name] = other
        controls = {m.name.split("/")[-1]: src.extractfile(m).read().decode()
                    for m in keep if m.isfile() and m.name.startswith("share/extension/")
                    and m.name.endswith(".control")}
        if not controls:
            print(f"{stage.name}: no control file, skipped", file=sys.stderr)
            continue
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode="w") as dst:
            for m in keep:
                dst.addfile(m, src.extractfile(m) if m.isfile() else None)
    archive = subprocess.run(["zstd", "-19", "-q", "-c"], input=buf.getvalue(),
                             check=True, capture_output=True).stdout
    exts = sorted(c[: -len(".control")] for c in controls)
    libs = sorted({re.sub(r"\.so.*$", "", m.name.split("/")[-1]) for m in keep
                   if m.name.startswith("lib/") and ".so" in m.name and "/" not in m.name[4:]})
    for ext in exts:
        (out_dir / "extensions" / f"{ext}.tar.zst").write_bytes(archive)
        index["public_extensions"].append(ext)
        index["extension_data"][ext] = {
            "control_data": {f"{ext}.control": controls[f"{ext}.control"]},
            "archive_path": f"{tag}/{arch}/{pg}/extensions/{ext}.tar.zst",
        }
    for lib in libs:
        index["library_index"][lib] = lib if lib in exts else exts[0]
    print(f"{stage.name}: {', '.join(exts)} ({len(archive)} bytes)")

index["public_extensions"].sort()
(out_dir / "ext_index.json").write_text(json.dumps(index, indent=2, sort_keys=True) + "\n")
for stage, names in skipped.items():
    print(f"{stage}: {len(names)} files outside share/extension and lib not bundled, e.g. {names[:3]}",
          file=sys.stderr)
