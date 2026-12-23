"""With standard_conforming_strings = off PostgreSQL and the validator read '\\' differently; pgscope must turn it on."""

import asyncio
from functools import partial
from typing import cast

import pytest
from mcp.types import CallToolResult
from mcp.types import TextContent
from psycopg import AsyncConnection

import pgscope.server as app
import pgscope.sql.sql_driver as driver_module
from pgscope.query_limits.config import QueryBudgetConfig
from pgscope.sql import DbConnPool
from pgscope.sql import SafeSqlDriver
from pgscope.sql import SqlDriver
from pgscope.sql.database_session import database_session

pytestmark = pytest.mark.asyncio

OFF = "standard_conforming_strings = off"
# One SELECT for the validator. With the setting off, the first string ends later and the second one becomes SQL.
HOSTILE = "SELECT id FROM evil WHERE note <> '\\' AND note <> '; COMMIT; DROP TABLE victim; --' ORDER BY id"
SHOW = "SELECT current_setting('standard_conforming_strings') AS value"


@pytest.fixture(autouse=True)
def strings_off(hypopg_postgres):
    """Runs before the pools of unrestricted_tools open, so all their connections start with the setting off."""
    with hypopg_postgres.admin("app_development") as conn:
        try:
            conn.execute("CREATE TABLE victim (id int); CREATE TABLE evil (id int PRIMARY KEY, name text, note text)")
            conn.execute("INSERT INTO evil SELECT i, '''; DROP TABLE victim; --', 'x' FROM generate_series(1, 100) i; ANALYZE evil")
            conn.execute("ALTER TABLE victim OWNER TO mcp_test_role; ALTER TABLE evil OWNER TO mcp_test_role")
            conn.execute(f"ALTER DATABASE app_development SET {OFF}")
            yield conn
        finally:
            conn.execute("ALTER DATABASE app_development RESET standard_conforming_strings")
            conn.execute("DROP TABLE IF EXISTS victim, evil")


def assert_success(response, strings_off):
    assert strings_off.execute("SELECT to_regclass('victim') IS NOT NULL").fetchone() == (True,)
    assert not isinstance(response, CallToolResult) or not response.is_error, response
    assert "Error" not in cast(TextContent, (response.content if isinstance(response, CallToolResult) else response)[0]).text


@pytest.mark.parametrize("mode", [app.AccessMode.RESTRICTED, app.AccessMode.UNRESTRICTED])
@pytest.mark.parametrize(
    "call",
    [
        lambda: app.execute_sql(HOSTILE),
        lambda: app.execute_sql(HOSTILE, pagination="offset", page_size=5),
        lambda: app.execute_sql(HOSTILE, pagination="keyset", page_size=5),
        lambda: app.explain_query(HOSTILE, analyze=False, hypothetical_indexes=[]),
        lambda: app.explain_query(HOSTILE, analyze=False, hypothetical_indexes=[{"table": "evil", "columns": ["note"]}]),
        lambda: app.analyze_query_indexes([HOSTILE]),
    ],
    ids=["execute", "offset", "keyset", "explain", "hypothetical", "indexes"],
)
@pytest.mark.parametrize("guarded", [False, True])
async def test_user_sql_is_read_as_the_validator_reads_it(unrestricted_tools, strings_off, monkeypatch, mode, call, guarded):
    monkeypatch.setattr(app, "current_access_mode", mode)
    monkeypatch.setattr(app, "query_budget_config", QueryBudgetConfig(enabled=guarded))
    assert_success(await call(), strings_off)


async def test_explain_analyze_reads_strings_as_the_validator(unrestricted_tools, strings_off):
    """Restricted mode refuses EXPLAIN ANALYZE, so only the pool setting protects this path."""
    assert_success(await app.explain_query(HOSTILE, analyze=True, hypothetical_indexes=[]), strings_off)


