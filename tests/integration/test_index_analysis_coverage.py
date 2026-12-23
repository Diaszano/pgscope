"""Index analysis over schemas, quoted names, CTEs and existing indexes, against a real PostgreSQL with HypoPG."""

import ast
from typing import LiteralString
from typing import cast

import pytest
from mcp.types import CallToolResult
from mcp.types import TextContent

import pgscope.server as app
from pgscope.index.dta_calc import DatabaseTuningAdvisor
from pgscope.sql import DbConnPool
from pgscope.sql import SqlDriver

pytestmark = pytest.mark.asyncio

DROP = """
DROP SCHEMA IF EXISTS sales, "Odd""; Schema" CASCADE;
DROP TABLE IF EXISTS public.orders, "Users", items, people, cities, tokens, narrow CASCADE;
"""
CREATE = """
CREATE SCHEMA sales;
CREATE SCHEMA "Odd""; Schema";
CREATE TABLE public.orders AS SELECT i AS id, i AS cust FROM generate_series(1, 20000) i;
CREATE TABLE sales.orders AS SELECT * FROM public.orders;
CREATE TABLE "Users" AS SELECT i AS "userId", i AS userid FROM generate_series(1, 20000) i;
CREATE TABLE items AS
  SELECT i AS "order", i AS email_id, i % 2 = 0 AS deleted, json_build_object('a', i) AS payload, point(i, i) AS place,
         i::text::xid AS txid
  FROM generate_series(1, 20000) i;
CREATE TABLE cities AS SELECT i AS id, i AS mayor FROM generate_series(1, 20000) i;
CREATE TABLE people AS SELECT i AS id, i AS zip, i AS city_id FROM generate_series(1, 20000) i;
CREATE TABLE tokens AS
  SELECT gen_random_uuid() AS id, 'O''Brien\\' AS owner, timestamp '2024-01-01' + i * interval '1 hour' AS created_at
  FROM generate_series(1, 20000) i;
CREATE TABLE "Odd""; Schema"."it's; a\\ ""table" AS SELECT i AS "x'); DROP TABLE items; --" FROM generate_series(1, 20000) i;
CREATE TABLE narrow AS SELECT i AS a, i AS b, i AS c, i AS d FROM generate_series(1, 200000) i;
CREATE INDEX items_email_deleted ON items (email_id) WHERE deleted;
GRANT USAGE ON SCHEMA sales, "Odd""; Schema" TO mcp_test_role;
GRANT SELECT ON ALL TABLES IN SCHEMA sales, "Odd""; Schema" TO mcp_test_role;
GRANT SELECT ON public.orders, "Users", items, people, cities, tokens, narrow TO mcp_test_role;
ANALYZE;
"""


@pytest.fixture(scope="module")
def sample_tables(hypopg_postgres):
    with hypopg_postgres.admin("app_development") as conn:
        conn.execute(DROP)
        try:
            conn.execute(CREATE)
            yield
        finally:
            conn.execute(DROP)


@pytest.fixture(params=[app.AccessMode.UNRESTRICTED, app.AccessMode.RESTRICTED])
def any_mode(request, sample_tables, unrestricted_tools, monkeypatch):
    monkeypatch.setattr(app, "current_access_mode", request.param)


@pytest.fixture
def index_in_other_schema(sample_tables, unrestricted_tools):
    with unrestricted_tools.admin("app_development") as conn:
        conn.execute("CREATE INDEX orders_cust ON sales.orders (cust)")
        yield
        conn.execute("DROP INDEX sales.orders_cust")


async def analyze(queries, **options):
    response = await app.analyze_query_indexes(queries, **options)
    assert not isinstance(response, CallToolResult), response
    return ast.literal_eval(cast(TextContent, response[0]).text)


def recommended(result):
    recommendations = result["recommendations"]
    assert isinstance(recommendations, list), result
    return {(rec["index_target_table"], *rec["index_target_columns"]) for rec in recommendations}


