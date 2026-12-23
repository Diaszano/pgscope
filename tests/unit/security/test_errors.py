import logging
from unittest.mock import AsyncMock

import psycopg
import pytest
from psycopg import OperationalError
from psycopg.errors import AdminShutdown
from psycopg.errors import DeadlockDetected
from psycopg.errors import LockNotAvailable
from psycopg.errors import QueryCanceled
from psycopg.errors import TooManyColumns
from psycopg.errors import UndefinedColumn
from psycopg.errors import UndefinedTable

from pgscope.security.errors import DatabaseNotAllowedError
from pgscope.security.errors import PublicToolError
from pgscope.security.errors import log_public_error
from pgscope.security.errors import to_public_error
from pgscope.sql.database_catalog import DiscoveryUnavailableError
from pgscope.sql.database_registry import PoolCapacityError
from pgscope.sql.safe_sql import SafeSqlDriver


def test_public_errors_hide_dsn_and_bind_params():
    secret = "postgresql://alice:secret@db.example/app"
    sql = "SELECT 'private literal'"
    try:
        try:
            raise RuntimeError(f"nested failure {secret}")
        except RuntimeError as nested:
            raise OperationalError(f"query {sql}; {secret}") from nested
    except OperationalError as exc:
        error = to_public_error(exc)

    assert error.code in {"INTERNAL_ERROR", "DATABASE_UNAVAILABLE"}
    assert secret not in str(error)
    assert "private literal" not in str(error)
    assert error.__cause__ is None


def test_expected_errors_preserve_safe_code():
    assert to_public_error(PoolCapacityError("secret db name")).code == "POOL_CAPACITY_EXCEEDED"
    assert to_public_error(DiscoveryUnavailableError("secret URI")).code == "DATABASE_UNAVAILABLE"
    assert to_public_error(DatabaseNotAllowedError("secret database")).code == "DATABASE_NOT_ALLOWED"
    with pytest.raises(ValueError) as exc:
        SafeSqlDriver(AsyncMock()).validate("SELECT pg_sleep('secret SQL')")
    error = to_public_error(exc.value)
    assert error.code == "SQL_VALIDATION_FAILED"
    assert "secret SQL" not in str(error)


def test_logger_uses_allowlisted_fields_only(caplog):
    exc = OperationalError("postgresql://alice:secret@db.example/app query SELECT 'private'")
    with caplog.at_level(logging.ERROR):
        log_public_error(logging.getLogger("security-test"), "execute_sql", exc, request_id="req-123")

    record = caplog.records[0]
    assert record.operation == "execute_sql"
    assert record.request_id == "req-123"
    assert record.error_class == "OperationalError"
    assert "secret" not in caplog.text
    assert "private" not in caplog.text
    assert not caplog.records[0].exc_info


def test_public_error_text_is_not_logged(caplog):
    err = PublicToolError("DATABASE_UNAVAILABLE", "Connection refused to secret_db")
    with caplog.at_level(logging.ERROR):
        log_public_error(logging.getLogger("security-test"), "test_operation", err, request_id="req-999")

    assert len(caplog.records) == 1
    record = caplog.records[0]
    assert record.operation == "test_operation"
    assert record.request_id == "req-999"
    assert record.error_class == "PublicToolError"
    assert "secret_db" not in str(record.__dict__)


def test_public_tool_error_has_stable_text_contract():
    error = PublicToolError("INTERNAL_ERROR", "The operation failed.")
    assert str(error) == "The operation failed."
    assert error.retryable is False


def test_sql_error_exposes_only_name_and_sqlstate():
    public = to_public_error(UndefinedColumn('column "secret_col" does not exist'))
    assert (public.code, public.retryable) == ("SQL_ERROR", False)
    assert public.message == "The database rejected the statement (UndefinedColumn, SQLSTATE 42703)."


def test_sql_error_subclass_is_reported_with_its_own_name():
    public = to_public_error(UndefinedTable("secret"))
    assert (public.code, public.retryable) == ("SQL_ERROR", False)
    assert public.message == "The database rejected the statement (UndefinedTable, SQLSTATE 42P01)."


def test_program_limit_is_the_fault_of_the_statement():
    public = to_public_error(TooManyColumns("secret"))
    assert (public.code, public.retryable) == ("SQL_ERROR", False)
    assert public.message == "The database rejected the statement (TooManyColumns, SQLSTATE 54011)."


def test_operational_error_without_sqlstate_stays_unavailable():
    assert to_public_error(OperationalError("secret")).code == "DATABASE_UNAVAILABLE"


def test_driver_error_without_sqlstate_stays_generic():
    assert to_public_error(psycopg.Error("secret")).code == "INTERNAL_ERROR"


@pytest.mark.parametrize(
    ("exc_type", "code"),
    [
        (QueryCanceled, "QUERY_TIMEOUT"),
        (LockNotAvailable, "DATABASE_UNAVAILABLE"),
        (DeadlockDetected, "DATABASE_UNAVAILABLE"),
        (AdminShutdown, "DATABASE_UNAVAILABLE"),
    ],
)
def test_sqlstate_errors_keep_their_earlier_codes(exc_type, code):
    # These carry an sqlstate; the SQL_ERROR branch must stay below the timeout and unavailable ones.
    assert to_public_error(exc_type("secret")).code == code
