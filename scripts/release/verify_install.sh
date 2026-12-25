#!/usr/bin/env bash
# Installs a published pgscope release in each supported way and checks that --version prints it:
#   bash scripts/release/verify_install.sh <version>     (e.g. 0.13.0)
# It only reads what is already published: the release tarball, mise, go install, the Homebrew
# cask (macOS only) and the GHCR image (when Docker runs). Everything goes to a temporary
# directory; a cask or image that was not there before is removed at the end.
set -uo pipefail

VERSION="${1:-}"
if [[ ! "${VERSION}" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "usage: $0 <version>, e.g. 0.13.0" >&2
  exit 2
fi

REPO="Diaszano/pgscope"
IMAGE="ghcr.io/diaszano/pgscope:${VERSION}"
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported architecture $(uname -m)" >&2; exit 2 ;;
esac

WORK="$(mktemp -d)"
REMOVE_CASK=false
REMOVE_IMAGE=false
cleanup() {
  if [[ "${REMOVE_CASK}" == true ]]; then brew uninstall --cask pgscope >/dev/null 2>&1; fi
  if [[ "${REMOVE_IMAGE}" == true ]]; then docker rmi "${IMAGE}" >/dev/null 2>&1; fi
  chmod -R u+w "${WORK}" 2>/dev/null # the Go module cache is read-only
  rm -rf "${WORK}"
}
trap cleanup EXIT

FAILED=()
# check <way> <want> <command...>: runs the command in a subshell, with no input, and compares its output.
check() {
  local way=$1 want=$2 got
  shift 2
  if ! got="$("$@" </dev/null 2>"${WORK}/stderr")"; then
    echo "FAIL ${way}: the command failed: $(head -c 500 "${WORK}/stderr")"
    FAILED+=("${way}")
  elif [[ "${got}" != "${want}" ]]; then
    echo "FAIL ${way}: --version printed '$(head -c 200 <<<"${got}")', want '${want}'"
    FAILED+=("${way}")
  else
    echo "ok   ${way}: ${got}"
  fi
}

tarball() {
  local name="pgscope_${VERSION}_${OS}_${ARCH}.tar.gz" dir="${WORK}/tarball"
  mkdir -p "${dir}"
  (
    cd "${dir}" &&
      curl -fsSLO "https://github.com/${REPO}/releases/download/v${VERSION}/${name}" &&
      curl -fsSLO "https://github.com/${REPO}/releases/download/v${VERSION}/${name}.sha256" &&
      if command -v sha256sum >/dev/null; then sha256sum -c "${name}.sha256"; else shasum -a 256 -c "${name}.sha256"; fi >&2 &&
      tar -xzf "${name}"
  ) && "${dir}/pgscope" --version
}

with_mise() {
  # Empty directories, so nothing installed before is reused, and no project mise.toml around.
  cd "${WORK}" && MISE_DATA_DIR="${WORK}/mise/data" MISE_CACHE_DIR="${WORK}/mise/cache" MISE_STATE_DIR="${WORK}/mise/state" \
    MISE_CONFIG_DIR="${WORK}/mise/config" MISE_YES=1 \
    mise exec "github:${REPO}@${VERSION}" -- pgscope --version
}

with_go_install() {
  # A GOBIN of its own: the runner's mise changes the default one.
  cd "${WORK}" && GOBIN="${WORK}/go/bin" GOPATH="${WORK}/go/path" GOFLAGS='' GOMODCACHE='' \
    go install "github.com/${REPO}/cmd/pgscope@v${VERSION}" >&2 && "${WORK}/go/bin/pgscope" --version
}

with_brew() {
  HOMEBREW_NO_AUTO_UPDATE=1 brew install --cask diaszano/tap/pgscope >&2 &&
    "$(brew --prefix)/bin/pgscope" --version
}

with_docker() {
  docker run --rm "${IMAGE}" --version
}

echo "==> Verifying pgscope ${VERSION} on ${OS}_${ARCH}"
check "tarball" "${VERSION}" tarball
check "mise" "${VERSION}" with_mise
check "go install" "v${VERSION}" with_go_install

if [[ "${OS}" == darwin ]]; then
  if brew list --cask pgscope >/dev/null 2>&1; then
    echo "skip brew: the pgscope cask is already installed here and is left untouched"
  else
    check "brew" "${VERSION}" with_brew
    # check runs in a subshell, so the flag is set again here for the cleanup
    brew list --cask pgscope >/dev/null 2>&1 && REMOVE_CASK=true
  fi
else
  echo "skip brew: the cask is checked on macOS only"
fi

if docker info >/dev/null 2>&1; then
  docker image inspect "${IMAGE}" >/dev/null 2>&1 || REMOVE_IMAGE=true
  check "docker" "${VERSION}" with_docker
else
  echo "skip docker: no Docker daemon here"
fi

if ((${#FAILED[@]})); then
  echo "==> FAILED: ${FAILED[*]}" >&2
  exit 1
fi
echo "==> All install methods print ${VERSION}"
