# pyright: reportPrivateUsage=false

import json
from pathlib import Path

import pytest
from mcp import Client
from mcp import types
from mcp.server.mcpserver import MCPServer

import pgscope.server as app
from pgscope.database_config import parse_database_config
from pgscope.mcp_response import ToolResult
from pgscope.mcp_response import error_result
from pgscope.security.errors import PublicToolError
from pgscope.security.errors import to_public_error
from pgscope.sql.database_catalog import DatabaseCatalog
from pgscope.sql.database_registry import DatabaseRegistry
from tests.type_helpers import text_at


@pytest.mark.asyncio
async def test_tool_error_is_error_on_wire():
    server = MCPServer("test-wire-server")

    @server.tool()
    async def sample_fail():
        return error_result(
            PublicToolError("POOL_CAPACITY_EXCEEDED", "The database connection pool is at capacity.", retryable=True),
            request_id="trace-abc",
        )

    async with Client(server) as client:
        res = await client.call_tool("sample_fail", {})
        assert res.is_error is True
        assert res.structured_content is not None
        assert res.structured_content["error"]["code"] == "POOL_CAPACITY_EXCEEDED"
        assert res.structured_content["error"]["retryable"] is True
        assert res.structured_content["error"]["request_id"] == "trace-abc"
        assert len(res.content) >= 1
        assert "The database connection pool is at capacity." in text_at(res.content)


@pytest.mark.asyncio
async def test_structured_success_has_text_fallback():
    server = MCPServer("test-wire-server-success")

    @server.tool()
    async def sample_success():
        payload = {"database": "app_db", "total": 42}
        return ToolResult(content=[types.TextContent(type="text", text=json.dumps(payload))], structured_content=payload, is_error=False)

    async with Client(server) as client:
        res = await client.call_tool("sample_success", {})
        assert res.is_error is False
        assert res.structured_content == {"database": "app_db", "total": 42}
        assert len(res.content) == 1
        text_payload = json.loads(text_at(res.content))
        assert text_payload == {"database": "app_db", "total": 42}


@pytest.mark.asyncio
async def test_unexpected_exception_is_sanitized():
    server = MCPServer("test-wire-server-error")

    @server.tool()
    async def sample_throw():
        try:
            raise RuntimeError("Database connection password=supersecret failed")
        except Exception as exc:
            return error_result(to_public_error(exc))

    async with Client(server) as client:
        res = await client.call_tool("sample_throw", {})
        assert res.is_error is True
        assert res.structured_content is not None
        assert res.structured_content["error"]["code"] == "INTERNAL_ERROR"
        assert "supersecret" not in text_at(res.content)
        assert "supersecret" not in str(res.structured_content)


@pytest.mark.asyncio
async def test_restricted_database_tools_work_over_mcp_wire(multidb_postgres, monkeypatch):
    config = parse_database_config(
        {
            "DATABASE_URI": multidb_postgres.mcp_bootstrap_uri,
            "DATABASE_AUTO_DISCOVER": "true",
            "DATABASE_DEFAULT_DATABASE": "app_development",
        },
        None,
        None,
    )
    registry = DatabaseRegistry(config, DatabaseCatalog(config))
    await registry.start()
    monkeypatch.setattr(app, "database_config", config)
    monkeypatch.setattr(app, "registry", registry)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.RESTRICTED)

    wire_server = MCPServer("pgscope-integration")
    wire_server.add_tool(app.list_databases)
    wire_server.add_tool(app.execute_sql)
    try:
        async with Client(wire_server) as client:
            tools = await client.list_tools()
            assert {tool.name for tool in tools.tools} == {"list_databases", "execute_sql"}

            databases = await client.call_tool("list_databases", {})
            assert databases.is_error is False
            assert "app_development" in text_at(databases.content)

            select = await client.call_tool("execute_sql", {"sql": "SELECT 1 AS value"})
            assert select.is_error is False
            # MCP 2.x passes list[ContentBlock] returns through as plain content (no {"result": ...} copy).
            assert "1" in text_at(select.content)

            write = await client.call_tool(
                "execute_sql",
                {"sql": "INSERT INTO development_marker (id, label) VALUES (2, 'blocked')"},
            )
            assert write.is_error is True
            assert write.structured_content is not None, write.model_dump_json()
            assert write.structured_content["error"]["code"] == "SQL_VALIDATION_FAILED"
            assert write.structured_content["result"][0]["type"] == "text"
            assert multidb_postgres.mcp_password not in str(write.structured_content)
            assert multidb_postgres.mcp_password not in str(write.content)
            with multidb_postgres.admin("app_development") as conn:
                assert conn.execute("SELECT count(*) FROM development_marker").fetchone()[0] == 1
    finally:
        await registry.close_all()


@pytest.mark.asyncio
async def test_health_report_is_structured_on_wire(multidb_postgres, monkeypatch):
    from pgscope.database_health import HealthReport
    from pgscope.database_health.findings import CHECKS

    config = parse_database_config(
        {
            "DATABASE_URI": multidb_postgres.mcp_bootstrap_uri,
            "DATABASE_AUTO_DISCOVER": "true",
            "DATABASE_DEFAULT_DATABASE": "app_development",
        },
        None,
        None,
    )
    registry = DatabaseRegistry(config, DatabaseCatalog(config))
    await registry.start()
    monkeypatch.setattr(app, "database_config", config)
    monkeypatch.setattr(app, "registry", registry)
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.RESTRICTED)

    wire_server = MCPServer("pgscope-health")
    wire_server.add_tool(app.analyze_db_health)
    try:
        async with Client(wire_server) as client:
            tool = (await client.list_tools()).tools[0]
            assert tool.output_schema is not None
            assert {"database", "status", "findings"} <= set(tool.output_schema["properties"])

            health = await client.call_tool("analyze_db_health", {"health_type": "all"})
            assert health.is_error is False, health.model_dump_json()
            assert text_at(health.content).startswith("Invalid index check: [database-scoped: app_development] ")
            report = HealthReport.model_validate(health.structured_content)
            assert report.database == "app_development"
            assert {f.check for f in report.findings} == set(CHECKS)
            assert report.to_text() == text_at(health.content)
            assert len(report.findings) == 17

            subset = await client.call_tool("analyze_db_health", {"health_type": "transactions,checkpoint"})
            assert subset.is_error is False, subset.model_dump_json()
            assert [f["check"] for f in subset.structured_content["findings"]] == [
                "transactions.long_running",
                "transactions.xmin_holders",
                "checkpoint.pressure",
            ]

            invalid = await client.call_tool("analyze_db_health", {"health_type": "nope"})
            assert invalid.is_error is True
            assert invalid.structured_content is not None
            assert invalid.structured_content["error"]["code"] == "INVALID_HEALTH_TYPE"
    finally:
        await registry.close_all()


def test_sdk_compatibility_pinned():
    lock_file = Path(__file__).parents[2] / "uv.lock"
    assert lock_file.exists(), "uv.lock must exist"
    lock_text = lock_file.read_text(encoding="utf-8")
    assert 'name = "mcp"' in lock_text
    assert 'name = "fastmcp"' not in lock_text or 'name = "mcp"' in lock_text
