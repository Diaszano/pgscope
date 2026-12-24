from unittest.mock import AsyncMock
from unittest.mock import Mock

import pytest

from pgscope.security.errors import SQLValidationError
from pgscope.sql import SafeSqlDriver
from pgscope.sql import SqlDriver


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "query",
    [
        "UPDATE public.items SET id = 2",
        "DELETE FROM public.items",
        "CREATE EXTENSION IF NOT EXISTS hypopg",
        "VACUUM public.items",
        "ANALYZE public.items",
        "EXPLAIN ANALYZE SELECT 1",
        "WITH changed AS (DELETE FROM public.items RETURNING *) SELECT * FROM changed",
    ],
)
async def test_restricted_rejects_write_ast_and_data_modifying_ctes(query):
    driver = Mock(spec=SqlDriver)
    driver.execute_query = AsyncMock()
    with pytest.raises(SQLValidationError):
        await SafeSqlDriver(driver).execute_query(query)
    driver.execute_query.assert_not_awaited()


@pytest.mark.parametrize(
    "query",
    [
        "SELECT public.lower('x')",
        """SELECT "PG_CATALOG".lower('x')""",
        "SELECT 1 OPERATOR(public.+) 2",
        "SELECT 'x'::public.restricted_domain",
        """SELECT 'x'::"PG_CATALOG".text""",
        "SELECT 1 OPERATOR(public.=) ANY (SELECT 1)",
        "SELECT id FROM items ORDER BY id USING OPERATOR(public.<)",
    ],
)
def test_restricted_rejects_explicit_untrusted_resolution(query):
    with pytest.raises(SQLValidationError):
        SafeSqlDriver(Mock()).validate(query)


def test_restricted_policy_accepts_qualified_reads():
    from pgscope.sql.safe_sql import validate_restricted_sql

    validate_restricted_sql("SELECT pg_catalog.lower(name) FROM public.items")


@pytest.mark.parametrize(
    "query",
    [
        "SELECT * FROM ts_stat('SELECT 1')",
        "SELECT pg_catalog.ts_rewrite('a'::tsquery, 'SELECT 1')",
        "SELECT pg_input_is_valid('x', 'public.items')",
        "SELECT * FROM pg_input_error_info('x', 'public.items')",
        "SELECT hypopg_create_index('CREATE INDEX ON items (pg_sleep(1))')",
        "SELECT hypopg_create_index('CREATE INDEX ON items ((public.f(id)))')",
        "SELECT hypopg_create_index('CREATE INDEX ON items (id) WHERE public.f(id)')",
        "SELECT hypopg_create_index('CREATE INDEX ON items (id); CREATE INDEX ON items (pg_sleep(1))')",
        "SELECT hypopg_create_index('SELECT 1')",
        "SELECT hypopg_create_index('not sql')",
        "SELECT hypopg_create_index(definition) FROM items",
        "SELECT hypopg_create_index('CREATE INDEX ON items (id)' || definition) FROM items",
        "SELECT hypopg_create_index()",
    ],
)
def test_restricted_rejects_unchecked_text(query):
    with pytest.raises(SQLValidationError):
        SafeSqlDriver(Mock()).validate(query)


@pytest.mark.parametrize(
    "definition",
    [
        "CREATE INDEX ON public.items USING gin (name gin_trgm_ops) INCLUDE (id)",
        "CREATE INDEX ON items (lower(name), id DESC) WHERE id > 10",
    ],
)
def test_restricted_accepts_checked_index_definitions(definition):
    SafeSqlDriver(Mock()).validate(f"SELECT hypopg_create_index('{definition}')")
