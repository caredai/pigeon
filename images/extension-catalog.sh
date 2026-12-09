#!/usr/bin/env bash
# Prints the extension catalog of a compute image as JSON: one entry per
# control file in /usr/local/share/extension, sorted by name, with the
# fields Pigeon's capability API reports (libs/neon/extensions). Pigeon
# embeds the output for the published images in
# libs/neon/extensions/v<PG>.json; the e2e workflow checks it against the
# image it runs.
#
# Usage: extension-catalog.sh IMAGE > libs/neon/extensions/v19.json
set -euo pipefail
image=$1
docker run --rm --entrypoint sh "$image" -c '
  cd /usr/local/share/extension && for f in *.control; do printf "@@ %s\n" "$f"; cat "$f"; echo; done' |
python3 -I -c '
import json, re, sys
exts, cur = [], None
for line in sys.stdin:
    line = line.rstrip("\n")
    if line.startswith("@@ "):
        cur = {"name": line[3:-len(".control")]}
        exts.append(cur)
        continue
    m = None if line.lstrip().startswith("#") else re.match(r"\s*([a-z_]+)\s*=\s*(.*?)\s*$", line)
    if not m or cur is None:
        continue
    k, v = m.groups()
    if v.startswith("\x27") and v.endswith("\x27"):
        v = v[1:-1].replace("\x27\x27", "\x27")
    cur[k] = v
out = []
for e in sorted(exts, key=lambda e: e["name"]):
    out.append({
        "name": e["name"],
        "default_version": e.get("default_version", ""),
        "comment": e.get("comment", ""),
        "trusted": e.get("trusted", "false").lower() in ("true", "on", "yes", "1"),
        "superuser": e.get("superuser", "true").lower() in ("true", "on", "yes", "1"),
        "requires": sorted(r.strip() for r in e.get("requires", "").split(",") if r.strip()),
    })
json.dump(out, sys.stdout, indent=1)
sys.stdout.write("\n")
'