@pytest.mark.parametrize("mode", [app.AccessMode.RESTRICTED, app.AccessMode.UNRESTRICTED])
async def test_sampled_value_stays_inside_its_literal(unrestricted_tools, strings_off, monkeypatch, mode):
    monkeypatch.setattr(app, "current_access_mode", mode)
    query = "SELECT id, name FROM evil WHERE note LIKE '\\' AND name = $1"
    # LIKE '\' has no character to escape, so PostgreSQL may refuse to run it, but it can always plan it
    assert_success(await app.explain_query(query, analyze=False, hypothetical_indexes=[]), strings_off)
    assert_success(await app.explain_query(query, analyze=False, hypothetical_indexes=[{"table": "evil", "columns": ["name"]}]), strings_off)
    assert_success(await app.analyze_query_indexes([query]), strings_off)


@pytest.mark.parametrize(
    "statement",
    [
        f"SET {OFF}",
        f"SET LOCAL {OFF}",
        "RESET standard_conforming_strings",
        "RESET ALL",
        "DISCARD ALL",
        "SELECT set_config('standard_conforming_strings', 'off', false)",
        "SELECT pg_catalog.set_config('standard_conforming_strings', 'off', true)",
        "UPDATE pg_settings SET setting = 'off' WHERE name = 'standard_conforming_strings'",
    ],
)
@pytest.mark.parametrize("guarded", [False, True])
async def test_restricted_client_cannot_turn_the_setting_off(unrestricted_tools, monkeypatch, statement, guarded):
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.RESTRICTED)
    monkeypatch.setattr(app, "query_budget_config", QueryBudgetConfig(enabled=guarded))
    response = await app.execute_sql(statement)
    assert isinstance(response, CallToolResult) and "SQL_VALIDATION_FAILED" in str(response.structured_content)


async def test_read_only_transactions_do_not_depend_on_the_pool(hypopg_postgres):
    """Behind a transaction pooler the SET made when the connection opened may be lost."""
    uri = hypopg_postgres.uri(hypopg_postgres.mcp_role, "app_development")
    async with await AsyncConnection.connect(uri) as connection:
        driver = SafeSqlDriver(SqlDriver(conn=connection))
        rows = await driver.execute_query(SHOW)
        assert rows and rows[0].cells == {"value": "on"}
        bounded = await SqlDriver(conn=connection).execute_bounded_query(SHOW, max_rows=1, max_result_bytes=1000, timeout_seconds=5)
        assert bounded.rows == [{"value": "on"}]


@pytest.mark.parametrize("restricted", [False, True])
async def test_sessions_do_not_depend_on_the_pool(hypopg_postgres, restricted):
    pool = DbConnPool(hypopg_postgres.uri(hypopg_postgres.mcp_role, "app_development"), max_size=1)
    try:
        async with (await pool.pool_connect()).connection() as connection:
            await connection.execute(f"SET {OFF}")
        async with database_session(None, restricted=restricted, registry=None, bootstrap_pool=pool) as driver:
            rows = await driver.execute_query(SHOW)
            assert rows and rows[0].cells == {"value": "on"}
    finally:
        await pool.close()


async def test_pool_connections_start_with_the_setting_on(hypopg_postgres):
    pool = DbConnPool(hypopg_postgres.uri(hypopg_postgres.mcp_role, "app_development"))
    try:
        rows = await SqlDriver(conn=pool).execute_query(SHOW)
        assert rows and rows[0].cells == {"value": "on"}
    finally:
        await pool.close()


async def test_failure_to_set_the_connection_up_is_a_connection_error(hypopg_postgres, monkeypatch):
    async def fail(connection):
        raise RuntimeError("cannot set the connection up")

    monkeypatch.setattr(driver_module, "_set_string_syntax", fail)
    monkeypatch.setattr(driver_module, "AsyncConnectionPool", partial(driver_module.AsyncConnectionPool, timeout=0.5))
    pool = DbConnPool(hypopg_postgres.uri(hypopg_postgres.mcp_role, "app_development"))
    with pytest.raises(ValueError, match="Connection attempt failed"):
        await asyncio.wait_for(pool.pool_connect(), 5)
    assert not pool.is_valid and pool.pool is None
