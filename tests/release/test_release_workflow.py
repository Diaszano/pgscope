"""Tests for the release workflow specification and safety invariants."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import yaml


def _load_release_workflow() -> dict[str, Any]:
    root = Path(__file__).resolve().parents[2]
    path = root / ".github" / "workflows" / "release.yml"
    assert path.is_file(), ".github/workflows/release.yml missing"
    return yaml.load(path.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)


def test_release_workflow_structure_and_concurrency() -> None:
    wf = _load_release_workflow()

    on_events = wf.get("on")
    assert isinstance(on_events, dict)
    assert set(on_events) == {"push", "workflow_dispatch"}

    # One release at a time; a queued run is never cancelled halfway through a publication.
    assert wf["concurrency"] == {"group": "release", "cancel-in-progress": "false"}


def test_release_job_calls_the_shared_semantic_release_workflow() -> None:
    wf = _load_release_workflow()
    job = wf["jobs"]["release"]

    assert job["uses"] == "Diaszano/workflows/.github/workflows/release.yml@v2"
    assert job["with"] == {"install": "uv sync --locked --group dev", "verify": "mise run ci"}
    # Only the release app writes to the repository; the old PAT is gone.
    assert "RELEASE_PLEASE_TOKEN" not in yaml.dump(wf)


def test_publishing_jobs_wait_for_a_published_release() -> None:
    wf = _load_release_workflow()

    for name, job in wf["jobs"].items():
        if name == "release":
            continue
        needs = job["needs"] if isinstance(job["needs"], list) else [job["needs"]]
        assert "release" in needs, f"{name} must wait for the release job"
        assert job["if"] == "needs.release.outputs.released == 'true'", f"{name} must only run after a release"


def test_binaries_are_built_for_the_released_tag() -> None:
    job = _load_release_workflow()["jobs"]["binaries"]

    assert job["uses"] == "./.github/workflows/binaries.yml"
    assert job["with"] == {"tag": "v${{ needs.release.outputs.version }}"}
    assert job["secrets"] == {"HOMEBREW_TAP_TOKEN": "${{ secrets.HOMEBREW_TAP_TOKEN }}"}


def test_release_publishes_distributions_to_the_release() -> None:
    wf = _load_release_workflow()
    job = wf["jobs"]["publish-dist"]

    assert job["needs"] == "release"
    assert job["if"] == "needs.release.outputs.released == 'true'"
    assert job["permissions"] == {"contents": "write"}
    steps_text = yaml.dump(job["steps"])
    assert "scripts/release/build.sh" in steps_text
    assert "gh release upload" in steps_text
