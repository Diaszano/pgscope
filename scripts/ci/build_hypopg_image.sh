#!/usr/bin/env bash
# Build and verify a PostgreSQL container image with HypoPG extension installed.
# Fails fast if the package or extension is missing or cannot be activated.

set -euo pipefail

PG_VERSION="${1:-16}"
IMAGE_TAG="postgres-hypopg:${PG_VERSION}"
# Override to pull the official image from a mirror when Docker Hub rate-limits the runner.
BASE_IMAGE="${POSTGRES_BASE_IMAGE:-postgres}"

echo "==> Building PostgreSQL ${PG_VERSION} image with HypoPG (${IMAGE_TAG})..."

docker build -t "${IMAGE_TAG}" - <<EOF
FROM ${BASE_IMAGE}:${PG_VERSION}
RUN apt-get update && \
    apt-get install -y --no-install-recommends postgresql-${PG_VERSION}-hypopg && \
    rm -rf /var/lib/apt/lists/*
EOF

echo "==> Verifying HypoPG extension activation in ${IMAGE_TAG}..."
docker run --rm \
  -e POSTGRES_PASSWORD=postgres \
  "${IMAGE_TAG}" \
  bash -c '
    set -euo pipefail
    docker-entrypoint.sh postgres &
    PID=$!
    for i in {1..30}; do
      if pg_isready -U postgres -h 127.0.0.1; then
        break
      fi
      sleep 0.5
    done
    psql -U postgres -h 127.0.0.1 -c "CREATE EXTENSION IF NOT EXISTS hypopg;"
    psql -U postgres -h 127.0.0.1 -c "SELECT hypopg_reset();"
    kill -SIGTERM "$PID"
    wait "$PID"
  '

echo "✅ PostgreSQL ${PG_VERSION} image with HypoPG verified successfully: ${IMAGE_TAG}"
