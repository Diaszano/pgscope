# GitHub Repository Settings Proposal

> **English** | [Português (Brasil)](github-settings.pt-BR.md)

This is a proposed configuration; it has not been applied. Remote observations below were collected on 2026-11-03 and are summarized in [project readiness](project-readiness.md).

## Current remote evidence

- `main` is the default branch. No branch protection rules or repository rulesets are configured.
- The authenticated account is the only collaborator observed and has admin access. Do not require an approving review: the sole maintainer cannot approve their own pull request.
- The latest `main` CI run failed before producing job checks. Visible checks on that commit are Dependabot checks, so GitHub has not supplied successful CI status contexts to select yet.
- The CI workflow declares these job names: `pr-checks`, `quality` (lint, types, unit and release tests, package build), `Integration (PG 16)`, and `Integration (PG 17)`. When a successful CI run exists, select the exact displayed contexts from its Checks page; require both stable integration jobs. Do not require experimental `Integration (PG 18)`.
- GHCR package visibility, package Actions access, and published manifests could not be verified with the available registry permissions. No release artifacts were observed; that does not establish that none exist.

## Proposed repository settings

### Pull requests and merges

- Allow squash merging only and set the default squash message to the pull request title and body. Disable merge commits and rebase merging so the merge commit follows the validated title convention.
- Delete head branches after merge.
- Keep `.github/CODEOWNERS` as an ownership and reviewer-routing record. Do not require approval while there is one maintainer. Revisit an approval requirement only after another independent maintainer has write access.
- Require conversation resolution and up-to-date branches for merging. Block force pushes and deletion of `main`.
- Require the CI job contexts listed above only after confirming their exact check names from a successful run. Both PostgreSQL 16 and 17 integrations are required; PostgreSQL 18 remains experimental. **Do not enforce this check set yet:** the Pyright step of `quality` currently fails with 292 errors, and the release handoff depends on that job. Resolve the type errors before enabling this ruleset so it does not permanently block merges and delivery.

### Release app and ruleset compatibility

The release workflow pushes to `main`: semantic-release commits `chore(release): X.Y.Z [skip ci]` (with `pyproject.toml`, `uv.lock` and `CHANGELOG.md`), creates the tag and the GitHub Release. It acts as the release GitHub App (`RELEASE_APP_ID` variable and `RELEASE_APP_PRIVATE_KEY` secret), because pushes made with `GITHUB_TOKEN` cannot pass the `main` ruleset and do not trigger workflows.

- Install the release app on this repository with write access to contents and pull requests.
- Add the release app, and nothing else, to the bypass list of the `main` ruleset. There is no release pull request and auto-merge is not needed.
- `HOMEBREW_TAP_TOKEN` is a personal access token with write access to the contents of `Diaszano/homebrew-tap`.
- Do not enable a broad human-role bypass as a substitute for the pull request flow.

### Release tags and GHCR

- Add a tag ruleset for `v*` that prevents updates and deletions after creation. The release automation needs permission to create tags; confirm the selected ruleset does not prevent the release app from creating them.
- Verify that `ghcr.io/diaszano/pgscope` exists, confirm intended visibility, and grant the repository Actions access needed for `GITHUB_TOKEN` package writes. Record the resulting package settings; they remain unverified today.
- Keep repository-wide Actions defaults read-only. The workflows declare narrow per-job `contents: write` or `packages: write` only where release work requires them. No `id-token: write` permission is used.

## Rollback

Deploy a previously verified digest, replacing the explicit placeholder below with a digest recorded from an actual trusted release:

```bash
docker pull ghcr.io/diaszano/pgscope@sha256:<verified-release-digest>
```

Do not rewrite published version tags. For a fix, merge a conventional `fix:` change and let the release workflow publish a new patch version. For interrupted image delivery, use the documented [retry-publish workflow](ci-cd.md#4-partial-release-recovery-procedure), which checks both architectures and preserves immutable version tags.
