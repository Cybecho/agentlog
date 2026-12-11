# syntax=docker/dockerfile:1
# AgentLog central server image (OCI). Works with Podman and Docker.
#
#   podman build -t agentlog-server -f Containerfile .
#   docker build -t agentlog-server -f Containerfile .

ARG GO_VERSION=1.27

# ---------- build stage ----------
FROM --platform=$BUILDPLATFORM docker.io/library/golang:${GO_VERSION}-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
ARG COMMIT=none
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/agentlog-server ./cmd/agentlog-server

# Prepare an empty /data owned by distroless "nonroot" (uid/gid 65532).
RUN mkdir -p /out/data && chown 65532:65532 /out/data

# ---------- runtime stage ----------
FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="agentlog-server" \
      org.opencontainers.image.description="AgentLog central server: multi-machine AI agent work journal & calendar" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.source="https://github.com/Cybecho/agentlog"

COPY --from=build /out/agentlog-server /agentlog-server
COPY --from=build --chown=65532:65532 /out/data /data

ENV AGENTLOG_LISTEN_ADDR=:8080 \
    AGENTLOG_DATA_DIR=/data

EXPOSE 8080
VOLUME ["/data"]
USER nonroot:nonroot

# distroless has no shell/curl: the server binary performs its own probe.
# `agentlog-server --healthcheck` GETs http://127.0.0.1:8080/healthz and exits 0/1.
# Note: Podman ignores HEALTHCHECK when building in the default OCI format;
# build with `--format docker` or set HealthCmd= in the Quadlet unit instead.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/agentlog-server", "--healthcheck"]

ENTRYPOINT ["/agentlog-server"]
