# Pigeon's control-plane image (architecture §3): one static binary
# (CGO_ENABLED=0) on scratch, running as a non-root user. Build it from the
# repository root, since apps/server replaces the libs/* modules with their
# local directories:
#
#   docker build -f apps/server/Dockerfile -t pigeon:dev --build-arg VERSION=$(git describe --always --dirty) .
#
# The Go toolchain matches mise.toml.

ARG GO_IMAGE=golang:1.27.2

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY libs/ libs/
COPY apps/server/ apps/server/
WORKDIR /src/apps/server
# The module builds on its own (GOWORK=off), as tidy-check verifies.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
      -ldflags "-s -w -X github.com/caredai/pigeon/apps/server/internal/cli.Version=${VERSION}" \
      -o /out/pigeon ./cmd/pigeon

FROM scratch
# CA roots for TLS to Valkey, the metadata store or storage endpoints.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/pigeon /pigeon
# nonroot, as in distroless. The Docker compute runtime needs the Docker
# socket; grant it with the socket's group (deploy/compose does).
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/pigeon"]
CMD ["serve"]
