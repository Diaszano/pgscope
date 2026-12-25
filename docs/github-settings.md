# GitHub Repository Settings

> **English** | [Português (Brasil)](github-settings.pt-BR.md)

The settings below were read on 2026-12-25. Changing them is a maintainer decision; no workflow changes them.

## Current settings

- **Merges.** The repository allows squash merging only.
- **`main` ruleset.** It applies to the default branch (`~DEFAULT_BRANCH`), requires linear history, squash merging and these checks: `pr-checks`, `quality`, `Integration (PG 16)`, `Integration (PG 17)` and `Integration (PG 18)`. Only the release app may bypass it, so that semantic-release can push `chore(release): X.Y.Z [skip ci]`.
- **`release tags` ruleset.** It blocks creating, updating and deleting `v*.*.*` tags, except for the release app.
- **Approvals.** None are required: the sole maintainer cannot approve their own pull request. `.github/CODEOWNERS` routes reviews only.

## Checks outside the ruleset

These CI jobs run on every pull request and push, but are not required, and enter the ruleset only with the maintainer's approval:

- `Integration (PG 15)`: candidate to become required after the switch of `main` to the Go version.
- `Distribution (darwin)` and `Distribution (linux)`: build the release binaries and the image.
- `Compare with Python 0.12.3` (job `compare`): compares the Go server with Python 0.12.3, on `main-go` only, and is removed after the switch.

`Verify Install` runs only after a release, or by hand.

Job ids double as check names: renaming `pr-checks`, `quality` or the `Integration` jobs changes the names the ruleset has to require.

## Release app and secrets

- The release app (`RELEASE_APP_ID` variable and `RELEASE_APP_PRIVATE_KEY` secret) is installed with write access to contents and pull requests, and is the only bypass actor of both rulesets.
- `HOMEBREW_TAP_TOKEN` is a personal access token with write access to the contents of `Diaszano/homebrew-tap`.
- Keep repository-wide Actions defaults read-only. Only `release.yml`, `binaries.yml` and `retry-publish.yml` declare `contents: write` or `packages: write`, on the jobs that publish; none of them runs on a pull request. No `id-token: write` permission is used.

## GHCR

The image `ghcr.io/diaszano/pgscope` is published by `release.yml` and `retry-publish.yml` with `GITHUB_TOKEN` (`packages: write`). Its tags are `X.Y.Z`, `vX.Y.Z`, `X.Y`, `0`, `latest` and `sha-<commit>`.

## Rollback

See [undoing a release](ci-cd.md#6-undoing-a-release). Do not rewrite published version tags.
