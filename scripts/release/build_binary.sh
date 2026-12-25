#!/usr/bin/env bash
# Builds the pgscope release tarball and its .sha256 for one target:
#   bash scripts/release/build_binary.sh <darwin|linux> <amd64|arm64> [dist]
# VERSION comes from the environment (0.0.0-dev by default). darwin builds only on macOS;
# linux builds in Docker Buildx, with the Dockerfile's binary stage.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

TARGET_OS="${1:-$(uname -s | tr '[:upper:]' '[:lower:]')}"
case "${2:-$(uname -m)}" in
  x86_64|amd64) TARGET_ARCH="amd64" ;;
  aarch64|arm64) TARGET_ARCH="arm64" ;;
  *) echo "Error: unsupported architecture ${2:-$(uname -m)}" >&2; exit 1 ;;
esac
OUTPUT_DIR="${3:-${REPO_ROOT}/dist}"
VERSION="${VERSION:-0.0.0-dev}"
mkdir -p "${OUTPUT_DIR}"
OUTPUT_DIR="$(cd "${OUTPUT_DIR}" && pwd)"

echo "==> Building pgscope ${VERSION} for ${TARGET_OS}_${TARGET_ARCH}"

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR}"' EXIT

case "${TARGET_OS}" in
  darwin)
    if [[ "$(uname -s)" != "Darwin" ]]; then
      echo "Error: darwin binaries build only on macOS" >&2
      exit 1
    fi
    # 13.0 is the oldest macOS the Go toolchain supports; without it the binary needs the SDK's macOS.
    (cd "${REPO_ROOT}" && MACOSX_DEPLOYMENT_TARGET=13.0 CGO_ENABLED=1 GOOS=darwin GOARCH="${TARGET_ARCH}" \
      go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "${WORK_DIR}/pgscope" ./cmd/pgscope)
    EXPECTED_ARCH="$([[ "${TARGET_ARCH}" == amd64 ]] && echo x86_64 || echo arm64)"
    ;;
  linux)
    docker buildx build --platform "linux/${TARGET_ARCH}" --build-arg "VERSION=${VERSION}" \
      --target binary --output "type=local,dest=${WORK_DIR}" "${REPO_ROOT}"
    EXPECTED_ARCH="$([[ "${TARGET_ARCH}" == amd64 ]] && echo x86-64 || echo aarch64)"
    ;;
  *)
    echo "Error: unsupported OS ${TARGET_OS}" >&2
    exit 1
    ;;
esac

BINARY="${WORK_DIR}/pgscope"
DESCRIPTION="$(file -b "${BINARY}")"
echo "==> ${DESCRIPTION}"
if [[ "${DESCRIPTION}" != *"${EXPECTED_ARCH}"* ]]; then
  echo "Error: the binary is not ${EXPECTED_ARCH}" >&2
  exit 1
fi
if [[ "${TARGET_OS}" == linux && "${DESCRIPTION}" != *"statically linked"* ]]; then
  echo "Error: the linux binary is not statically linked" >&2
  exit 1
fi

# Run --version when this machine can: same OS, and the same architecture or Rosetta.
HOST_OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
HOST_ARCH="$(uname -m)"
CAN_RUN=false
if [[ "${HOST_OS}" == "${TARGET_OS}" ]]; then
  case "${TARGET_ARCH}:${HOST_ARCH}" in
    amd64:x86_64 | arm64:arm64 | arm64:aarch64) CAN_RUN=true ;;
    amd64:arm64) if [[ "${HOST_OS}" == darwin ]] && arch -x86_64 /usr/bin/true 2>/dev/null; then CAN_RUN=true; fi ;;
  esac
fi
if [[ "${CAN_RUN}" == true ]]; then
  GOT="$("${BINARY}" --version)"
  if [[ "${GOT}" != "${VERSION}" ]]; then
    echo "Error: --version printed ${GOT}, want ${VERSION}" >&2
    exit 1
  fi
  echo "==> --version: ${GOT}"
else
  echo "==> --version skipped: this machine cannot run ${TARGET_OS}_${TARGET_ARCH}"
fi

ARCHIVE_NAME="pgscope_${VERSION}_${TARGET_OS}_${TARGET_ARCH}.tar.gz"
tar -czf "${OUTPUT_DIR}/${ARCHIVE_NAME}" -C "${WORK_DIR}" pgscope
if command -v sha256sum >/dev/null 2>&1; then
  (cd "${OUTPUT_DIR}" && sha256sum "${ARCHIVE_NAME}" > "${ARCHIVE_NAME}.sha256")
else
  (cd "${OUTPUT_DIR}" && shasum -a 256 "${ARCHIVE_NAME}" > "${ARCHIVE_NAME}.sha256")
fi

echo "==> Built ${OUTPUT_DIR}/${ARCHIVE_NAME}"
cat "${OUTPUT_DIR}/${ARCHIVE_NAME}.sha256"
