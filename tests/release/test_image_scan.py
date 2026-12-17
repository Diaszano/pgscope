from __future__ import annotations

import os
import re
import subprocess
from pathlib import Path

import yaml


def test_scan_script_structure() -> None:
    root = Path(__file__).resolve().parents[2]
    script_path = root / "scripts" / "ci" / "scan_image.sh"

    assert script_path.is_file(), "scripts/ci/scan_image.sh missing"
    assert os.access(script_path, os.X_OK), "scan_image.sh must be executable"

    content = script_path.read_text(encoding="utf-8")
    assert "set -euo pipefail" in content, "Script must enforce strict bash error handling"
    assert "HIGH,CRITICAL" in content, "Scanner must check HIGH and CRITICAL vulnerabilities"
    assert "--exit-code 1" in content, "Scanner must fail closed with --exit-code 1 on findings"
    assert "linux/amd64" in content, "Scanner must scan linux/amd64 architecture"
    assert "linux/arm64" in content, "Scanner must scan linux/arm64 architecture"


def test_scan_script_fails_on_missing_or_invalid_image() -> None:
    root = Path(__file__).resolve().parents[2]
    script_path = root / "scripts" / "ci" / "scan_image.sh"

    # Missing argument
    res_no_args = subprocess.run([str(script_path)], capture_output=True, text=True)
    assert res_no_args.returncode != 0, "Script must fail when called without image reference"

    # Missing sha256 digest
    res_no_digest = subprocess.run([str(script_path), "ghcr.io/diaszano/pgscope:latest"], capture_output=True, text=True)
    assert res_no_digest.returncode != 0, "Script must require immutable @sha256: digest"
    assert "sha256" in res_no_digest.stderr.lower() or "digest" in res_no_digest.stderr.lower()


def test_promotion_workflows_install_a_pinned_trivy_cli() -> None:
    root = Path(__file__).resolve().parents[2]
    for workflow_name, job_name in [("release.yml", "promote-image"), ("retry-publish.yml", "republish-image")]:
        workflow = yaml.load((root / ".github" / "workflows" / workflow_name).read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
        steps = workflow["jobs"][job_name]["steps"]
        setup = next(step for step in steps if step.get("name") == "Install Trivy")
        assert "run" in setup
        assert 'TRIVY_VERSION="0.76.1"' in setup["run"]
        assert 'TRIVY_SHA256="c7cbe3137fb8a48a17574bede3dd6beb16742d1e9772929940fc90082c39d9c0"' in setup["run"]

    security = yaml.load((root / ".github" / "workflows" / "security.yml").read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
    scan = next(step for step in security["jobs"]["repo-scan"]["steps"] if step.get("name") == "Run Trivy Repository Scan")
    # Any full commit SHA: Dependabot bumps the pin, so a literal SHA here breaks every bump.
    assert re.fullmatch(r"aquasecurity/trivy-action@[0-9a-f]{40}", scan["uses"])
    assert scan["with"]["version"] == "v0.76.1"
