import asyncio
from unittest.mock import AsyncMock
from unittest.mock import MagicMock
from unittest.mock import call

import psycopg
import pytest

from pgscope.query_limits.admission import QueryAdmission
from pgscope.sql import SqlDriver
from pgscope.sql.autocommit import requires_autocommit


@pytest.mark.parametrize(
    "sql",
    [
        "VACUUM t",
        "CREATE INDEX CONCURRENTLY i ON t (a)",
        "DROP INDEX CONCURRENTLY i",
        "REINDEX TABLE CONCURRENTLY t",
        "REINDEX SCHEMA s",
        "REINDEX SYSTEM d",
        "REINDEX DATABASE d",
        "CREATE DATABASE d",
        "DROP DATABASE d",
        "ALTER SYSTEM SET work_mem = '8MB'",
        "CREATE TABLESPACE s LOCATION '/tmp/s'",
        "DROP TABLESPACE s",
    ],
)
def test_statements_refused_inside_a_transaction(sql):
    assert requires_autocommit(sql) is True


@pytest.mark.parametrize(
    "sql",
    [
        "ANALYZE t",
        "CREATE INDEX i ON t (a)",
        "DROP INDEX i",
        "REINDEX TABLE t",
        "SELECT 1",
        "VACUUM t; SELECT 1",
        "not sql",
        "",
    ],
)
def test_everything_else_keeps_its_transaction(sql):
    assert requires_autocommit(sql) is False


@pytest.fixture
def connection():
    cursor = MagicMock(description=None)
    cursor.execute = AsyncMock()
    cursor.nextset.return_value = False
    connection = MagicMock(set_autocommit=AsyncMock(), close=AsyncMock(), rollback=AsyncMock())
    connection.cursor.return_value.__aenter__ = AsyncMock(return_value=cursor)
    connection.cursor.return_value.__aexit__ = AsyncMock(return_value=False)
    connection.executed = cursor.execute
    return connection


@pytest.mark.asyncio
async def test_driver_runs_the_statement_alone_in_autocommit(connection):
    assert await SqlDriver(conn=connection).execute_query("VACUUM t") is None
    assert connection.set_autocommit.await_args_list == [call(True), call(False)]
    assert connection.executed.await_args_list == [call("VACUUM t")]
    connection.close.assert_not_awaited()


@pytest.mark.asyncio
@pytest.mark.parametrize("error", [psycopg.errors.UndefinedTable("missing"), asyncio.CancelledError()])
async def test_autocommit_is_restored_when_the_statement_fails(connection, error):
    connection.executed.side_effect = error
    with pytest.raises(type(error)):
        await SqlDriver(conn=connection).execute_query("VACUUM t")
    assert connection.set_autocommit.await_args_list == [call(True), call(False)]


@pytest.mark.asyncio
async def test_connection_is_closed_when_autocommit_cannot_be_restored(connection):
    connection.executed.side_effect = psycopg.errors.UndefinedTable("missing")
    connection.set_autocommit.side_effect = [None, psycopg.ProgrammingError("stuck")]
    with pytest.raises(psycopg.errors.UndefinedTable):
        await SqlDriver(conn=connection).execute_query("VACUUM t")
    connection.close.assert_awaited_once()


@pytest.mark.asyncio
async def test_connection_is_closed_when_the_restore_is_cancelled(connection):
    connection.set_autocommit.side_effect = [None, asyncio.CancelledError()]
    with pytest.raises(asyncio.CancelledError):
        await SqlDriver(conn=connection).execute_query("VACUUM t")
    connection.close.assert_awaited_once()


@pytest.mark.asyncio
async def test_connection_owned_by_a_caller_is_never_switched(connection):
    await SqlDriver(conn=connection, owns_transaction=False).execute_query("VACUUM t")
    connection.set_autocommit.assert_not_awaited()


@pytest.mark.asyncio
async def test_statement_under_a_deadline_is_never_switched(connection):
    await QueryAdmission(1).run(lambda: SqlDriver(conn=connection).execute_query("VACUUM t"), 5)
    connection.set_autocommit.assert_not_awaited()


@pytest.mark.asyncio
async def test_read_only_statement_is_never_switched(connection):
    await SqlDriver(conn=connection).execute_query("VACUUM t", force_readonly=True)
    connection.set_autocommit.assert_not_awaited()
