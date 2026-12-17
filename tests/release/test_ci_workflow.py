from __future__ import annotations

import tomllib
from pathlib import Path

import yaml


def test_ci_triggers_pr_and_main() -> None:
    root = Path(__file__).resolve().parents[2]
    ci_path = root / ".github" / "workflows" / "ci.yml"

    assert ci_path.is_file(), ".github/workflows/ci.yml file missing"
    # Use BaseLoader to prevent YAML 1.1 'on' being parsed as boolean True
    content = yaml.load(ci_path.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)

    on_events = content.get("on") or content.get(True)
    assert on_events is not None, "Workflow must define 'on' triggers"
    assert "pull_request" in on_events, "Workflow must trigger on 'pull_request'"
    assert "push" in on_events, "Workflow must trigger on 'push'"

    push_branches = on_events["push"].get("branches", [])
    assert "main" in push_branches, "Push trigger must include 'main' branch"


def test_pr_jobs_have_read_only_permissions() -> None:
    root = Path(__file__).resolve().parents[2]
    ci_path = root / ".github" / "workflows" / "ci.yml"

    assert ci_path.is_file(), ".github/workflows/ci.yml file missing"
    content = yaml.load(ci_path.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)

    # Top-level permissions must be read-only
    top_permissions = content.get("permissions", {})
    assert top_permissions.get("contents") == "read", "Top-level permissions must specify 'contents: read'"
    assert top_permissions.get("packages") is None, "Top-level must not grant 'packages: write'"

    # Verify no job escalates to contents: write or packages: write during PR validation
    jobs = content.get("jobs", {})
    for job_name, job_def in jobs.items():
        if job_name in ("pr-checks", "quality", "integration"):
            job_perms = job_def.get("permissions", {})
            assert job_perms.get("contents") != "write", f"Job '{job_name}' must not have 'contents: write'"
            assert job_perms.get("packages") != "write", f"Job '{job_name}' must not have 'packages: write'"


def test_pr_checks_job_uses_the_shared_action() -> None:
    root = Path(__file__).resolve().parents[2]
    content = yaml.load((root / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8"), Loader=yaml.BaseLoader)

    job = content["jobs"]["pr-checks"]
    assert job["if"] == "github.event_name == 'pull_request'"
    assert job["permissions"] == {"contents": "read", "pull-requests": "read"}
    assert [step["uses"] for step in job["steps"]] == ["Diaszano/workflows/actions/pr-checks@v2"]
    # The shared action reads the pull request itself; nothing from it is interpolated here
    assert "github.event.pull_request" not in yaml.dump(job)


def test_required_check_jobs_keep_their_ids_as_names() -> None:
    root = Path(__file__).resolve().parents[2]
    jobs = yaml.load((root / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8"), Loader=yaml.BaseLoader)["jobs"]

    # The main ruleset requires "pr-checks" and "quality": a name would rename the check
    for job_id in ("pr-checks", "quality"):
        assert "name" not in jobs[job_id]


def test_ci_revalidates_edited_pr_title() -> None:
    root = Path(__file__).resolve().parents[2]
    content = yaml.load((root / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8"), Loader=yaml.BaseLoader)

    pull_request = content["on"]["pull_request"]
    assert set(pull_request["types"]) >= {"opened", "synchronize", "reopened", "edited"}


def test_workflows_use_the_uv_version_pinned_in_mise() -> None:
    root = Path(__file__).resolve().parents[2]
    mise_uv = tomllib.loads((root / "mise.toml").read_text(encoding="utf-8"))["tools"]["uv"]

    workflows = [
        yaml.load((root / ".github" / "workflows" / name).read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
        for name in ("ci.yml", "release.yml", "binaries.yml")
    ]
    versions = {
        step["with"].get("version")
        for workflow in workflows
        for job in workflow.get("jobs", {}).values()
        for step in job.get("steps", [])
        if step.get("uses", "").startswith("astral-sh/setup-uv@")
    }
    # Only binaries.yml still installs uv itself; the other jobs get it from mise.toml
    assert versions == {mise_uv}
