import asyncio
from collections.abc import Generator

import pytest
from dotenv import load_dotenv
from utils import create_postgres_container

from pgscope.sql import reset_postgres_version_cache

load_dotenv()


# Define a custom event loop policy that handles cleanup better
@pytest.fixture(scope="session")
def event_loop_policy():
    """Create and return a custom event loop policy for tests."""
    return asyncio.DefaultEventLoopPolicy()


@pytest.fixture(scope="class", params=["postgres:12", "postgres:15", "postgres:16", "postgres:17", "postgres:18"])
def test_postgres_connection_string(request) -> Generator[tuple[str, str]]:
    yield from create_postgres_container(request.param)


@pytest.fixture(autouse=True)
def reset_pg_version_cache():
    """Reset the PostgreSQL version cache before each test."""
    reset_postgres_version_cache()
    yield


@pytest.fixture(autouse=True)
def restore_mcp_tools(monkeypatch):
    """main() swaps tool registrations per access mode on the global server.mcp: undo it after each test."""
    from pgscope import server

    manager = server.mcp._tool_manager  # pyright: ignore[reportPrivateUsage]
    monkeypatch.setattr(manager, "_tools", dict(manager._tools))  # pyright: ignore[reportPrivateUsage]
    yield
