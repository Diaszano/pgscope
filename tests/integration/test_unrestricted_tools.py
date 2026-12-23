from typing import cast

import pytest
import pytest_asyncio
from mcp.types import CallToolResult
from mcp.types import TextContent

import pgscope.server as app


@pytest_asyncio.fixture
async def fk_tables(unrestricted_tools):
    """Tables p, a and b (owned by the MCP role); dropped even when creation fails halfway."""
    try:
        with unrestricted_tools.admin("app_development") as conn:
            conn.execute("DROP TABLE IF EXISTS a, b, p CASCADE")
            conn.execute("CREATE TABLE p (x int, y int, PRIMARY KEY (y, x))")
            conn.execute("CREATE TABLE a (ax int, ay int, CONSTRAINT fk_p FOREIGN KEY (ax, ay) REFERENCES p (y, x))")
            conn.execute(
                "CREATE TABLE b (bx int, by1 int, CONSTRAINT b_pos CHECK (bx > 0), CONSTRAINT fk_p FOREIGN KEY (bx, by1) REFERENCES p (y, x))"
            )
            for table in ("p", "a", "b"):
                conn.execute(f"ALTER TABLE {table} OWNER TO mcp_test_role")
        yield unrestricted_tools
    finally:
        with unrestricted_tools.admin("app_development") as conn:
            conn.execute("DROP TABLE IF EXISTS a, b, p CASCADE")


@pytest.mark.asyncio
async def test_constraint_columns_come_only_from_the_requested_table(fk_tables):
    details = await app.database_inspection_service().get_object_details("public", "a")
    assert details["constraints"] == [{"name": "fk_p", "type": "FOREIGN KEY", "columns": ["ax", "ay"]}]
    details = await app.database_inspection_service().get_object_details("public", "p")
    assert next(c for c in details["constraints"] if c["type"] == "PRIMARY KEY")["columns"] == ["y", "x"]


@pytest.mark.asyncio
async def test_check_constraint_without_key_columns_still_listed(fk_tables):
    details = await app.database_inspection_service().get_object_details("public", "b")
    assert {"name": "b_pos", "type": "CHECK", "columns": []} in details["constraints"]


@pytest.mark.asyncio
async def test_sql_failure_is_an_error_with_sqlstate_only(fk_tables):
    result = cast(CallToolResult, await app.execute_sql("SELECT nope FROM p"))
    assert result.is_error is True
    text = cast(TextContent, result.content[0]).text
    assert "42703" in text and "nope" not in text
