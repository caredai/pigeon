# neon:local for the compose stack, from binaries already built in the
# local build container (AGENTS.md, "Local Build Container"). build.sh next
# to this file copies them into a context and builds this; it needs no
# network beyond the build-tools image, which the container already uses.
# The layout matches ../neon/Dockerfile: binaries in /usr/local/bin,
# PostgreSQL 19 in /usr/local/v19 and the v17 baseline in /usr/local/v17
# (the pageserver runs initdb of the timeline's version), user neon,
# workdir /data.
FROM ghcr.io/neondatabase/build-tools:pinned-bookworm
USER root
WORKDIR /data
RUN (id neon >/dev/null 2>&1 || useradd -d /data neon) && chown -R neon:neon /data
COPY --chown=neon:neon bin/ /usr/local/bin/
COPY v19/ /usr/local/v19/
COPY v17/ /usr/local/v17/
RUN mkdir -p /data/.neon/ && \
  echo "id=1234" > /data/.neon/identity.toml && \
  printf "broker_endpoint='http://storage_broker:50051'\npg_distrib_dir='/usr/local/'\nlisten_pg_addr='0.0.0.0:6400'\nlisten_http_addr='0.0.0.0:9898'\navailability_zone='local'\n" > /data/.neon/pageserver.toml && \
  chown -R neon:neon /data/.neon
VOLUME ["/data"]
USER neon
EXPOSE 6400 9898
ENV LD_LIBRARY_PATH=/usr/local/v19/lib
CMD ["/usr/local/bin/pageserver", "-D", "/data/.neon"]
