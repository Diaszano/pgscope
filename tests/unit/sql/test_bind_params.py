# pyright: reportPrivateUsage=false
from types import MethodType
from typing import cast
from unittest.mock import AsyncMock
from unittest.mock import MagicMock

import pytest
from pglast import parse_sql
from pglast.ast import SelectStmt

from pgscope.index.dta_calc import ConditionColumnCollector
from pgscope.index.dta_calc import DatabaseTuningAdvisor
from pgscope.security.errors import PublicToolError
from pgscope.sql import ColumnCollector
from pgscope.sql import SqlBindParams
from pgscope.sql.bind_params import sql_literal
from pgscope.sql.names import sql_name

pytestmark = pytest.mark.asyncio

TIMESTAMP_STATS = {
    "data_type": "timestamp without time zone",
    "histogram_bounds": ["2024-01-01 00:00:00", "2024-02-01 00:00:00", "2024-03-01 00:00:00"],
}
HOSTILE = "x\\'; DROP TABLE o; --"


def params_with(stats):
    params = SqlBindParams(MagicMock())
    params._get_column_statistics = AsyncMock(side_effect=stats if callable(stats) else None, return_value=stats)
    return params


@pytest.mark.parametrize(
    ("query", "stats", "expected"),
    [
        (
            "select * from o where created_at between $1 and $2",
            TIMESTAMP_STATS,
            "select * from o where created_at between '2024-01-01 00:00:00' and '2024-03-01 00:00:00'",
        ),
        (
            "SELECT * FROM o WHERE Created_At BETWEEN $1 AND $2",
            TIMESTAMP_STATS,
            "SELECT * FROM o WHERE Created_At BETWEEN '2024-01-01 00:00:00' AND '2024-03-01 00:00:00'",
        ),
        ("select * from o where d between $1 and $2", {"data_type": "date"}, "select * from o where d between '2023-01-01' and '2023-01-31'"),
        (
            "select * from o where code between $1 and $2",
            {"data_type": "text", "common_vals": [100], "common_freqs": [1.0]},
            "select * from o where code between '95' and '105'",
        ),
        ("select * from o where name = $1", {"data_type": "text", "common_vals": ["O'Brien"]}, "select * from o where name = 'O''Brien'"),
        ("select * from o where code = $1", {"data_type": "text", "common_vals": [7]}, "select * from o where code = '7'"),
        (
            "select * from o where id = $1",
            {"data_type": "uuid", "histogram_bounds": ["a0000000-0000-0000-0000-000000000000"]},
            "select * from o where id = 'a0000000-0000-0000-0000-000000000000'",
        ),
        ("select * from o where id = $1", {"data_type": "uuid"}, "select * from o where id = '00000000-0000-0000-0000-000000000000'"),
        ("select * from o where v = $1", {"data_type": "double precision"}, "select * from o where v = 41.5"),
        ("select * from o where v = $1", {"data_type": "interval", "common_vals": ["1 day"]}, "select * from o where v = '1 day'"),
        ("SELECT * FROM o WHERE Name LIKE $1", {"data_type": "text"}, "SELECT * FROM o WHERE Name LIKE '%test%'"),
        (
            "SELECT * FROM o WHERE a > 1 AND n > $1",
            {"data_type": "integer", "common_vals": [1], "histogram_bounds": [5, 6, 7]},
            "SELECT * FROM o WHERE a > 1 AND n > 6",
        ),
    ],
)
async def test_parameters_become_valid_values(query, stats, expected):
    result = await params_with(stats).replace_parameters(query)
    assert result == expected
    assert len(parse_sql(result)) == 1


async def test_between_does_not_touch_longer_parameter_numbers():
    async def stats(_table, column):
        return {"data_type": "integer", "histogram_bounds": [10, 50, 100]} if column == "n" else {"data_type": "integer"}

    others = " and ".join(f"{column} = ${number}" for number, column in enumerate("abcdefgh", start=3))
    result = await params_with(stats).replace_parameters(f"select * from o where {others} and n between $1 and $2")
    assert "h = 100" not in result and "h = 41" in result and "n between 10 and 100" in result
    parse_sql(result)


