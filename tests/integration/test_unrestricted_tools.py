import asyncio
from typing import cast

import psycopg
import pytest
import pytest_asyncio
from mcp.types import CallToolResult
from mcp.types import TextContent

import pgscope.server as app
from pgscope.sql import DbConnPool
from pgscope.sql import SqlDriver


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


@pytest_asyncio.fixture
async def single_connection_driver(fk_tables):
    """Driver over a pool of exactly one connection, so consecutive statements share it."""
    pool = DbConnPool(fk_tables.uri(fk_tables.mcp_role, "app_development"), min_size=1, max_size=1)
    try:
        yield SqlDriver(conn=pool)
    finally:
        await pool.close()


async def scalar(driver, query):
    rows = await driver.execute_query(query)
    return next(iter(rows[0].cells.values()))


async def assert_batch_rolls_back(driver):
    with pytest.raises(psycopg.errors.DivisionByZero):
        await driver.execute_query("INSERT INTO p VALUES (1, 1); SELECT 1/0")
    assert await scalar(driver, "SELECT count(*) FROM p") == 0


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


async def execute_sql_text(statement):
    result = await app.execute_sql(statement)
    blocks = result.content if isinstance(result, CallToolResult) else result
    return cast(TextContent, blocks[0]).text


@pytest.mark.asyncio
async def test_vacuum_runs(fk_tables):
    assert await execute_sql_text("VACUUM p") == "No results"


@pytest.mark.asyncio
async def test_concurrent_index_build_runs(fk_tables):
    with fk_tables.admin("app_development") as conn:
        conn.execute("GRANT CREATE ON SCHEMA public TO mcp_test_role")
        try:
            assert await execute_sql_text("CREATE INDEX CONCURRENTLY p_x_idx ON p (x)") == "No results"
            assert conn.execute("SELECT indisvalid FROM pg_index WHERE indexrelid = 'p_x_idx'::regclass").fetchone() == (True,)
        finally:
            conn.execute("REVOKE CREATE ON SCHEMA public FROM mcp_test_role")


@pytest.mark.asyncio
async def test_failed_vacuum_restores_transaction_mode(single_connection_driver):
    driver = single_connection_driver
    backend = await scalar(driver, "SELECT pg_backend_pid()")
    with pytest.raises(psycopg.errors.UndefinedTable):
        await driver.execute_query("VACUUM nao_existe")
    await assert_batch_rolls_back(driver)
    assert await scalar(driver, "SELECT pg_backend_pid()") == backend


@pytest.mark.asyncio
async def test_cancelled_vacuum_restores_transaction_mode(fk_tables, single_connection_driver):
    driver = single_connection_driver
    backend = await scalar(driver, "SELECT pg_backend_pid()")
    with fk_tables.admin("app_development") as blocker, fk_tables.admin("app_development") as observer:
        with blocker.transaction():
            blocker.execute("LOCK TABLE p IN ACCESS EXCLUSIVE MODE")
            task = asyncio.create_task(driver.execute_query("VACUUM p"))
            async with asyncio.timeout(10):
                while observer.execute("SELECT 1 FROM pg_locks WHERE pid = %s AND NOT granted", (backend,)).fetchone() is None:
                    await asyncio.sleep(0.05)
            task.cancel()
            with pytest.raises(asyncio.CancelledError):
                await task
    await assert_batch_rolls_back(driver)
