# Extracts what one extension stage of neon's compute/compute-node.Dockerfile
# adds to /usr/local/pgsql, compared with the pg-build stage it starts from.
# Built by build.sh through `docker buildx bake`, with the contexts `base`
# (target pg-build) and `ext` (the extension's *-build target).
FROM base AS diff
COPY --from=ext /usr/local/pgsql /ext
RUN set -eu; mkdir /out; cd /ext; \
    find . \( -type f -o -type l \) | sort | while IFS= read -r f; do \
      b="/usr/local/pgsql/${f#./}"; \
      if { [ ! -e "$b" ] && [ ! -L "$b" ]; } || ! cmp -s "$f" "$b"; then printf '%s\n' "${f#./}"; fi; \
    done > /out/files.txt; \
    tar -c -T /out/files.txt -f /out/files.tar

FROM scratch
COPY --from=diff /out/ /