@pytest.mark.parametrize("condition", ["name = $1", "name between $1 and $2"])
@pytest.mark.parametrize("data_type", ["text", "USER-DEFINED"])
async def test_hostile_sample_values_stay_inside_the_literal(condition, data_type):
    stats = {"data_type": data_type, "common_vals": [HOSTILE], "common_freqs": [1.0]}
    result = await params_with(stats).replace_parameters(f"select * from o where {condition}")
    statements = parse_sql(result)
    assert len(statements) == 1
    where = statements[0].stmt.whereClause  # type: ignore[union-attr]
    values = where.rexpr if isinstance(where.rexpr, tuple) else (where.rexpr,)
    assert {value.val.sval for value in values} == {HOSTILE}


async def test_parameter_like_text_inside_a_sample_value_is_kept():
    async def stats(_table, column):
        value = "$3" if column == "a" else "; DROP TABLE o; --"
        return {"data_type": "text", "common_vals": [value], "common_freqs": [1.0]}

    result = await params_with(stats).replace_parameters("select * from o where a between $1 and $2 and b = $3")
    assert result == "select * from o where a between '$3' and '$3' and b = '; DROP TABLE o; --'"


async def test_similar_column_names_are_not_confused():
    async def stats(_table, column):
        return {"data_type": "integer"} if column == "user_id" else {"data_type": "uuid"}

    result = await params_with(stats).replace_parameters("select id from o where user_id = $1")
    assert result == "select id from o where user_id = 41"


async def test_generic_replacement_keeps_case():
    params = SqlBindParams(MagicMock())
    result = params._replace_parameters_generic("SELECT 1 FROM o WHERE Status = $1 AND Name LIKE $2 AND n BETWEEN 5 AND $3")
    assert result == "SELECT 1 FROM o WHERE Status = 'active' AND Name LIKE '%' AND n BETWEEN 5 AND 100"


@pytest.mark.parametrize(
    ("value", "expected"),
    [
        (True, "true"),
        (False, "false"),
        (-5, "-5"),
        (1.5, "1.5"),
        (float("nan"), "'nan'"),
        ("it's", "'it''s'"),
        ("a\\'b", "E'a\\\\''b'"),
    ],
)
async def test_sql_literal(value, expected):
    assert sql_literal(value) == expected


async def test_workload_keeps_case():
    driver = MagicMock()
    driver.execute_query = AsyncMock(return_value=[])
    query = "SELECT * FROM \"Users\" WHERE status = 'ACTIVE'"
    workload = await DatabaseTuningAdvisor(driver)._validate_and_parse_workload([{"query": query}])
    assert workload[0]["query"] == query


@pytest.mark.parametrize(
    ("query", "expected"),
    [
        ('SELECT * FROM "Users" WHERE "userId" = $1', 'SELECT * FROM "Users" WHERE "userId" = 7'),
        ('SELECT * FROM "Users" u WHERE u."userId" BETWEEN $1 AND $2', 'SELECT * FROM "Users" u WHERE u."userId" BETWEEN 5 AND 9'),
        ('SELECT * FROM "Users" JOIN other ON true WHERE "userId" = $1', 'SELECT * FROM "Users" JOIN other ON true WHERE "userId" = 7'),
        ('SELECT * FROM other JOIN "Users" ON true WHERE "userId" BETWEEN $1 AND $2', None),
    ],
)
async def test_statistics_are_read_from_the_table_that_has_the_column(query, expected):
    async def stats(table, column):
        if (table, column) == ('"Users"', '"userId"'):
            return {"data_type": "integer", "common_vals": [7], "histogram_bounds": [5, 7, 9]}
        return None

    result = await params_with(stats).replace_parameters(query)
    assert result == (expected or 'SELECT * FROM other JOIN "Users" ON true WHERE "userId" BETWEEN 5 AND 9')


async def test_column_statistics_query_quotes_hostile_names():
    name = "x\\'; DROP TABLE o; --"
    driver = MagicMock()
    driver.execute_query = AsyncMock(return_value=[])
    await SqlBindParams(driver)._get_column_statistics(sql_name("public", name), sql_name(name))
    statements = parse_sql(driver.execute_query.call_args.args[0])
    assert len(statements) == 1


FAKE_PARAMETERS = [
    "'limit $1 offset $1 interval $1 x = $1'",
    "E'it\\'s (name = $1) between $1 and $1'",
    "$q$ name = $1 between $1 and $1 $q$",
    '"name = $1"',
    "7 -- limit $1 name = $1\n",
    "7 /* interval $1 /* name between $1 and $1 */ */",
]


