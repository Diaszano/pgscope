"""Index analysis over schemas, quoted names, CTEs and existing indexes, against a real PostgreSQL with HypoPG."""

import ast
from typing import cast

import pytest
from mcp.types import CallToolResult
from mcp.types import TextContent

import pgscope.server as app

pytestmark = pytest.mark.asyncio

DROP = """
DROP SCHEMA IF EXISTS sales, "Odd""; Schema" CASCADE;
DROP TABLE IF EXISTS public.orders, "Users", items, people, cities, tokens CASCADE;
"""
CREATE = """
CREATE SCHEMA sales;
CREATE SCHEMA "Odd""; Schema";
CREATE TABLE public.orders AS SELECT i AS id, i AS cust FROM generate_series(1, 20000) i;
CREATE TABLE sales.orders AS SELECT * FROM public.orders;
CREATE TABLE "Users" AS SELECT i AS "userId", i AS userid FROM generate_series(1, 20000) i;
CREATE TABLE items AS SELECT i AS "order", i AS email_id, i % 2 = 0 AS deleted FROM generate_series(1, 20000) i;
CREATE TABLE cities AS SELECT i AS id, i AS mayor FROM generate_series(1, 20000) i;
CREATE TABLE people AS SELECT i AS id, i AS zip, i AS city_id FROM generate_series(1, 20000) i;
CREATE TABLE tokens AS
  SELECT gen_random_uuid() AS id, 'O''Brien\\' AS owner, timestamp '2024-01-01' + i * interval '1 hour' AS created_at
  FROM generate_series(1, 20000) i;
CREATE TABLE "Odd""; Schema"."it's; a\\ ""table" AS SELECT i AS "x'); DROP TABLE items; --" FROM generate_series(1, 20000) i;
CREATE INDEX items_email_deleted ON items (email_id) WHERE deleted;
GRANT USAGE ON SCHEMA sales, "Odd""; Schema" TO mcp_test_role;
GRANT SELECT ON ALL TABLES IN SCHEMA public, sales, "Odd""; Schema" TO mcp_test_role;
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
        (
            """SELECT * FROM "Odd""; Schema"."it's; a\\ ""table" WHERE "x'); DROP TABLE items; --" = 5""",
            """"Odd""; Schema"."it's; a\\ ""table\"""",
            """"x'); DROP TABLE items; --\"""",
        ),
    ],
    ids=["schema", "quotes", "keyword", "join-without-prefix", "cte", "partial-index", "hostile-names"],
)
async def test_index_is_recommended(any_mode, unrestricted_tools, query, table, column):
    result = await analyze([query])
    assert any(target == table and column in columns for target, *columns in recommended(result)), result
    # Every recommendation must be SQL that the database accepts as it is.
    with unrestricted_tools.admin("app_development") as conn, conn.transaction(force_rollback=True):
        for recommendation in result["recommendations"]:
            conn.execute(recommendation["index_definition"])
        assert conn.execute("SELECT to_regclass('items') IS NOT NULL").fetchone() == (True,)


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
