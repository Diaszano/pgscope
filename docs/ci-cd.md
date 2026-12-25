# CI/CD and Automated Release Architecture Guide

> **English** | [Português (Brasil)](ci-cd.pt-BR.md)

This document describes the continuous integration and delivery of the **pgscope** Go server.

## 1. Pipeline Overview

```
[Pull request or push to main / main-go]
       │
       ▼
[.github/workflows/ci.yml]  (read-only; no login, no push)
       ├── pr-checks        branch name, PR title and Conventional Commits (pull requests only)
       ├── quality          mise run ci: fmt-check, lint (golangci-lint, actionlint, go.mod and
       │                    Dockerfile checks), govulncheck, go test -race, go build
       ├── Integration (PG 15/16/17/18)
       │                    mise run test-integration against PostgreSQL with HypoPG
       ├── distribution     scripts/release/build_binary.sh for darwin and linux, amd64 and arm64,
       │                    and the image for both platforms, with --version checked
       └── compare          the Go server against the Python 0.12.3 image (main-go only; removed after the switch)
       │
       ▼ (push to main)
[.github/workflows/release.yml]
       ├── release          Diaszano/workflows release.yml@v2, as the release app:
       │                    go mod download, mise run ci, then semantic-release commits
       │                    "chore(release): X.Y.Z [skip ci]" with CHANGELOG.md, tags vX.Y.Z
       │                    and creates the GitHub Release
       ├── publish-image    Diaszano/workflows docker.yml@v2: linux/amd64 and linux/arm64,
       │                    SBOM and provenance, Trivy scan (fail-closed), then the tags
       │                    X.Y.Z, vX.Y.Z, X.Y, 0, latest and sha-<commit>
       ├── binaries         .github/workflows/binaries.yml: tarballs and .sha256 for darwin
       │                    (macos-latest) and linux (ubuntu-latest, Buildx), uploaded to the
       │                    release; then Casks/pgscope.rb in Diaszano/homebrew-tap
       └── verify-install   .github/workflows/verify-install.yml, after the two above
```

`release.yml` runs only on a push to `main` or by hand, and semantic-release releases only from `main` (`.releaserc.json`). Only `release.yml`, `binaries.yml` (called by the release workflows) and `retry-publish.yml` hold `contents: write` or `packages: write`.

## 2. Artifacts

| Artifact | Name | Built by |
|----------|------|----------|
| Binaries | `pgscope_<version>_<darwin\|linux>_<amd64\|arm64>.tar.gz`, with the `pgscope` executable at the root, and `<file>.sha256` in `sha256sum` format | `scripts/release/build_binary.sh <os> <arch> <dist>` with `VERSION` from the environment (default `0.0.0-dev`) |
| Image | `ghcr.io/diaszano/pgscope` | `Dockerfile` |
| Cask | `Casks/pgscope.rb` in `Diaszano/homebrew-tap` | `scripts/release/update_homebrew_tap.py` (pushes only with `--push`) |

- **macOS** binaries are built on macOS with `MACOSX_DEPLOYMENT_TARGET=13.0 CGO_ENABLED=1 GOOS=darwin GOARCH=<arch>`: they run on macOS 13 or newer. They are not signed or notarized.
- **Linux** binaries come from the `binary` stage of the `Dockerfile`, which cross-compiles both architectures on the build machine's own platform, without emulation, and links them statically.
- The **image** copies that binary to `/usr/local/bin/pgscope` on `gcr.io/distroless/static-debian13:nonroot` (user 65532, no shell).
- The Go version lives in `mise.toml` and in the `Dockerfile`; `mise run lint` fails when they differ, and when `go.mod` has a `replace`, which `go install` refuses.
- mise (`github:Diaszano/pgscope`) and the cask depend on the file names above: do not change them.

## 3. Versioning

- semantic-release derives the next version from Conventional Commits (`feat` bumps minor, `fix` bumps patch) and records it only in `CHANGELOG.md`; there is no version file. `--version` comes from `-ldflags "-X main.version=..."` at build time, or from the module version for `go install`.
- While on `0.x.y`, breaking changes bump minor (`.releaserc.json`).
- Release tags are strict `vX.Y.Z`.

## 4. Verifying an Installation

`verify-install.yml` (called by the release, or run by hand with `tag`) runs `scripts/release/verify_install.sh <version>` on `macos-latest` and `ubuntu-latest`. The script installs the published release in each way and compares `--version`:

- the release tarball, checked with its `.sha256`;
- `mise exec github:Diaszano/pgscope@<version>`, with empty mise directories;
- `go install github.com/Diaszano/pgscope/cmd/pgscope@v<version>`, with its own `GOBIN` (prints `v<version>`);
- `brew install --cask diaszano/tap/pgscope`, on macOS;
- `docker run --rm ghcr.io/diaszano/pgscope:<version> --version`, where Docker runs.

It only reads what is already published. A failure marks the run red and undoes nothing: it finds a problem after publication, it does not prevent it. Locally, the script leaves a cask that was already installed untouched and removes a cask or image it added.

## 5. Partial Release Recovery

If semantic-release created the tag and the GitHub Release but the image, the binaries or the cask failed:

1. **Do not create a duplicate version or re-tag manually.**
2. Run **Retry Publish** (`.github/workflows/retry-publish.yml`) with the existing tag (e.g. `v0.13.0`).
3. It checks that the tag is a strict `vX.Y.Z` and that the checked-out commit is the tag's. Then:
   - **Image.** If `ghcr.io/diaszano/pgscope:X.Y.Z` does not exist, it builds, scans and publishes the image with the same shared `docker.yml`. If it exists, it is never rebuilt: version tags do not move. The job `Promote Missing Aliases` scans that digest again and points at it only the tags that are missing or on an older version (`vX.Y.Z`, `X.Y`, `X`, `latest`); an alias already on a newer release stays there.
   - **Binaries and cask.** `binaries.yml` rebuilds the tarballs, uploads them with `--clobber` and updates the cask. The cask is never moved back: if the tap already has a newer version, it is kept.
   - **Verification.** `verify-install.yml` runs whenever the binaries succeeded and the version's image exists (published before or by this run), even if only the alias promotion failed.

## 6. Undoing a Release

A release cannot be fully undone:

- **Tag.** The `release tags` ruleset protects `v*.*.*`, and the Go module proxy keeps every version forever. Fix forward with a new patch version, and add a `retract` directive to `go.mod` for the bad one.
- **Homebrew.** Commit to `Diaszano/homebrew-tap` restoring the previous `Casks/pgscope.rb`.
- **Image.** Point the floating tags back: `docker buildx imagetools create -t ghcr.io/diaszano/pgscope:latest ghcr.io/diaszano/pgscope:<previous>` (and the same for `:0` and `:X.Y`). Deployments should pin `ghcr.io/diaszano/pgscope@sha256:<verified-digest>`.
- **GitHub Release.** Mark it as a pre-release or delete it; the tag stays.

## 7. Release Secrets

| Secret | Used by | Required access |
|--------|---------|-----------------|
| `RELEASE_APP_PRIVATE_KEY` (with the `RELEASE_APP_ID` variable) | `release.yml` (semantic-release) and `mise-tools.yml` | Private key of the release GitHub App, installed on this repository with write access to contents and pull requests |
| `HOMEBREW_TAP_TOKEN` | `binaries.yml` (cask update) | Personal access token with write access to the contents of `Diaszano/homebrew-tap` |

A GitHub App is used because a push made with `GITHUB_TOKEN` cannot pass the `main` ruleset and does not trigger other workflows. Repository settings are in [GitHub settings](github-settings.md).
