import asyncio

import psycopg
import pytest
from psycopg import sql

from pgscope.security.errors import SQLValidationError
from pgscope.sql import SafeSqlDriver
from pgscope.sql import SqlDriver
from tests.type_helpers import first_item


@pytest.fixture
def restricted_database(multidb_postgres):
    pg = multidb_postgres
    database = pg.visible_databases[0]
    with pg.admin(database) as admin:
        admin.execute("CREATE TABLE public.restricted_marker (id integer)")
        admin.execute("INSERT INTO public.restricted_marker VALUES (1)")
        admin.execute(sql.SQL("GRANT SELECT, INSERT ON public.restricted_marker TO {}").format(sql.Identifier(pg.mcp_role)))
    try:
        yield pg, database
    finally:
        with pg.admin(database) as admin:
            admin.execute("DROP FUNCTION IF EXISTS public.lower(character varying)")
            admin.execute("DROP OPERATOR IF EXISTS public.= (character varying, character varying)")
            admin.execute("DROP FUNCTION IF EXISTS public.restricted_equal(character varying, character varying)")
            admin.execute("DROP TABLE public.restricted_marker")


@pytest.mark.asyncio
async def test_restricted_does_not_trust_shadowed_functions(restricted_database):
    pg, database = restricted_database
    with pg.admin(database) as admin:
        admin.execute("CREATE FUNCTION public.lower(character varying) RETURNS text LANGUAGE sql AS $$ SELECT 'shadowed'::text $$")
        # PostgreSQL prefers the exact public overload despite pg_catalog coming first.
        assert first_item(admin.execute("SELECT lower('X'::varchar)").fetchone()) == "shadowed"
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        safe = SafeSqlDriver(SqlDriver(conn=connection))
        with pytest.raises(SQLValidationError):
            await safe.execute_query("SELECT lower('X'::varchar)")
        safe = SafeSqlDriver(SqlDriver(conn=connection))
        rows = await safe.execute_query("SELECT pg_catalog.lower('X'::varchar) AS value")
        assert first_item(rows).cells == {"value": "x"}
        assert first_item(await safe.execute_query("SELECT id FROM public.restricted_marker")).cells == {"id": 1}


@pytest.mark.asyncio
async def test_readonly_transaction_prevents_real_writes(restricted_database):
    pg, database = restricted_database
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        assert first_item(await (await connection.execute("SHOW is_superuser")).fetchone()) == "off"
        driver = SqlDriver(conn=connection)
        # Exercise the database barrier directly, bypassing AST rejection.
        with pytest.raises(psycopg.errors.ReadOnlySqlTransaction):
            await driver.execute_query("INSERT INTO public.restricted_marker VALUES (2)", force_readonly=True)
        driver = SqlDriver(conn=connection)
        count = first_item(await driver.execute_query("SELECT count(*) AS count FROM public.restricted_marker", force_readonly=True))
        assert count.cells == {"count": 1}


@pytest.mark.asyncio
async def test_restricted_does_not_trust_shadowed_operators(restricted_database):
    pg, database = restricted_database
    with pg.admin(database) as admin:
        admin.execute(
            """
            CREATE FUNCTION public.restricted_equal(character varying, character varying)
            RETURNS boolean LANGUAGE plpgsql AS $$
            BEGIN
                PERFORM pg_catalog.pg_advisory_lock(6413403, 3);
                RETURN true;
            END
            $$
            """
        )
        admin.execute("CREATE OPERATOR public.= (FUNCTION = public.restricted_equal, LEFTARG = character varying, RIGHTARG = character varying)")
        # The exact public overload beats the catalog operator's implicit cast to text.
        admin.execute("BEGIN READ ONLY")
        assert first_item(admin.execute("SELECT 'a'::varchar = 'b'::varchar").fetchone()) is True
        admin.execute("ROLLBACK")
        with pg.admin(database) as observer:
            assert first_item(observer.execute("SELECT pg_catalog.pg_try_advisory_lock(6413403, 3)").fetchone()) is False
        admin.execute("SELECT pg_catalog.pg_advisory_unlock_all()")
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        safe = SafeSqlDriver(SqlDriver(conn=connection))
        with pytest.raises(SQLValidationError):
            await safe.execute_query("SELECT 'a'::varchar = 'b'::varchar")
        with pg.admin(database) as observer:
            assert first_item(observer.execute("SELECT pg_catalog.pg_try_advisory_lock(6413403, 3)").fetchone()) is True
        safe = SafeSqlDriver(SqlDriver(conn=connection))
        rows = await safe.execute_query("SELECT 'a'::varchar OPERATOR(pg_catalog.=) 'b'::varchar AS value")
        assert first_item(rows).cells == {"value": False}
        assert first_item(await safe.execute_query("SELECT id FROM public.restricted_marker")).cells == {"id": 1}