@pytest.mark.parametrize(
    ("query", "table", "column"),
    [
        ("SELECT * FROM sales.orders WHERE cust = 5", "sales.orders", "cust"),
        ('SELECT * FROM "Users" WHERE "userId" = 5', '"Users"', '"userId"'),
        ('SELECT * FROM items WHERE "order" = 5', "items", '"order"'),
        ("SELECT * FROM cities c JOIN people p ON p.city_id = c.id WHERE zip = 5", "people", "zip"),
        ("WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city_id = 1", "people", "zip"),
        ("SELECT * FROM items WHERE email_id = 5", "items", "email_id"),
        ("SELECT zip AS zip FROM people WHERE zip = 5", "people", "zip"),
        ("SELECT id + 1 AS id FROM people WHERE zip = 5 ORDER BY id", "people", "zip"),
        (
            """SELECT * FROM "Odd""; Schema"."it's; a\\ ""table" WHERE "x'); DROP TABLE items; --" = 5""",
            """"Odd""; Schema"."it's; a\\ ""table\"""",
            """"x'); DROP TABLE items; --\"""",
        ),
    ],
    ids=["schema", "quotes", "keyword", "join-without-prefix", "cte", "partial-index", "self-alias", "self-alias-order-by", "hostile-names"],
)
async def test_index_is_recommended(any_mode, unrestricted_tools, query, table, column):
    result = await analyze([query])
    assert any(target == table and column in columns for target, *columns in recommended(result)), result
    # Every recommendation must be SQL that the database accepts as it is.
    with unrestricted_tools.admin("app_development") as conn, conn.transaction(force_rollback=True):
        for recommendation in result["recommendations"]:
            conn.execute(recommendation["index_definition"])
        assert conn.execute("SELECT to_regclass('items') IS NOT NULL").fetchone() == (True,)


async def test_each_query_on_a_narrow_table_gets_an_index(any_mode):
    found = recommended(await analyze([f"SELECT * FROM narrow WHERE {column} = 5" for column in "abcd"]))
    assert {columns[0] for _, *columns in found} == set("abcd")


async def test_index_in_another_schema_does_not_hide_the_recommendation(any_mode, index_in_other_schema):
    assert ("public.orders", "cust") in recommended(await analyze(["SELECT * FROM public.orders WHERE cust = 5"]))


async def test_existing_index_is_not_recommended_again(any_mode, index_in_other_schema):
    result = await analyze(["SELECT * FROM sales.orders WHERE cust = 5"])
    assert result["recommendations"] == "No index recommendations found."


async def test_unprefixed_column_is_never_given_to_a_table_without_it(any_mode):
    found = recommended(await analyze(["SELECT * FROM cities c JOIN people p ON p.city_id = c.id WHERE zip = 5"]))
    assert not any(table == "cities" and "zip" in columns for table, *columns in found)


async def test_cte_is_not_a_candidate_table(any_mode):
    found = recommended(await analyze(["WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city_id = 1"]))
    assert {table for table, *_ in found} == {"people"}


@pytest.fixture
def restricted_tools(sample_tables, unrestricted_tools, monkeypatch):
    monkeypatch.setattr(app, "current_access_mode", app.AccessMode.RESTRICTED)


async def test_bad_query_is_skipped(any_mode):
    bad = ["SELECT * FROM missing_table WHERE a = 1", "SELEC nope", "SELECT * FROM missing_table WHERE a = $1"]
    result = await analyze([bad[0], "SELECT * FROM items WHERE email_id = 5", *bad[1:]])
    assert result["recommendations"][0]["index_target_table"] == "items"
    assert [skipped["query"] for skipped in result["skipped_queries"]] == bad
    reasons = [skipped["reason"] for skipped in result["skipped_queries"]]
    assert "42P01" in reasons[0] and "parsed" in reasons[1] and "42P01" in reasons[2]
    assert "missing_table" not in str(reasons)


@pytest.mark.parametrize("condition", ["payload->>'a' = '5'", "place <@ box '((0,0),(1,1))'", "txid = '5'"])
async def test_column_without_btree_support_does_not_stop_the_analysis(any_mode, condition):
    result = await analyze([f"SELECT * FROM items WHERE {condition}", *(f"SELECT * FROM people WHERE zip = {i}" for i in range(3))])
    assert recommended(result) == {("people", "zip")}


async def test_long_skipped_query_is_cut(any_mode):
    bad = "SELECT * FROM missing_table WHERE a = '" + "x" * 500 + "'"
    result = await analyze(["SELECT * FROM items WHERE email_id = 5", bad])
    assert result["skipped_queries"][0]["query"] == bad[:200]


@pytest.mark.parametrize(
    "query",
    [
        "SELECT * FROM tokens WHERE id = $1",
        "SELECT * FROM tokens WHERE created_at BETWEEN $1 AND $2 AND id = $3",
        "SELECT * FROM tokens WHERE owner = $1 AND created_at > $2 AND owner BETWEEN $3 AND $4",
        'SELECT * FROM "tokens" WHERE "tokens"."id" = $1',
    ],
)
async def test_parameters_are_analyzed(any_mode, query):
    result = await analyze([query])
    assert "skipped_queries" not in result
    assert any(table in ("tokens", '"tokens"') for table, *_ in recommended(result))


async def test_restricted_skips_for_update(restricted_tools):
    locking = "SELECT * FROM items WHERE email_id = 5 FOR UPDATE"
    result = await analyze(["SELECT * FROM items WHERE email_id = 5", locking])
    assert len(result["recommendations"]) == 1
    assert result["skipped_queries"] == [{"query": locking, "reason": "The SQL statement is not allowed."}]


