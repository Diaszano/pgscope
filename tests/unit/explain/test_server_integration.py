from contextlib import asynccontextmanager
from typing import cast
from unittest.mock import AsyncMock
from unittest.mock import MagicMock
from unittest.mock import patch

import pytest

from pgscope.artifacts import ExplainPlanArtifact
from pgscope.mcp_response import ToolResult
from pgscope.server import explain_query
from tests.type_helpers import text_at


@pytest.fixture
def mock_explain_plan_tool():
    """Create a mock ExplainPlanTool."""
    tool = MagicMock()
    tool.explain = AsyncMock()
    tool.explain_analyze = AsyncMock()
    tool.explain_with_hypothetical_indexes = AsyncMock()
    return tool


def driver_context(driver):
    """Stand-in for get_sql_driver that yields the test's own driver."""

    @asynccontextmanager
    async def fake_get_sql_driver(database=None, **session_options):
        yield driver

    return fake_get_sql_driver


def plan(node_type, **timing):
    """Build the artifact ExplainPlanTool returns for a single-node plan."""
    node = {"Node Type": node_type, "Total Cost": 10.5, "Startup Cost": 0.0, "Plan Rows": 7, "Plan Width": 4}
    return ExplainPlanArtifact.from_json_data({"Plan": node, **timing})


class MockCell:
    def __init__(self, data):
        self.cells = data


@pytest.mark.asyncio
async def test_explain_query_integration(mock_explain_plan_tool):
    """Test the entire explain_query tool end-to-end."""
    mock_explain_plan_tool.explain.return_value = plan("Seq Scan")
    driver = MagicMock()
    with (
        patch("pgscope.server.get_sql_driver", driver_context(driver)),
        patch("pgscope.server.ExplainPlanTool", return_value=mock_explain_plan_tool) as tool_cls,
    ):
        result = await explain_query("SELECT * FROM users", analyze=False, hypothetical_indexes=None)  # pyright: ignore[reportArgumentType]

    tool_cls.assert_called_once_with(sql_driver=driver)
    mock_explain_plan_tool.explain.assert_awaited_once_with("SELECT * FROM users")
    # Successful calls return a plain content list; errors return a ToolResult.
    assert isinstance(result, list)
    assert len(result) == 1
    assert text_at(result) == "→ Seq Scan (Cost: 0.00..10.50) [Rows: 7]"


@pytest.mark.asyncio
async def test_explain_query_with_analyze_integration(mock_explain_plan_tool):
    """Test the explain_query tool with analyze=True."""
    mock_explain_plan_tool.explain_analyze.return_value = plan("Seq Scan", **{"Execution Time": 1.23})
    driver = MagicMock()
    with (
        patch("pgscope.server.get_sql_driver", driver_context(driver)),
        patch("pgscope.server.ExplainPlanTool", return_value=mock_explain_plan_tool) as tool_cls,
    ):
        result = await explain_query("SELECT * FROM users", analyze=True, hypothetical_indexes=None)  # pyright: ignore[reportArgumentType]

    tool_cls.assert_called_once_with(sql_driver=driver)
    mock_explain_plan_tool.explain_analyze.assert_awaited_once_with("SELECT * FROM users")
    assert isinstance(result, list)
    assert len(result) == 1
    assert text_at(result) == "Execution Time: 1.230 ms\n→ Seq Scan (Cost: 0.00..10.50) [Rows: 7]"


@pytest.mark.asyncio
async def test_explain_query_with_hypothetical_indexes_integration(mock_explain_plan_tool):
    """Test the explain_query tool with hypothetical indexes."""
    test_sql = "SELECT * FROM users WHERE email = 'test@example.com'"
    test_indexes = [{"table": "users", "columns": ["email"]}]
    mock_explain_plan_tool.explain_with_hypothetical_indexes.return_value = plan("Index Scan")
    # The driver reports that the extension exists
    mock_safe_driver = MagicMock()
    mock_safe_driver.execute_query = AsyncMock(return_value=[MockCell({"extversion": "1.4"})])

    with (
        patch("pgscope.server.get_sql_driver", driver_context(mock_safe_driver)),
        patch("pgscope.server.database_session", driver_context(mock_safe_driver)),
        patch("pgscope.server.ExplainPlanTool", return_value=mock_explain_plan_tool) as tool_cls,
    ):
        result = await explain_query(test_sql, analyze=False, hypothetical_indexes=test_indexes)

    tool_cls.assert_called_once_with(sql_driver=mock_safe_driver)
    mock_safe_driver.execute_query.assert_awaited()
    mock_explain_plan_tool.explain_with_hypothetical_indexes.assert_awaited_once_with(test_sql, test_indexes)
    assert isinstance(result, list)
    assert len(result) == 1
    assert text_at(result) == "→ Index Scan (Cost: 0.00..10.50) [Rows: 7]"


@pytest.mark.asyncio
async def test_explain_query_missing_hypopg_integration(mock_explain_plan_tool):
    """Test the explain_query tool when hypopg extension is missing."""
    test_sql = "SELECT * FROM users WHERE email = 'test@example.com'"
    test_indexes = [{"table": "users", "columns": ["email"]}]
    # The driver reports that the extension is neither installed nor available
    mock_safe_driver = MagicMock()
    mock_safe_driver.execute_query = AsyncMock(return_value=[])

    with (
        patch("pgscope.server.get_sql_driver", driver_context(mock_safe_driver)),
        patch("pgscope.server.database_session", driver_context(mock_safe_driver)),
        patch("pgscope.server.ExplainPlanTool", return_value=mock_explain_plan_tool) as tool_cls,
    ):
        result = await explain_query(test_sql, analyze=False, hypothetical_indexes=test_indexes)

    tool_cls.assert_called_once_with(sql_driver=mock_safe_driver)
    mock_safe_driver.execute_query.assert_awaited()
    mock_explain_plan_tool.explain_with_hypothetical_indexes.assert_not_awaited()
    assert isinstance(result, list)
    assert len(result) == 1
    assert "The **hypopg** extension is not available on this PostgreSQL server" in text_at(result)


@pytest.mark.asyncio
async def test_explain_query_error_handling_integration():
    """Test the explain_query tool's error handling."""
    with patch("pgscope.server.get_sql_driver", side_effect=Exception("Error executing query")):
        result = cast(ToolResult, await explain_query("INVALID SQL"))

    assert result.is_error is True
    assert len(result.content) == 1
    # The original message never reaches the client
    assert text_at(result.content) == "Error: The operation failed."
