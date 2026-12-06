# pyright: reportPrivateUsage=false

from unittest.mock import AsyncMock
from unittest.mock import MagicMock
from unittest.mock import patch

import pytest
from mcp import types

from pgscope.security.errors import SQLValidationError
from pgscope.server import analyze_db_health
from pgscope.server import execute_sql
from pgscope.server import mcp
from pgscope.sql.database_registry import PoolCapacityError
from tests.type_helpers import text_at


@pytest.mark.asyncio
async def test_execute_sql_safe_error_on_wire():
    with patch("pgscope.server.get_sql_driver") as mock_get:
        mock_driver = MagicMock()
        mock_driver.execute_query = AsyncMock(side_effect=SQLValidationError("Unsafe command"))
        mock_get.return_value.__aenter__.return_value = mock_driver

        res = await execute_sql("DROP TABLE users")
        assert isinstance(res, types.CallToolResult)
        assert res.is_error is True
        assert res.structured_content is not None
        assert res.structured_content is not None
        assert res.structured_content["error"]["code"] == "SQL_VALIDATION_FAILED"
        assert len(res.content) >= 1
        assert "Unsafe command" not in text_at(res.content)
        assert "The SQL statement is not allowed." in text_at(res.content)


def test_existing_read_only_annotations():
    tools = mcp._tool_manager.list_tools()
    tool_map = {t.name: t for t in tools}

    expected_read_only = [
        "list_databases",
        "list_schemas",
        "list_objects",
        "get_object_details",
        "explain_query",
        "analyze_workload_indexes",
        "analyze_query_indexes",
        "analyze_db_health",
        "get_top_queries",
        "fetch_query_page",
    ]
    for name in expected_read_only:
        assert name in tool_map, f"Tool {name} should exist"
        annotations = tool_map[name].annotations
        assert annotations is not None, f"Tool {name} must have annotations"
        assert getattr(annotations, "read_only_hint", None) is True, f"Tool {name} must have read_only_hint=True"


@pytest.mark.asyncio
async def test_legacy_text_fallback():
    with patch("pgscope.server.get_sql_driver") as mock_get:
        mock_driver = MagicMock()
        mock_cell = MagicMock()
        mock_cell.cells = {"col": 123}
        mock_driver.execute_query = AsyncMock(return_value=[mock_cell])
        mock_get.return_value.__aenter__.return_value = mock_driver

        res = await execute_sql("SELECT 123 as col")
        assert len(res) >= 1
        assert isinstance(res[0], types.TextContent)
        assert "123" in text_at(res)


@pytest.mark.asyncio
async def test_expected_health_errors():
    with patch("pgscope.server.get_sql_driver") as mock_get:
        mock_get.return_value.__aenter__.side_effect = PoolCapacityError("exhausted")
        res = await analyze_db_health("all")
        assert isinstance(res, types.CallToolResult)
        assert res.is_error is True
        assert res.structured_content is not None
        assert res.structured_content["error"]["code"] == "POOL_CAPACITY_EXCEEDED"

    with patch("pgscope.server.get_sql_driver") as mock_get:
        mock_get.return_value.__aenter__.side_effect = RuntimeError("database secret pass")
        res = await analyze_db_health("all")
        assert isinstance(res, types.CallToolResult)
        assert res.is_error is True
        assert res.structured_content is not None
        assert res.structured_content["error"]["code"] == "INTERNAL_ERROR"
        assert "secret" not in text_at(res.content)


@pytest.mark.asyncio
async def test_health_failure_preserves_timeout_and_retryability():
    from pgscope.security.errors import PublicToolError

    with patch("pgscope.server.get_sql_driver") as mock_get:
        driver = MagicMock()
        driver.execute_query = AsyncMock(side_effect=PublicToolError("QUERY_TIMEOUT", "Timed out.", retryable=True))
        mock_get.return_value.__aenter__.return_value = driver
        result = await analyze_db_health("connection")
    assert isinstance(result, types.CallToolResult)
    assert result.is_error is True
    assert result.structured_content is not None
    assert result.structured_content["error"]["code"] == "QUERY_TIMEOUT"
    assert result.structured_content["error"]["retryable"] is True


@pytest.mark.asyncio
async def test_invalid_health_type_is_error():
    with patch("pgscope.server.get_sql_driver"):
        result = await analyze_db_health("unknown")
    assert isinstance(result, types.CallToolResult)
    assert result.is_error is True
    assert result.structured_content is not None
    assert result.structured_content["error"]["code"] == "INVALID_HEALTH_TYPE"