@pytest.mark.parametrize("fake", FAKE_PARAMETERS, ids=["string", "escape", "dollar", "identifier", "line-comment", "block-comment"])
@pytest.mark.parametrize(
    ("clause", "expected"),
    [
        ("name = $1", "name = '; DROP TABLE o; --'"),
        ("name between $1 and $2", "name between '; DROP TABLE o; --' and '; DROP TABLE o; --'"),
        ("name like $1", "name like '%test%'"),
        ("lower(name) = $1", "lower(name) = 44"),
        ("d > now() - interval $1", "d > now() - interval '2 days'"),
        ("true limit $1 offset $2", "true limit 100 offset 0"),
    ],
)
async def test_only_real_parameters_are_replaced(fake, clause, expected):
    params = params_with({"data_type": "text", "common_vals": ["; DROP TABLE o; --"], "common_freqs": [1.0]})
    # The text before the parameter is not ASCII, so byte and character offsets differ
    query = "select 'ação 😀', {} from o where {}"
    assert await params.replace_parameters(query.format(fake, clause)) == query.format(fake, expected)
    assert await params.replace_parameters(f"select {fake}") == f"select {fake}"


@pytest.mark.parametrize("fake", FAKE_PARAMETERS)
async def test_generic_replacement_ignores_fake_parameters(fake):
    query = "update o set a = {} where n between $1 and $2 and id = $3 and name like $4 and v > $5"
    expected = "update o set a = {} where n between 10 and 100 and id = 46 and name like '%' and v > 'sample_value'"
    assert await params_with(None).replace_parameters(query.format(fake)) == expected.format(fake)


async def test_text_that_changes_the_number_of_statements_is_refused(monkeypatch):
    monkeypatch.setattr("pgscope.sql.bind_params.sql_literal", lambda value: f"'{value}'")  # a value that is not escaped
    params = params_with({"data_type": "text", "common_vals": ["'; DROP TABLE o; --"]})
    with pytest.raises(PublicToolError) as refused:
        await params.replace_parameters("select * from o where name = $1")
    assert refused.value.code == "SQL_VALIDATION_FAILED"


async def test_text_that_cannot_be_parsed_is_refused():
    with pytest.raises(PublicToolError, match="could not be parsed"):
        await params_with(None).replace_parameters("selec * from o where name = $1")


def columns_of(query):
    statement = cast(SelectStmt, parse_sql(query)[0].stmt)
    return ColumnCollector()(statement), ConditionColumnCollector()(statement)


@pytest.mark.parametrize(
    ("query", "conditions"),
    [
        ("SELECT lower(name) AS name FROM people WHERE zip = 5 ORDER BY name", {"zip", "name"}),
        ("SELECT zip AS zip FROM people WHERE zip = 5", {"zip"}),
        ("SELECT city AS zip FROM people WHERE zip = 5", {"zip"}),  # WHERE reads the column, not the alias
        ("SELECT city AS place FROM people ORDER BY place", {"city"}),
        ("SELECT city AS zip FROM people ORDER BY zip", {"city"}),  # ORDER BY prefers the alias
        ("SELECT city AS zip FROM people ORDER BY zip + 1", {"zip"}),  # but not inside an expression
        ("SELECT city AS zip, count(*) FROM people GROUP BY zip", set()),  # GROUP BY is not a condition
        ("SELECT city AS a, a AS b FROM people ORDER BY b", {"a"}),  # the aliased expression is not resolved again
        ("SELECT 1 FROM people WHERE id = (SELECT max(id) FROM people WHERE a = 1) AND zip = 5", {"id", "a", "zip"}),
    ],
)
async def test_select_aliases_follow_postgres(query, conditions):
    assert columns_of(query)[1].get("people", set()) == conditions


async def test_join_condition_never_reads_an_alias():
    query = "SELECT a.x AS y FROM a JOIN b ON y = b.id"
    assert columns_of(query)[1] == {"a": {"y"}, "b": {"y", "id"}}