@pytest.mark.asyncio
async def test_legacy_select_still_works(restricted_database):
    pg, database = restricted_database
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        safe = SafeSqlDriver(SqlDriver(conn=connection))
        for table in ("public.restricted_marker", "restricted_marker"):
            rows = await safe.execute_query(f"SELECT id FROM {table}")
            assert first_item(rows).cells == {"id": 1}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "query",
    [
        "SELECT 'x'::public.restricted_domain",
        "SELECT 'x'::restricted_domain",
        "SELECT CAST('x' AS restricted_domain)",
        "SELECT '{x}'::restricted_domain[]",
    ],
)
async def test_restricted_rejects_domain_cast_without_side_effects(restricted_database, query):
    pg, database = restricted_database
    with pg.admin(database) as admin:
        admin.execute(
            """
            CREATE FUNCTION public.restricted_domain_check(text) RETURNS boolean LANGUAGE plpgsql AS $$
            BEGIN
                PERFORM pg_catalog.pg_advisory_lock(6413403, 4);
                RETURN true;
            END
            $$
            """
        )
        admin.execute("CREATE DOMAIN public.restricted_domain AS text CHECK (public.restricted_domain_check(VALUE))")
        try:
            admin.execute("BEGIN READ ONLY")
            assert first_item(admin.execute(query).fetchone()) is not None
            admin.execute("ROLLBACK")
            with pg.admin(database) as observer:
                assert first_item(observer.execute("SELECT pg_catalog.pg_try_advisory_lock(6413403, 4)").fetchone()) is False
            admin.execute("SELECT pg_catalog.pg_advisory_unlock_all()")
            async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
                safe = SafeSqlDriver(SqlDriver(conn=connection))
                with pytest.raises(SQLValidationError):
                    await safe.execute_query(query)
                with pg.admin(database) as observer:
                    assert first_item(observer.execute("SELECT pg_catalog.pg_try_advisory_lock(6413403, 4)").fetchone()) is True
                safe = SafeSqlDriver(SqlDriver(conn=connection))
                rows = await safe.execute_query("SELECT id::pg_catalog.text AS value FROM public.restricted_marker")
                assert first_item(rows).cells == {"value": "1"}
        finally:
            admin.execute("DROP DOMAIN public.restricted_domain")
            admin.execute("DROP FUNCTION public.restricted_domain_check(text)")


@pytest.mark.asyncio
async def test_restricted_allows_verified_extension_function(restricted_database):
    pg, database = restricted_database
    with pg.admin(database) as admin:
        admin.execute("CREATE EXTENSION pg_trgm")
    try:
        async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
            safe = SafeSqlDriver(SqlDriver(conn=connection))
            rows = await safe.execute_query("SELECT similarity('same', 'same') AS value")
            assert first_item(rows).cells == {"value": 1.0}
    finally:
        with pg.admin(database) as admin:
            admin.execute("DROP EXTENSION pg_trgm")


@pytest.mark.asyncio
async def test_cancelled_readonly_query_releases_transaction(restricted_database):
    pg, database = restricted_database
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        driver = SqlDriver(conn=connection)
        task = asyncio.create_task(driver.execute_query("SELECT pg_catalog.pg_sleep(30)", force_readonly=True))
        await asyncio.sleep(0.1)
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await task
        assert first_item(await driver.execute_query("SELECT 1 AS value", force_readonly=True)).cells == {"value": 1}


