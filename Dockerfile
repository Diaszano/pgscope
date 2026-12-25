# Builds the static Linux binary for each platform without emulation: the build stage runs on the
# machine's own platform and cross-compiles the C parser with the gcc of the target.
#   image:    docker buildx build --platform linux/amd64,linux/arm64 .
#   binaries: docker buildx build --platform linux/amd64,linux/arm64 --target binary --output type=local,dest=dist/linux .
# The Go version must match mise.toml (mise run lint checks it).
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
RUN apt-get update \
  && apt-get install -y --no-install-recommends \
    gcc-x86-64-linux-gnu libc6-dev-amd64-cross gcc-aarch64-linux-gnu libc6-dev-arm64-cross \
  && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
ARG TARGETARCH
ARG VERSION=0.0.0-dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
  case "$TARGETARCH" in \
    amd64) export CC=x86_64-linux-gnu-gcc ;; \
    arm64) export CC=aarch64-linux-gnu-gcc ;; \
    *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
  esac \
  && CGO_ENABLED=1 GOOS=linux GOARCH="$TARGETARCH" go build -trimpath -tags netgo,osusergo \
    -ldflags "-s -w -X main.version=$VERSION -linkmode external -extldflags -static" \
    -o /pgscope ./cmd/pgscope

FROM scratch AS binary
COPY --from=build /pgscope /pgscope

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /pgscope /usr/local/bin/pgscope

ARG TARGETPLATFORM
ARG REVISION
ARG VERSION
LABEL org.opencontainers.image.title="pgscope"
LABEL org.opencontainers.image.description="pgscope MCP server with Security Hardening, Query Budgets and Pagination (${TARGETPLATFORM})"
LABEL org.opencontainers.image.source="https://github.com/diaszano/pgscope"
LABEL org.opencontainers.image.revision="${REVISION}"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.licenses="MIT"
LABEL org.opencontainers.image.authors="Diaszano (based on postgres-mcp by Johann Schleier-Smith, Crystal DBA)"
LABEL org.opencontainers.image.vendor="Diaszano"
LABEL org.opencontainers.image.url="https://github.com/diaszano/pgscope"

# The port of --transport=streamable-http; bind it with --streamable-http-host=0.0.0.0.
EXPOSE 8000

# docker run -i --rm ghcr.io/diaszano/pgscope postgres://user:pass@host:5432/dbname
ENTRYPOINT ["/usr/local/bin/pgscope"]
