from typing import Any

import mcp.types as types
import pytest
import pytest_asyncio
from mcp import Client
from mcp.server.mcpserver import MCPServer

import pgscope.server as app
from pgscope.database_config import parse_database_config
from pgscope.query_limits.config import QueryBudgetConfig
from pgscope.sql.database_catalog import DatabaseCatalog
from pgscope.sql.database_registry import DatabaseRegistry


@pytest_asyncio.fixture
async def unrestricted(multidb_postgres, monkeypatch):
    with multidb_postgres.admin("app_development") as conn:
        conn.execute("DROP TABLE IF EXISTS scratch")
        conn.execute("CREATE TABLE scratch (id int)")
        conn.execute("INSERT INTO scratch VALUES (1), (2)")
        conn.execute("GRANT ALL ON scratch TO mcp_test_role")
        conn.execute("ALTER TABLE scratch OWNER TO mcp_test_role")
    config = parse_database_config(
        {"DATABASE_URI": multidb_postgres.mcp_bootstrap_uri, "DATABASE_AUTO_DISCOVER": "true", "DATABASE_DEFAULT_DATABASE": "app_development"},
        None,
        None,
    )
    registry = DatabaseRegistry(config, DatabaseCatalog(config))
    await registry.start()
    monkeypatch.setattr(app, "database_config", config)
    monkeypatch.setattr(app, "registry", registry)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.UNRESTRICTED)
    monkeypatch.setattr(app, "query_budget_config", QueryBudgetConfig())
    wire = MCPServer("confirmation-integration")
    wire.add_tool(app.execute_sql)
    wire.add_tool(app.explain_query)
    yield wire
    await registry.close_all()
    with multidb_postgres.admin("app_development") as conn:
        conn.execute("DROP TABLE IF EXISTS scratch")


def answer(action: str):
    async def callback(context: Any, params: Any) -> types.ElicitResult:
        return types.ElicitResult(action=action, content={"confirm": True} if action == "accept" else None)  # type: ignore[arg-type]

    return callback


def rows(multidb_postgres) -> int | None:
    with multidb_postgres.admin("app_development") as conn:
        if conn.execute("SELECT to_regclass('public.scratch')").fetchone()[0] is None:
            return None
        return conn.execute("SELECT count(*) FROM scratch").fetchone()[0]


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_declined_statements_leave_the_data_alone(unrestricted, multidb_postgres, mode):
    async with Client(unrestricted, mode=mode, elicitation_callback=answer("decline")) as client:
        dropped = await client.call_tool("execute_sql", {"sql": "DROP TABLE scratch"})
        explained = await client.call_tool("explain_query", {"sql": "DELETE FROM scratch", "analyze": True})
        planned = await client.call_tool("explain_query", {"sql": "SELECT 1; DROP TABLE scratch"})
        prepared = await client.call_tool("execute_sql", {"sql": "PREPARE wipe AS DELETE FROM scratch; EXECUTE wipe"})
        kept = await client.call_tool("execute_sql", {"sql": "DELETE FROM scratch WHERE id = 1"})
    assert dropped.is_error is True and explained.is_error is True
    assert planned.is_error is True and prepared.is_error is True
    assert dropped.structured_content["error"]["code"] == "CONFIRMATION_DECLINED"  # type: ignore[index]
    assert kept.is_error is False
    assert rows(multidb_postgres) == 1


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_accepted_statements_run(unrestricted, multidb_postgres, mode):
    async with Client(unrestricted, mode=mode, elicitation_callback=answer("accept")) as client:
        explained = await client.call_tool("explain_query", {"sql": "DELETE FROM scratch", "analyze": True})
        assert explained.is_error is False
        assert rows(multidb_postgres) == 0
        dropped = await client.call_tool("execute_sql", {"sql": "DROP TABLE scratch"})
    assert dropped.is_error is False
    assert rows(multidb_postgres) is None
