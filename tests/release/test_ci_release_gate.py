from __future__ import annotations

from pathlib import Path
from typing import Any

import yaml

ROOT = Path(__file__).resolve().parents[2]


def _load(name: str) -> dict[str, Any]:
    return yaml.load((ROOT / ".github" / "workflows" / name).read_text(encoding="utf-8"), Loader=yaml.BaseLoader)


def test_release_runs_on_main_and_verifies_before_releasing() -> None:
    workflow = _load("release.yml")

    on_events = workflow["on"]
    assert on_events["push"]["branches"] == ["main"], "release.yml must run on pushes to main"
    assert "pull_request" not in on_events, "release.yml must not allow 'pull_request' triggers"

    release = workflow["jobs"]["release"]
    assert release["uses"] == "Diaszano/workflows/.github/workflows/release.yml@v2"
    # The same gate as the quality job of ci.yml runs again before anything is published
    assert release["with"]["verify"] == "mise run ci"
    assert release["secrets"] == {"RELEASE_APP_PRIVATE_KEY": "${{ secrets.RELEASE_APP_PRIVATE_KEY }}"}


def test_ci_has_no_release_job() -> None:
    assert "release" not in _load("ci.yml")["jobs"], "Releases are cut by release.yml, never by ci.yml"


def test_fork_pr_has_no_release_permissions() -> None:
    for name, job in _load("ci.yml")["jobs"].items():
        assert job.get("permissions", {}).get("contents") != "write", f"PR job {name} must remain read-only"
        assert job.get("permissions", {}).get("packages") != "write", f"PR job {name} must not publish packages"

    workflow = _load("release.yml")
    assert workflow["permissions"] == {"contents": "read"}
    # The release job writes through the release app token, so it asks for no permission of its own
    assert "permissions" not in workflow["jobs"]["release"]
    assert workflow["jobs"]["publish-dist"]["permissions"] == {"contents": "write"}
    assert workflow["jobs"]["build-image"]["permissions"] == {"contents": "read", "packages": "write"}
    assert workflow["jobs"]["promote-image"]["permissions"] == {"contents": "read", "packages": "write"}
    assert workflow["jobs"]["binaries"]["permissions"] == {"contents": "write"}
