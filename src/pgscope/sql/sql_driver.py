"""SQL driver adapter for PostgreSQL connections."""

import asyncio
import logging
import math
import re
from contextlib import AbstractAsyncContextManager
from contextlib import nullcontext
from dataclasses import dataclass
from typing import Any
from typing import LiteralString
from urllib.parse import urlparse
from urllib.parse import urlunparse
from uuid import uuid4

from psycopg import AsyncConnection
from psycopg.rows import dict_row
from psycopg_pool import AsyncConnectionPool

from ..query_limits.admission import remaining_query_seconds
from ..query_limits.results import BoundedQueryResult
from ..query_limits.results import read_bounded_result
from ..security.errors import log_public_error
from .autocommit import requires_autocommit

logger = logging.getLogger(__name__)


def query_for_validation(query: str, params: tuple[object, ...] | None) -> str:
    """Expose bind positions to the AST validator without inserting parameter values."""
    if params is None:
        return query
    position = 0

    def placeholder(match):
        nonlocal position
        if match[0] == "%%":
            return "%"
        position += 1
        return f"${position}"

    parsed = re.sub(r"%%|%s", placeholder, query)
    if position != len(params):
        raise ValueError("Query parameter count does not match placeholders")
    return parsed


def obfuscate_password(text: str | None) -> str | None:
    """
    Obfuscate password in any text containing connection information.
    Works on connection URLs, error messages, and other strings.
    """
    if text is None:
        return None

    if not text:
        return text

    # Try first as a proper URL
    try:
        parsed = urlparse(text)
        if parsed.scheme and parsed.netloc and parsed.password:
            # Replace password with asterisks in proper URL
            netloc = parsed.netloc.replace(parsed.password, "****")
            return urlunparse(parsed._replace(netloc=netloc))
    except Exception:
        pass

    # Handle strings that contain connection strings but aren't proper URLs
    # Match postgres://user:password@host:port/dbname pattern
    url_pattern = re.compile(r"(postgres(?:ql)?:\/\/[^:]+:)([^@]+)(@[^\/\s]+)")
    text = re.sub(url_pattern, r"\1****\3", text)

    # Match connection string parameters (password=xxx)
    # This simpler pattern captures password without quotes
    param_pattern = re.compile(r'(password=)([^\s&;"\']+)', re.IGNORECASE)
    text = re.sub(param_pattern, r"\1****", text)

    # Match password in DSN format with single quotes
    dsn_single_quote = re.compile(r"(password\s*=\s*')([^']+)(')", re.IGNORECASE)
    text = re.sub(dsn_single_quote, r"\1****\3", text)

    # Match password in DSN format with double quotes
    dsn_double_quote = re.compile(r'(password\s*=\s*")([^"]+)(")', re.IGNORECASE)
    text = re.sub(dsn_double_quote, r"\1****\3", text)

    return text


# The validator reads '\' as a complete string. With this setting off PostgreSQL does not, and text inside a string runs as SQL.
SET_LOCAL_STRING_SYNTAX = "SET LOCAL standard_conforming_strings = on"


async def _set_string_syntax(connection: AsyncConnection[Any]) -> None:
    """Prepare a new pool connection; the read-only transactions repeat this, since a transaction pooler may lose it."""
    await connection.execute("SET standard_conforming_strings = on")
    await connection.commit()


class DbConnPool:
    """Database connection manager using psycopg's connection pool."""

    def __init__(self, connection_url: str | None = None, *, min_size: int = 1, max_size: int = 5):
        self.connection_url = connection_url
        self.min_size = min_size
        self.max_size = max_size
        self.pool: AsyncConnectionPool | None = None
        self._is_valid = False
        self._last_error = None
        self._open_lock = asyncio.Lock()
        self._open_attempts = 0
        self._open_failure: ValueError | None = None

    async def pool_connect(self, connection_url: str | None = None) -> AsyncConnectionPool:
        """Initialize connection pool with retry logic."""
        # If we already have a valid pool, return it
        if self.pool and self._is_valid:
            return self.pool

        attempts_before = self._open_attempts
        async with self._open_lock:
            # Re-check: another caller may have opened the pool while we waited
            if self.pool and self._is_valid:
                return self.pool

            # An attempt finished while we waited and failed: reuse its error instead of retrying serially
            if self._open_attempts != attempts_before and self._open_failure is not None:
                raise self._open_failure

            url = connection_url or self.connection_url
            self.connection_url = url
            if not url:
                self._is_valid = False
                self._last_error = "Database connection URL not provided"
                raise ValueError(self._last_error)

            # Close any existing pool before creating a new one
            await self.close()

            try:
                # Configure connection pool with appropriate settings
                self.pool = AsyncConnectionPool(
                    conninfo=url,
                    min_size=self.min_size,
                    max_size=self.max_size,
                    open=False,  # Don't connect immediately, let's do it explicitly
                    configure=_set_string_syntax,
                )

                # Open the pool explicitly
                await self.pool.open()

                # Test the connection pool by executing a simple query
                async with self.pool.connection() as conn:
                    async with conn.cursor() as cursor:
                        await cursor.execute("SELECT 1")

                self._is_valid = True
                self._last_error = None
                self._open_failure = None
                return self.pool
            except Exception as e:
                self._is_valid = False
                self._last_error = str(e)

                # Clean up failed pool
                await self.close()

                # Counted on completion so callers that queued during this attempt see it as new
                self._open_attempts += 1
                self._open_failure = ValueError(f"Connection attempt failed: {obfuscate_password(str(e))}")
                raise self._open_failure from e

    async def close(self) -> None:
        """Close the connection pool."""
        if self.pool:
            try:
                # Close the pool
                await self.pool.close()
            except Exception as e:
                log_public_error(logger, "close_connection_pool", e, level=logging.WARNING)
            finally:
                self.pool = None
                self._is_valid = False

    @property
    def is_valid(self) -> bool:
        """Check if the connection pool is valid."""
        return self._is_valid

    @property
    def last_error(self) -> str | None:
        """Get the last error message."""
        return self._last_error