@pytest.mark.parametrize(
    "query",
    [
        "SELECT * FROM t WHERE " + " + ".join(["a"] * 200) + " = 5",
        "SELECT * FROM t WHERE a = 5" + "".join(f" AND a IN (SELECT a FROM t WHERE a = {i}" for i in range(60)) + ")" * 60,
        "SELECT * FROM t " + " ".join(f"JOIN t t{i} ON t{i}.a = t.a" for i in range(60)),
    ],
    ids=["operators", "subqueries", "joins"],
)
async def test_each_node_is_visited_once(query):
    statement = cast(SelectStmt, parse_sql(query)[0].stmt)
    for collector in (ColumnCollector(), ConditionColumnCollector()):
        visit = collector.visit_ColumnRef
        visits = 0

        def counted(ancestors, node, visit=visit):
            nonlocal visits
            visits += 1
            assert visits <= 400  # stop at once instead of running for hours
            return visit(ancestors, node)

        collector.visit_ColumnRef = MethodType(lambda _self, ancestors, node, counted=counted: counted(ancestors, node), collector)
        assert collector(statement) == {"t": {"a"}}


async def test_very_long_expression_is_not_an_error():
    assert columns_of("SELECT * FROM t WHERE " + " + ".join(["a"] * 2000) + " = 5") == ({"t": {"a"}}, {"t": {"a"}})


INTEGER = {"data_type": "integer", "common_vals": [7], "common_freqs": [1.0], "histogram_bounds": [5, 7, 9]}


@pytest.mark.parametrize(
    ("condition", "stats", "expected"),
    [
        ("zip in ($1, $2)", INTEGER, "zip in (7, 7)"),
        ("zip in ($1::int, $2)", INTEGER, "zip in (7::int, 7)"),
        ("zip not in ($1)", INTEGER, "zip not in (7)"),
        ("zip = any($1)", INTEGER, "zip = any('{\"7\"}')"),
        ("zip = any($1::int[])", INTEGER, "zip = any('{\"7\"}'::int[])"),
        ("zip <> all($1)", INTEGER, "zip <> all('{\"7\"}')"),
        ("zip between $1::int and $2::int", {**INTEGER, "common_vals": None}, "zip between 5::int and 9::int"),
        ("zip between 1 and $1", {**INTEGER, "common_vals": None}, "zip between 1 and 9"),
        ("$1 = zip", INTEGER, "7 = zip"),
        ("zip in (1, $1) and other = $2", INTEGER, "zip in (1, 7) and other = 7"),
        # HOSTILE is x\'; DROP TABLE o; --
        (
            "name = any($1)",
            {"data_type": "text", "common_vals": [HOSTILE]},
            r"""name = any(E'{"x\\\\''; DROP TABLE o; --"}')""",
        ),
        (
            "name in ($1, $2)",
            {"data_type": "text", "common_vals": [HOSTILE]},
            r"""name in (E'x\\''; DROP TABLE o; --', E'x\\''; DROP TABLE o; --')""",
        ),
        ("name = any($1)", {"data_type": "text", "common_vals": ['a","b"}']}, r"""name = any(E'{"a\\",\\"b\\"}"}')"""),
    ],
)
async def test_list_and_cast_parameters(condition, stats, expected):
    result = await params_with(stats).replace_parameters(f"select * from people where {condition}")
    assert result == f"select * from people where {expected}"
    assert len(parse_sql(result)) == 1


@pytest.mark.parametrize(
    ("query", "column"),
    [
        ("SELECT a.id FROM a_uuid a JOIN b_int b ON a.b_id = b.id WHERE b.id = $1", ("b_int", "id")),
        ("SELECT a.id FROM a_uuid a JOIN b_int b ON a.b_id = b.id WHERE a.id = $1", ("a_uuid", "id")),
        ("SELECT a.id FROM a_uuid a JOIN b_int b ON a.b_id = b.id WHERE b.id BETWEEN $1 AND $2", ("b_int", "id")),
        ("SELECT id FROM a_uuid WHERE EXISTS (SELECT 1 FROM b_int a_uuid WHERE a_uuid.id = $1)", ("b_int", "id")),
        ("SELECT a.id FROM s.t a WHERE a.id IN ($1)", ("s.t", "id")),
        ("SELECT id FROM s.t WHERE s.t.id > $1", ("s.t", "id")),
    ],
)
async def test_the_qualifier_chooses_the_table(query, column):
    params = params_with({"data_type": "integer"})
    await params.replace_parameters(query)
    assert {call.args for call in cast(AsyncMock, params._get_column_statistics).await_args_list} == {column}


async def test_any_over_an_array_column_is_not_sampled_as_a_list():
    result = await params_with(INTEGER).replace_parameters("select * from people where $1 = any(tags)")
    assert "{" not in result
