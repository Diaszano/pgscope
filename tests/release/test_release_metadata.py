from __future__ import annotations

import subprocess
import sys
import tomllib
from pathlib import Path

import pytest
import yaml

from scripts.ci.check_version import check_package_version
from scripts.ci.check_version import get_pyproject_version


def test_ci_has_required_quality_gates() -> None:
    root = Path(__file__).resolve().parents[2]
    ci_path = root / ".github" / "workflows" / "ci.yml"

    assert ci_path.is_file(), ".github/workflows/ci.yml missing"
    raw_ci = ci_path.read_text(encoding="utf-8")

    # The quality job runs "mise run ci"; the gates themselves are the tasks of mise.toml
    content = yaml.load(raw_ci, Loader=yaml.BaseLoader)
    quality = content.get("jobs", {}).get("quality")
    assert quality is not None, "Workflow must have a 'quality' job"
    assert any(step.get("run") == "mise run ci" for step in quality["steps"]), "quality must run 'mise run ci'"

    tasks = tomllib.loads((root / "mise.toml").read_text(encoding="utf-8"))["tasks"]
    assert set(tasks["ci"]["depends"]) == {"fmt-check", "lint", "typecheck", "test", "build"}
    assert "uv lock --check" in tasks["lint"]["run"], "lint must enforce lockfile consistency with 'uv lock --check'"
    assert "uv run ruff check ." in tasks["lint"]["run"], "lint must run Ruff linting"
    assert tasks["fmt-check"]["run"] == "uv run ruff format --check .", "fmt-check must run the Ruff format check"
    assert tasks["typecheck"]["run"] == "uv run pyright", "typecheck must run Pyright"
    assert tasks["test"]["run"] == "uv run pytest -q tests/unit tests/release"
    assert tasks["build"]["run"] == ["uv run python scripts/ci/check_version.py", "uv build"]


def test_package_version_matching() -> None:
    root = Path(__file__).resolve().parents[2]
    current_version = get_pyproject_version(root)

    # Matching tags
    assert check_package_version(tag=f"v{current_version}", project_dir=root) == current_version
    assert check_package_version(tag=current_version, project_dir=root) == current_version
    assert check_package_version(tag=None, project_dir=root) == current_version

    # Mismatched tags
    with pytest.raises(ValueError, match="Version mismatch"):
        check_package_version(tag="v999.0.0", project_dir=root)

    with pytest.raises(ValueError, match="Invalid semantic version"):
        check_package_version(tag="invalid-version", project_dir=root)


def test_check_version_cli() -> None:
    root = Path(__file__).resolve().parents[2]
    current_version = get_pyproject_version(root)
    script_path = root / "scripts" / "ci" / "check_version.py"

    res_ok = subprocess.run(
        [sys.executable, str(script_path), "--tag", f"v{current_version}", "--project-dir", str(root)],
        capture_output=True,
        text=True,
    )
    assert res_ok.returncode == 0, res_ok.stderr
    assert current_version in res_ok.stdout

    res_fail = subprocess.run(
        [sys.executable, str(script_path), "--tag", "v9.9.9", "--project-dir", str(root)],
        capture_output=True,
        text=True,
    )
    assert res_fail.returncode != 0
    assert "Version mismatch" in res_fail.stderr or "mismatch" in res_fail.stderr.lower()