async def test_all_queries_failing_is_an_error(any_mode):
    response = await app.analyze_query_indexes(["SELECT * FROM missing_table WHERE a = 1"])
    assert isinstance(response, CallToolResult) and response.is_error
    assert response.structured_content is not None
    assert "NO_ANALYZABLE_QUERIES" in str(response.structured_content)
    assert "42P01" in cast(TextContent, response.content[0]).text


async def test_connection_survives_a_skipped_query(any_mode, unrestricted_tools):
    """A failed plan must not cost the pool its connection nor leave hypothetical indexes behind."""
    assert app.registry is not None
    async with app.registry.acquire("app_development") as pool:
        physical = await pool.pool_connect()
        before = physical.get_stats().get("connections_num", 0)
        await analyze(["SELECT * FROM missing_table WHERE a = 1", "SELECT * FROM items WHERE email_id = 5"])
        assert physical.get_stats().get("connections_num", 0) == before


async def test_size_budget_is_enforced(any_mode, unrestricted_tools):
    with unrestricted_tools.admin("app_development") as conn:
        try:
            conn.execute("CREATE TABLE big AS SELECT i AS id, i AS code, repeat('x', 100) AS filler FROM generate_series(1, 200000) i")
            conn.execute("GRANT SELECT ON big TO mcp_test_role; ANALYZE big")
            query = "SELECT * FROM big WHERE code = 5"
            assert (await analyze([query], max_index_size_mb=1))["recommendations"] == "No index recommendations found."

            # HypoPG indexes live in one backend, so the pool has a single connection.
            pool = DbConnPool(unrestricted_tools.uri(unrestricted_tools.mcp_role, "app_development"), max_size=1)
            try:
                session = await DatabaseTuningAdvisor(SqlDriver(conn=pool)).analyze_workload(query_list=[query], max_index_size_mb=100)
            finally:
                await pool.close()
            (recommendation,) = session.recommendations
            conn.execute(cast(LiteralString, recommendation.definition))
            row = conn.execute("SELECT pg_relation_size(indexrelid) FROM pg_index WHERE indrelid = 'big'::regclass").fetchone()
            assert row is not None
            assert row[0] / 2 <= recommendation.estimated_size_bytes <= row[0] * 2
        finally:
            conn.execute("DROP TABLE IF EXISTS big")


async def test_table_never_analyzed_has_no_negative_size(any_mode, unrestricted_tools):
    with unrestricted_tools.admin("app_development") as conn:
        try:
            conn.execute("CREATE TABLE fresh (a int) WITH (autovacuum_enabled = false); GRANT SELECT ON fresh TO mcp_test_role")
            assert conn.execute("SELECT reltuples FROM pg_class WHERE oid = 'fresh'::regclass").fetchone() == (-1,)
            result = await analyze(["SELECT * FROM fresh WHERE a = 5"])
            assert "error" not in result, result
            assert recommended(result) == {("fresh", "a")}
            assert result["recommendations"][0]["index_estimated_size"] == "0 Bytes"
        finally:
            conn.execute("DROP TABLE IF EXISTS fresh")


@pytest.mark.parametrize(
    "condition",
    [
        "note LIKE '%(name = $1)%'",
        "note LIKE '%(name = $1)%' AND name = $1",
        "note LIKE '%(name = $2)%' AND name BETWEEN $1 AND $2",
        "note LIKE E'\\'(name = $1)' AND name LIKE $1",
        "note LIKE $q$(name = $1)$q$ AND lower(name) = $1 LIMIT $2",
        "note LIKE '%' /* (name = $1) */ AND name = $1 -- (name = $1)",
    ],
)
@pytest.mark.parametrize("stored", ["; DROP TABLE victim; --", "'; DROP TABLE victim; --", "\\'; DROP TABLE victim; --"])
async def test_stored_value_never_runs_as_sql(any_mode, unrestricted_tools, condition, stored):
    with unrestricted_tools.admin("app_development") as conn:
        try:
            conn.execute("CREATE TABLE victim (id int); CREATE TABLE evil (id int, name text, note text)")
            conn.execute("ALTER TABLE victim OWNER TO mcp_test_role; ALTER TABLE evil OWNER TO mcp_test_role")
            conn.execute("INSERT INTO evil SELECT i, %s, 'x' FROM generate_series(1, 100) i", [stored])
            conn.execute("ANALYZE evil")
            query = f"SELECT id, name FROM evil WHERE {condition}"
            plain = await app.explain_query(query, analyze=False, hypothetical_indexes=[])
            hypothetical = await app.explain_query(query, analyze=False, hypothetical_indexes=[{"table": "evil", "columns": ["id"]}])
            await app.analyze_query_indexes([query])
            assert conn.execute("SELECT to_regclass('victim') IS NOT NULL").fetchone() == (True,)
            # A failed call would prove nothing. Two are expected: the value of lower(name) is guessed as a number,
            # and the restricted mode refuses LIKE with a parameter.
            restricted = app.current_access_mode == app.AccessMode.RESTRICTED
            fails = "lower(name)" in condition or (restricted and "LIKE $1" in condition)
            for response in (plain, hypothetical):
                assert isinstance(response, CallToolResult) == fails, response
        finally:
            conn.execute("DROP TABLE IF EXISTS victim, evil")


