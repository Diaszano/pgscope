from __future__ import annotations

import re
from pathlib import Path

import yaml


def test_images_are_scanned_before_promotion_by_the_shared_workflow() -> None:
    # The pinned Trivy CLI (version and checksum) and the fail-closed scan of every platform live in
    # Diaszano/workflows/actions/image-promote; here the guarantee is that both paths turn it on
    root = Path(__file__).resolve().parents[2]
    for workflow_name, job_name in [("release.yml", "publish-image"), ("retry-publish.yml", "republish-image")]:
        workflow = yaml.load((root / ".github" / "workflows" / workflow_name).read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
        job = workflow["jobs"][job_name]
        assert job["uses"] == "Diaszano/workflows/.github/workflows/docker.yml@v2"
        assert job["with"]["scan"] == "true"
        assert job["with"]["platforms"] == "linux/amd64,linux/arm64"
        assert "continue-on-error" not in job


def test_repository_scan_uses_a_pinned_trivy() -> None:
    root = Path(__file__).resolve().parents[2]
    security = yaml.load((root / ".github" / "workflows" / "security.yml").read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
    scan = next(step for step in security["jobs"]["repo-scan"]["steps"] if step.get("name") == "Run Trivy Repository Scan")
    # Any full commit SHA: Dependabot bumps the pin, so a literal SHA here breaks every bump.
    assert re.fullmatch(r"aquasecurity/trivy-action@[0-9a-f]{40}", scan["uses"])
    assert scan["with"]["version"] == "v0.76.1"
