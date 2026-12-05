# pyright: reportPrivateUsage=false

import json
from contextlib import asynccontextmanager
from typing import Any
from typing import cast
from unittest.mock import patch

import pytest
from mcp.server.mcpserver.exceptions import ToolError

from pgscope.query_limits.config import QueryBudgetConfig
from pgscope.query_limits.results import BoundedQueryResult
from pgscope.security.errors import PublicToolError
from pgscope.server import execute_sql
from tests.type_helpers import text_at


def test_agent_override_within_ceilings():
    from pgscope.query_limits.policy import resolve_query_limits

    config = QueryBudgetConfig(enabled=True)
    assert resolve_query_limits(config, 1000, 20).max_rows == 1000
    assert resolve_query_limits(config, None, None).max_rows == config.default_max_rows
    assert resolve_query_limits(config, None, None).timeout_seconds == config.default_timeout_seconds


@pytest.mark.asyncio
@pytest.mark.parametrize(("max_rows", "timeout_seconds"), [(5001, None), (None, 61)])
async def test_hard_limits_rejected_before_checkout(monkeypatch, max_rows, timeout_seconds):
    import pgscope.server as server
    from pgscope.query_limits.policy import resolve_query_limits

    monkeypatch.setattr(server, "query_budget_config", QueryBudgetConfig(enabled=True))
    with pytest.raises(PublicToolError) as exc:
        resolve_query_limits(server.query_budget_config, max_rows, timeout_seconds)
    assert exc.value.code == "LIMIT_EXCEEDED"

    with patch("pgscope.server.get_sql_driver") as get_driver:
        response = await execute_sql("SELECT 1", None, max_rows, timeout_seconds)

    assert "exceeds the configured limit" in text_at(response)
    get_driver.assert_not_called()


@pytest.mark.asyncio
async def test_registered_tool_rejects_coercive_budget_inputs(monkeypatch):
    import pgscope.server as server

    calls = []

    class Driver:
        async def execute_bounded_query(self, sql, **limits):
            return BoundedQueryResult([], 0, False, None, 0, limits["timeout_seconds"])

    @asynccontextmanager
    async def fake_get_sql_driver(database=None):
        calls.append(database)
        yield Driver()

    monkeypatch.setattr(server, "query_budget_config", QueryBudgetConfig(enabled=True))
    monkeypatch.setattr(server, "get_sql_driver", fake_get_sql_driver)
    manager = server.mcp._tool_manager
    name = "execute_sql_strict_test"
    manager.add_tool(server.execute_sql, name=name)
    try:
        for value in ("100", 1.2, True):
            with pytest.raises(ToolError):
                await manager.call_tool(name, {"sql": "SELECT 1", "max_rows": value}, cast(Any, None))
        assert calls == []
        for value in (100, None):
            response = await manager.call_tool(name, {"sql": "SELECT 1", "max_rows": value}, cast(Any, None))
            assert json.loads(text_at(response))["rows"] == []
        assert calls == [None, None]
    finally:
        manager.remove_tool(name)


@pytest.mark.parametrize("value", [True, 0, -1, 1.2, "100"])
def test_invalid_agent_values_are_rejected_without_coercion(value):
    from pgscope.query_limits.policy import resolve_query_limits

    with pytest.raises(PublicToolError) as exc:
        resolve_query_limits(QueryBudgetConfig(enabled=True), value, None)

    assert exc.value.code == "INVALID_QUERY_OPTIONS"


def test_disabled_guardrails_reject_explicit_override():
    from pgscope.query_limits.policy import resolve_query_limits

    config = QueryBudgetConfig(enabled=False)

    assert resolve_query_limits(config, None, None).max_rows == config.default_max_rows
    with pytest.raises(PublicToolError, match="enabled") as exc:
        resolve_query_limits(config, 100, None)

    assert exc.value.code == "INVALID_QUERY_OPTIONS"