@pytest.mark.parametrize(
    ("query", "column"),
    [
        ("SELECT * FROM people WHERE zip IN ($1, $2)", "zip"),
        ("SELECT * FROM people WHERE zip = ANY($1)", "zip"),
        ("SELECT * FROM people WHERE zip = ANY($1::int[])", "zip"),
        ("SELECT * FROM people WHERE zip BETWEEN $1::int AND $2::int", "zip"),
        ("SELECT t.id FROM tokens t JOIN people p ON t.owner = p.city_id::text WHERE p.id = $1", "id"),
    ],
)
async def test_common_parameter_shapes_are_analyzed(any_mode, query, column):
    result = await analyze([query])
    assert "skipped_queries" not in result
    assert any(table == "people" and column in columns for table, *columns in recommended(result)), result


@pytest.mark.parametrize("condition", ["id = ANY($1)", "id IN ($1, $2)", "owner = ANY($1)", "created_at = ANY($1)", "created_at IN ($1)"])
async def test_list_parameters_of_other_types_can_be_planned(any_mode, condition):
    assert "skipped_queries" not in await analyze([f"SELECT * FROM tokens WHERE {condition}"])


async def test_candidate_with_an_unusable_column_keeps_the_others(any_mode, unrestricted_tools):
    """txid has no btree operator class: only the candidates that use it are dropped, and the session goes on."""
    result = await analyze(["SELECT * FROM items WHERE txid = '5' AND email_id = 5"])
    assert recommended(result) == {("items", "email_id")}
    assert "error" not in result


async def test_lost_connection_is_reported_as_unavailable(any_mode, unrestricted_tools, monkeypatch):
    original = SqlDriver.execute_query

    async def lose_connection(self, query, *args, **kwargs):
        if "EXPLAIN (" in query:
            with unrestricted_tools.admin("app_development") as conn:
                conn.execute("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = 'mcp_test_role'")
        return await original(self, query, *args, **kwargs)

    monkeypatch.setattr(SqlDriver, "execute_query", lose_connection)
    response = await app.analyze_query_indexes(["SELECT * FROM items WHERE email_id = 5"])
    assert isinstance(response, CallToolResult) and response.is_error
    error = response.structured_content
    assert error is not None and "DATABASE_UNAVAILABLE" in str(error) and "'retryable': True" in str(error), error


async def test_query_over_a_server_limit_is_skipped(any_mode):
    wide = f"SELECT {','.join(['zip'] * 1665)} FROM people"
    result = await analyze([wide, "SELECT * FROM people WHERE city_id = 5"])
    assert recommended(result) == {("people", "city_id")}
    assert result["skipped_queries"] == [{"query": wide[:200], "reason": "The database rejected the statement (TooManyColumns, SQLSTATE 54011)."}]


@pytest.mark.parametrize(("size", "condition"), [(3200, "p = '\\x00'"), (1500, "p = '\\x00' AND q = '\\x00'")], ids=["column", "combination"])
async def test_index_over_the_row_size_limit_is_dropped(any_mode, unrestricted_tools, size, condition):
    with unrestricted_tools.admin("app_development") as conn:
        try:
            conn.execute("CREATE TABLE wide (id int, p bytea STORAGE PLAIN, q bytea STORAGE PLAIN)")
            conn.execute(
                "INSERT INTO wide SELECT i, decode(repeat(lpad(to_hex(i), 4, '0'), %s), 'hex'), NULL FROM generate_series(1, 50) i", [size // 2]
            )
            conn.execute("UPDATE wide SET q = p")
            conn.execute("GRANT SELECT ON wide TO mcp_test_role; ANALYZE wide")
            result = await analyze([f"SELECT id FROM wide WHERE {condition}", "SELECT * FROM people WHERE city_id = 5"])
            assert ("people", "city_id") in recommended(result)
            assert not {("wide", "p", "q"), ("wide", "q", "p")} & recommended(result)
        finally:
            conn.execute("DROP TABLE IF EXISTS wide")