class SqlDriver:
    """Adapter class that wraps a PostgreSQL connection with the interface expected by DTA."""

    @dataclass
    class RowResult:
        """Simple class to match the Griptape RowResult interface."""

        cells: dict[str, Any]

    def __init__(
        self,
        conn: Any = None,
        engine_url: str | None = None,
        *,
        owns_transaction: bool = True,
    ):
        """
        Initialize with a PostgreSQL connection or pool.

        Args:
            conn: PostgreSQL connection object or pool
            engine_url: Connection URL string as an alternative to providing a connection
            owns_transaction: False when a session context owns transaction boundaries and access mode
        """
        self.owns_transaction = owns_transaction
        if conn:
            self.conn = conn
            # Check if this is a connection pool
            self.is_pool = isinstance(conn, DbConnPool)
        elif engine_url:
            # Don't connect here since we need async connection
            self.engine_url = engine_url
            self.conn = None
            self.is_pool = False
        else:
            raise ValueError("Either conn or engine_url must be provided")

    def connect(self):
        if self.conn is not None:
            return self.conn
        if not self.owns_transaction:
            raise ValueError("The database session is closed")
        if self.engine_url:
            self.conn = DbConnPool(self.engine_url)
            self.is_pool = True
            return self.conn
        else:
            raise ValueError("Connection not established. Either conn or engine_url must be provided")

    def savepoint(self) -> AbstractAsyncContextManager[Any]:
        """Keep a failure inside the block from aborting the session's transaction; without a session there is nothing to protect."""
        connection: Any = self.conn
        if self.owns_transaction or connection is None:
            return nullcontext()
        return connection.transaction()  # already inside a transaction, so psycopg issues a SAVEPOINT

    async def execute_query(
        self,
        query: LiteralString,
        params: list[Any] | None = None,
        force_readonly: bool = False,
    ) -> list[RowResult] | None:
        """
        Execute a query and return results.

        Args:
            query: SQL query to execute
            params: Query parameters
            force_readonly: Whether to enforce read-only mode

        Returns:
            List of RowResult objects or None on error
        """
        try:
            if self.conn is None:
                self.connect()
                if self.conn is None:
                    raise ValueError("Connection not established")

            # Handle connection pool vs direct connection
            if self.is_pool:
                # For pools, get a connection from the pool
                pool = await self.conn.pool_connect()
                async with pool.connection() as connection:
                    return await self._execute_with_connection(connection, query, params, force_readonly=force_readonly)
            else:
                # Direct connection approach
                return await self._execute_with_connection(self.conn, query, params, force_readonly=force_readonly)
        except Exception as e:
            # Pools are never invalidated here: ordinary SQL errors leave them usable, opening
            # failures are handled in pool_connect, and psycopg_pool recovers broken connections.
            if self.conn and not self.is_pool and self.owns_transaction:
                self.conn = None

            raise e

    async def execute_bounded_query(
        self,
        query: LiteralString,
        *,
        max_rows: int,
        max_result_bytes: int,
        timeout_seconds: int,
        safe_row_yielding: bool = False,
        params: tuple[object, ...] | None = None,
    ) -> BoundedQueryResult:
        """Execute one validated read query and collect a bounded result."""
        from pglast.parser import parse_sql

        if len(parse_sql(query_for_validation(query, params))) != 1:
            raise ValueError("Bounded queries must contain exactly one SQL statement")
        if self.conn is None:
            self.connect()
        if self.conn is None:
            raise ValueError("Connection not established")
        if self.is_pool:
            pool = await self.conn.pool_connect()
            async with pool.connection() as connection:
                return await self._execute_bounded_with_connection(
                    connection,
                    query,
                    max_rows,
                    max_result_bytes,
                    timeout_seconds,
                    safe_row_yielding,
                    params,
                )
        return await self._execute_bounded_with_connection(
            self.conn,
            query,
            max_rows,
            max_result_bytes,
            timeout_seconds,
            safe_row_yielding,
            params,
        )

    async def _execute_bounded_with_connection(
        self, connection, query, max_rows, max_result_bytes, timeout_seconds, safe_row_yielding, params=None
    ) -> BoundedQueryResult:
        transaction_started = False
        try:
            async with connection.cursor(row_factory=dict_row) as control_cursor:
                if self.owns_transaction:
                    await control_cursor.execute("BEGIN TRANSACTION READ ONLY")
                    transaction_started = True
                    await control_cursor.execute("SET TRANSACTION READ ONLY")
                    await control_cursor.execute("SET LOCAL search_path = pg_catalog, public, pg_temp")
                    await control_cursor.execute(SET_LOCAL_STRING_SYNTAX)
                remaining = remaining_query_seconds()
                if remaining is not None:
                    milliseconds = max(1, math.ceil(remaining * 1000))
                    await control_cursor.execute(
                        "SELECT pg_catalog.set_config('statement_timeout', %s, true)",
                        [str(milliseconds)],
                    )
                from .safe_sql import validate_restricted_function_resolution

                await validate_restricted_function_resolution(control_cursor, query_for_validation(query, params))
                async with connection.cursor(name=f"bounded_{uuid4().hex}", row_factory=dict_row) as cursor:
                    await cursor.execute(query, params)
                    if cursor.description is None:
                        raise ValueError("Bounded query did not return rows")
                    result = await read_bounded_result(
                        cursor,
                        max_rows=max_rows,
                        max_result_bytes=max_result_bytes,
                        timeout_seconds=timeout_seconds,
                        safe_row_yielding=safe_row_yielding,
                    )
                if transaction_started:
                    await control_cursor.execute("ROLLBACK")
                    transaction_started = False
                return result
        except BaseException as e:
            if transaction_started:
                try:
                    await connection.rollback()
                except Exception as rollback_error:
                    log_public_error(logger, "rollback_transaction", rollback_error)
            log_public_error(logger, "execute_bounded_query", e)
            raise

    async def _execute_in_autocommit(self, connection, query) -> None:
        """Run one statement outside a transaction; the connection never leaves here in autocommit mode."""
        await connection.set_autocommit(True)
        try:
            async with connection.cursor() as cursor:
                await cursor.execute(query)
        finally:
            try:
                await connection.set_autocommit(False)
            except BaseException as e:
                # Closed, so the pool discards it instead of reusing it without transactions.
                await connection.close()
                log_public_error(logger, "restore_transaction_mode", e)
                if not isinstance(e, Exception):
                    raise

    async def _execute_with_connection(self, connection, query, params, force_readonly) -> list[RowResult] | None:
        """Execute query with the given connection."""
        transaction_started = False
        try:
            if not force_readonly and self.owns_transaction and not params and remaining_query_seconds() is None and requires_autocommit(query):
                await self._execute_in_autocommit(connection, query)
                return None

            async with connection.cursor(row_factory=dict_row) as cursor:
                remaining = remaining_query_seconds()
                # Start read-only transaction
                if force_readonly and self.owns_transaction:
                    transaction_started = True
                    await cursor.execute("BEGIN TRANSACTION READ ONLY")
                    # BEGIN inside an existing transaction does not change its access mode.
                    await cursor.execute("SET TRANSACTION READ ONLY")
                    await cursor.execute("SET LOCAL search_path = pg_catalog, public, pg_temp")
                    await cursor.execute(SET_LOCAL_STRING_SYNTAX)
                elif remaining is not None and self.owns_transaction:
                    transaction_started = True
                    await cursor.execute("BEGIN")

                remaining = remaining_query_seconds()
                if remaining is not None:
                    milliseconds = max(1, math.ceil(remaining * 1000))
                    await cursor.execute("SELECT pg_catalog.set_config('statement_timeout', %s, true)", [str(milliseconds)])

                if force_readonly:
                    from .safe_sql import validate_restricted_function_resolution

                    await validate_restricted_function_resolution(cursor, query)

                if params:
                    await cursor.execute(query, params)
                else:
                    await cursor.execute(query)

                # For multiple statements, move to the last statement's results
                while cursor.nextset():
                    pass

                if cursor.description is None:  # No results (like DDL statements)
                    if not force_readonly and self.owns_transaction:
                        await cursor.execute("COMMIT")
                    elif transaction_started:
                        await cursor.execute("ROLLBACK")
                        transaction_started = False
                    return None

                # Get results from the last statement only
                rows = await cursor.fetchall()

                # End the transaction appropriately
                if not force_readonly and self.owns_transaction:
                    await cursor.execute("COMMIT")
                elif transaction_started:
                    await cursor.execute("ROLLBACK")
                    transaction_started = False

                return [SqlDriver.RowResult(cells=dict(row)) for row in rows]

        except BaseException as e:
            # Try to roll back the transaction if it's still active
            if transaction_started:
                try:
                    await connection.rollback()
                except Exception as rollback_error:
                    log_public_error(logger, "rollback_transaction", rollback_error)

            log_public_error(logger, "execute_query", e)
            raise e
