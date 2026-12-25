# pgscope Release Checklist & Rollback Procedure

> **English** | [Português (Brasil)](release-checklist.pt-BR.md)

Version source: semantic-release, from Conventional Commits (`CHANGELOG.md` only)
Primary image registry: `ghcr.io/diaszano/pgscope`
Release automation: `.github/workflows/release.yml` (reusable workflow of `Diaszano/workflows`), on push to `main`

## Before Merging to `main`

The CI of the pull request covers these; run them locally when changing the areas they touch:

- [ ] **Format, lint, vulnerabilities, tests and build**: `mise run ci`.
- [ ] **Integration**: `MULTIDB_PG_IMAGE=postgres-hypopg:<15|16|17|18> mise run test-integration`, with the image from `bash scripts/ci/build_hypopg_image.sh <version>`.
- [ ] **Binaries** (when changing the `Dockerfile`, `build_binary.sh` or the Go version): `bash scripts/release/build_binary.sh <darwin|linux> <amd64|arm64> dist` for the four targets; check `file`, and `--version` where the machine can run it. The `distribution` CI job does the same.
- [ ] **Image**: `docker buildx build --platform linux/amd64,linux/arm64 .`, and `docker run --rm <image> --version` on each platform.
- [ ] **Cask** (when changing the file names): `python3 -I scripts/release/update_homebrew_tap.py --version <version> --dist-dir dist`, without `--push`, generates the cask with the four `sha256`.
- [ ] **Workflows**: `actionlint` (part of `mise run lint`). No job with write permission may run on a pull request.

## What the Release Does

1. A push to `main` with a `feat`, `fix` or breaking commit makes semantic-release commit `chore(release): X.Y.Z [skip ci]` with `CHANGELOG.md`, as the release app, then create the `vX.Y.Z` tag and the GitHub Release. Before 1.0, breaking changes bump minor.
2. `publish-image` builds `linux/amd64` and `linux/arm64`, scans them with Trivy (fail-closed on HIGH/CRITICAL) and publishes `X.Y.Z`, `vX.Y.Z`, `X.Y`, `0`, `latest` and `sha-<commit>`.
3. `binaries` uploads the four tarballs and their `.sha256` to the release and updates `Casks/pgscope.rb` in `Diaszano/homebrew-tap`, unless the tap already has a newer version. It fails if `HOMEBREW_TAP_TOKEN` or a checksum is missing, or if the tap push fails.
4. `verify-install` installs the release from the tarball, mise, `go install`, Homebrew and the image, and checks `--version`.

## After the Release

- [ ] `verify-install` is green on macOS and Linux. If not, see below; nothing was undone.
- [ ] The GitHub Release has the four tarballs and four `.sha256` files.
- [ ] `go install github.com/Diaszano/pgscope/cmd/pgscope@latest` resolves the new version (the Go proxy may take a few minutes).

## Rollback & Emergency Backout

If regressions, unexpected query rejections, or client incompatibilities emerge in production:

1. **Disable Query Guardrails**: set `DATABASE_QUERY_GUARDRAILS_ENABLED=false` in the server environment.
2. **Disable Cursor Pagination**: set `DATABASE_PAGINATION_ENABLED=false` if clients have issues consuming continuation tokens. The cursor store is in-process only: restarting the process clears it.
3. **Binary / Container Rollback**: redeploy a previously verified image by digest (`ghcr.io/diaszano/pgscope@sha256:<verified-release-digest>`; placeholder only), or a tarball from a previous release, checked with its `.sha256`. Clients that cannot speak MCP `2026-07-28` can stay on `0.12.3`.
4. **Publish-Only Recovery**: if the image, the binaries or the cask failed after the tag, run `.github/workflows/retry-publish.yml` with the release tag. Without a new version, it publishes the image only if `X.Y.Z` is missing (otherwise it only completes missing or older aliases), rebuilds the binaries, updates the cask unless the tap has a newer version, and runs `verify-install` when the image and binaries exist.
5. **Undoing a Release**: it cannot be fully undone; see [undoing a release](ci-cd.md#6-undoing-a-release).
