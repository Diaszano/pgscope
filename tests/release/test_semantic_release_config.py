from __future__ import annotations

import json
import tomllib
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[2]


def _plugins() -> dict[str, dict[str, Any]]:
    cfg = json.loads((ROOT / ".releaserc.json").read_text(encoding="utf-8"))
    assert cfg["branches"] == ["main"]
    # The default tagFormat is "v${version}", the format of every existing tag
    assert "tagFormat" not in cfg
    return {(p if isinstance(p, str) else p[0]): ({} if isinstance(p, str) else p[1]) for p in cfg["plugins"]}


def test_semantic_release_contract_configuration() -> None:
    plugins = _plugins()

    assert list(plugins) == [
        "@semantic-release/commit-analyzer",
        "@semantic-release/release-notes-generator",
        "@semantic-release/changelog",
        "@semantic-release/exec",
        "@semantic-release/git",
        "@semantic-release/github",
    ]
    analyzer = plugins["@semantic-release/commit-analyzer"]
    assert analyzer["preset"] == "conventionalcommits"
    # Pre-1.0 policy: breaking changes bump minor, features bump minor, fixes bump patch.
    assert analyzer["releaseRules"] == [{"breaking": True, "release": "minor"}]
    assert plugins["@semantic-release/git"]["message"].startswith("chore(release): ${nextRelease.version} [skip ci]")


def test_semantic_release_stamps_the_project_and_the_lockfile() -> None:
    plugins = _plugins()

    prepare = plugins["@semantic-release/exec"]["prepareCmd"]
    assert "pyproject.toml" in prepare
    assert "uv.lock" in prepare
    assert prepare.endswith("uv lock --check")
    assert plugins["@semantic-release/git"]["assets"] == ["CHANGELOG.md", "pyproject.toml", "uv.lock"]


def test_python_semantic_release_config_is_gone() -> None:
    pyproject = tomllib.loads((ROOT / "pyproject.toml").read_text(encoding="utf-8"))

    assert "semantic_release" not in pyproject.get("tool", {})
    assert not (ROOT / "release-please-config.json").exists()
    assert not (ROOT / ".release-please-manifest.json").exists()


def test_no_manual_tagging_in_justfile() -> None:
    justfile_path = ROOT / "justfile"

    if justfile_path.is_file():
        content = justfile_path.read_text(encoding="utf-8")
        # Ensure no manual release publication shortcuts
        assert "gh release create" not in content, "justfile must not create GitHub releases manually"
        assert "git tag -a" not in content and "git tag v" not in content, "justfile must not create manual git release tags"
