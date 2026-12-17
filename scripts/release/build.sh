#!/usr/bin/env bash
# Verify the lockfile and build immutable distributions (wheel + sdist) for a release.
# Run by the release workflow on the tag where semantic-release stamped the version.

set -euo pipefail

echo "==> Verifying lockfile integrity..."
uv lock --check

echo "==> Building distribution packages (wheel + sdist)..."
uv build

echo "✅ Release build completed successfully."