@pytest.fixture
def side_effect_database(restricted_database, hypopg_postgres):
    """Objects in public whose code takes an advisory lock, so a test can see that it ran."""
    pg, database = restricted_database
    with pg.admin(database) as admin:
        admin.execute(
            """
            CREATE EXTENSION IF NOT EXISTS citext;
            CREATE EXTENSION IF NOT EXISTS hypopg;
            CREATE TABLE public.probe (id integer, name character varying, status text);
            INSERT INTO public.probe VALUES (1, 'a', 'ok');
            CREATE FUNCTION public.probe_run(anyelement) RETURNS boolean LANGUAGE plpgsql IMMUTABLE AS
                $$ BEGIN PERFORM pg_catalog.pg_advisory_lock(6413403, 5); RETURN true; END $$;
            CREATE FUNCTION public.probe_compare(character varying, character varying) RETURNS boolean LANGUAGE plpgsql AS
                $$ BEGIN PERFORM pg_catalog.pg_advisory_lock(6413403, 5); RETURN true; END $$;
            CREATE FUNCTION public.probe_text(text) RETURNS boolean LANGUAGE sql AS 'SELECT public.probe_run(1)';
            CREATE FUNCTION public.probe_rows(VARIADIC public.probe[]) RETURNS boolean LANGUAGE sql AS 'SELECT public.probe_run(1)';
            CREATE FUNCTION public.status(text) RETURNS integer LANGUAGE sql AS 'SELECT 1';
            CREATE DOMAIN public.probe_domain AS text CHECK (public.probe_run(VALUE));
            CREATE DOMAIN public.probe_row_domain AS public.probe CHECK (public.probe_run(1));
            CREATE DOMAIN public.area AS text CHECK (public.probe_run(VALUE));
            CREATE DOMAIN public.name AS text;
            CREATE TYPE public.probe_wrapper AS (value public.probe_domain);
            CREATE TYPE public.probe_range AS RANGE (SUBTYPE = public.probe_domain);
            CREATE TYPE public.rank AS ENUM ('low');
            CREATE TABLE public.version (id integer);
            CREATE OPERATOR public.= (FUNCTION = public.probe_compare, LEFTARG = character varying, RIGHTARG = character varying);
            CREATE OPERATOR public.>= (FUNCTION = public.probe_compare, LEFTARG = character varying, RIGHTARG = character varying);
            CREATE OPERATOR public.=# (FUNCTION = public.probe_compare, LEFTARG = character varying, RIGHTARG = character varying);
            CREATE OPERATOR public.<<<# (FUNCTION = pg_catalog.pg_advisory_lock, LEFTARG = integer, RIGHTARG = integer);
            """
        )
        admin.execute(sql.SQL("GRANT SELECT ON public.probe TO {}").format(sql.Identifier(pg.mcp_role)))
    try:
        yield pg, database
    finally:
        with pg.admin(database) as admin:
            admin.execute(
                """
                DROP OPERATOR public.= (character varying, character varying);
                DROP OPERATOR public.>= (character varying, character varying);
                DROP OPERATOR public.=# (character varying, character varying);
                DROP OPERATOR public.<<<# (integer, integer);
                DROP TABLE public.version;
                DROP TYPE public.rank;
                DROP TYPE public.probe_range;
                DROP TYPE public.probe_wrapper;
                DROP DOMAIN public.probe_domain;
                DROP DOMAIN public.probe_row_domain;
                DROP DOMAIN public.area;
                DROP DOMAIN public.name;
                DROP FUNCTION public.probe_run(anyelement);
                DROP FUNCTION public.probe_compare(character varying, character varying);
                DROP FUNCTION public.status(text);
                DROP FUNCTION public.probe_text(text);
                DROP FUNCTION public.probe_rows(public.probe[]);
                DROP TABLE public.probe;
                DROP EXTENSION citext;
                """
            )


