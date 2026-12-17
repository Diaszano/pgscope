"""Tests for the GHCR multiarch image publication and the Dockerfile OCI labels."""

from __future__ import annotations

from pathlib import Path
from typing import Any

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]

# Build, staging at sha-<commit>, Trivy scan and tag promotion live in the shared workflow, which
# tests the promotion rules itself (actions/image-promote/test.sh in Diaszano/workflows)
SHARED_DOCKER_WORKFLOW = "Diaszano/workflows/.github/workflows/docker.yml@v2"

IMAGE_JOBS = [
    ("release.yml", "publish-image", "${{ needs.release.outputs.tag }}", "${{ needs.release.outputs.version }}"),
    ("retry-publish.yml", "republish-image", "refs/tags/${{ inputs.tag }}", "${{ needs.validate-ref.outputs.version }}"),
]


def _job(workflow_name: str, job_name: str) -> dict[str, Any]:
    path = ROOT / ".github" / "workflows" / workflow_name
    assert path.is_file(), f".github/workflows/{workflow_name} missing"
    jobs = yaml.load(path.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)["jobs"]
    assert job_name in jobs, f"{workflow_name} must define a '{job_name}' job"
    return jobs[job_name]


def test_publish_image_job_structure() -> None:
    job = _job("release.yml", "publish-image")

    assert job["needs"] == "release"
    assert job["if"] == "needs.release.outputs.released == 'true'"
    assert job["permissions"] == {"contents": "read", "packages": "write"}


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_image_jobs_call_the_shared_workflow(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    job = _job(workflow_name, job_name)

    assert job["uses"] == SHARED_DOCKER_WORKFLOW
    # A job that calls a reusable workflow has no steps of its own to build or tag anything
    assert "steps" not in job
    assert "runs-on" not in job
    # GHCR only needs the job token: no secret is handed to the shared workflow
    assert "secrets" not in job


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_image_platforms_and_registry(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    inputs = _job(workflow_name, job_name)["with"]

    assert inputs["platforms"] == "linux/amd64,linux/arm64"
    assert inputs["image"] == "ghcr.io/diaszano/pgscope"


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_staging_scan_and_attestations(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    inputs = _job(workflow_name, job_name)["with"]

    # scan: the build only pushes sha-<commit>, and the release tags exist only after a clean scan
    assert inputs["scan"] == "true"
    # BuildKit provenance and SBOM on the image itself
    assert inputs["attestations"] == "true"
    # The SPDX file on the GitHub release would need contents: write
    assert "sbom" not in inputs


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_image_jobs_publish_every_release_tag(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    inputs = _job(workflow_name, job_name)["with"]

    # vX.Y.Z next to X.Y.Z, and the 0 alias while the project is before 1.0
    assert inputs["tag-v-prefix"] == "true"
    assert inputs["tag-major-zero"] == "true"


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_image_builds_stamp_the_release_version(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    inputs = _job(workflow_name, job_name)["with"]

    # The shared workflow checks out `ref` and passes VERSION and REVISION as build args
    assert inputs["ref"] == ref
    assert inputs["version"] == version


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_image_keeps_the_dockerfile_labels_and_fresh_layers(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    inputs = _job(workflow_name, job_name)["with"]

    # Labels from docker/metadata-action would override the Dockerfile ones (description, url, source)
    assert inputs["metadata-labels"] == "false"
    # A cached layer would skip the apt-get upgrade of the Dockerfile
    assert inputs["cache"] == "false"


@pytest.mark.parametrize(("workflow_name", "job_name", "ref", "version"), IMAGE_JOBS)
def test_image_jobs_set_a_timeout(workflow_name: str, job_name: str, ref: str, version: str) -> None:
    assert int(_job(workflow_name, job_name)["with"]["timeout-minutes"]) <= 60


def test_dockerfile_oci_labels() -> None:
    dockerfile = (ROOT / "Dockerfile").read_text(encoding="utf-8")

    assert "https://github.com/diaszano/pgscope" in dockerfile
    assert "org.opencontainers.image.source" in dockerfile
    assert "org.opencontainers.image.revision" in dockerfile
    # The promotion reads this label to decide whether an alias may move
    assert 'org.opencontainers.image.version="${VERSION}"' in dockerfile
    assert "ARG VERSION" in dockerfile
    assert "ARG REVISION" in dockerfile