def _lock_is_free(pg, database) -> bool:
    with pg.admin(database) as observer:
        # Both forms of the key: (6413403, 5) and its bigint, 27545356141068293
        locks = "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid = 6413403 AND objid = 5"
        return first_item(observer.execute(locks).fetchone()) == 0


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "query",
    [
        "SELECT * FROM ts_stat('SELECT to_tsvector(pg_advisory_lock(6413403, 5)::text)')",
        "SELECT ts_rewrite('a'::tsquery, 'SELECT ''a''::tsquery, ''b''::tsquery FROM (SELECT pg_advisory_lock(6413403, 5)) x')",
        "SELECT hypopg_create_index('CREATE INDEX ON probe (id) WHERE probe_run(1)')",
        "SELECT hypopg_create_index('CREATE INDEX ON probe (id) WHERE (ROW(1)).probe_run')",
        "SELECT x.probe_run FROM public.probe x",
        "SELECT (x).probe_run FROM public.probe x",
        "SELECT x.probe_rows FROM public.probe x",
        "SELECT (x.status).probe_text FROM public.probe x",
        "SELECT x.probe_text FROM unnest(ARRAY['a'::text]) x",
        "SELECT unnest.probe_text FROM unnest(ARRAY['a'::text])",
        "SELECT (27545356141068293::int8).pg_advisory_lock",
        "SELECT x.pg_advisory_lock FROM unnest(ARRAY[27545356141068293::int8]) AS x",
        "SELECT x.pg_advisory_lock FROM CAST(27545356141068293 AS int8) AS x",
        "SELECT ('x'::text).probe_domain",
        "SELECT x.probe_domain FROM unnest(ARRAY['a'::text]) x",
        "SELECT x.probe_row_domain FROM probe x",
        "SELECT ('{x}'::text)._probe_domain",
        "SELECT ('{(x)}'::text)._probe_wrapper",
        "SELECT ('[a,b]'::text).probe_range",
        "SELECT area('x')",
        "SELECT name BETWEEN 'a'::varchar AND 'b'::varchar FROM probe",
        "SELECT name BETWEEN SYMMETRIC 'a'::varchar AND 'b'::varchar FROM probe",
        "SELECT name =# ANY (SELECT name FROM probe) FROM probe",
        "SELECT name IN (SELECT name FROM probe) FROM probe",
        "SELECT CASE name WHEN 'z'::varchar THEN 1 END FROM probe",
        "SELECT 1 FROM probe a JOIN probe b USING (name)",
        "SELECT 1 FROM probe a NATURAL JOIN probe b",
        "SELECT 6413403 <<<# 5",
    ],
)
async def test_restricted_never_runs_untrusted_code(side_effect_database, query):
    pg, database = side_effect_database
    with pg.admin(database) as admin:
        admin.execute("BEGIN READ ONLY")
        admin.execute("SET LOCAL search_path = pg_catalog, public, pg_temp")
        admin.execute(query)
        assert not _lock_is_free(pg, database), "the query must reach the code when nothing checks it"
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        with pytest.raises(SQLValidationError):
            await SafeSqlDriver(SqlDriver(conn=connection)).execute_query(query)
        assert _lock_is_free(pg, database)


@pytest.mark.asyncio
async def test_restricted_still_runs_ordinary_queries(side_effect_database):
    pg, database = side_effect_database
    async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
        safe = SafeSqlDriver(SqlDriver(conn=connection))
        for query in (
            # public.status(text) and the domain public.name cannot take a row; the public < belongs to citext, an allowed extension
            "SELECT p.status, p.name, p.id < 2 AS small FROM probe p, unnest(ARRAY[1]) AS n",
            "SELECT (p).id, e.key, (e).value FROM probe p, jsonb_each('{\"a\": 1}') AS e",
            "SELECT s.stddev, s.sha256, s.system FROM (SELECT 1 AS stddev, 2 AS sha256, 3 AS system) s",
            # an enum or a table may share the name of an allowed function
            "SELECT rank() OVER (ORDER BY p.id), version() FROM probe p",
            "SELECT hypopg_create_index('CREATE INDEX ON probe (lower(name), id) WHERE id > 0')",
        ):
            assert await safe.execute_query(query)


@pytest.mark.asyncio
async def test_restricted_rejects_row_function_reached_by_cast(side_effect_database):
    pg, database = side_effect_database
    with pg.admin(database) as admin:
        admin.execute("CREATE FUNCTION public.probe_cast(public.probe) RETURNS text LANGUAGE sql AS 'SELECT ''x''::text'")
        admin.execute("CREATE CAST (public.probe AS text) WITH FUNCTION public.probe_cast(public.probe) AS IMPLICIT")
        try:
            assert first_item(admin.execute("SELECT x.probe_text FROM probe x").fetchone()) is True
            async with await psycopg.AsyncConnection.connect(pg.uri(pg.mcp_role, database), autocommit=True) as connection:
                with pytest.raises(SQLValidationError):
                    await SafeSqlDriver(SqlDriver(conn=connection)).execute_query("SELECT x.probe_text FROM probe x")
        finally:
            admin.execute("DROP FUNCTION public.probe_cast(public.probe) CASCADE")
