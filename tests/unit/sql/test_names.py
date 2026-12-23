import pytest
from pglast import parse_sql

from pgscope.sql import IndexDefinition
from pgscope.sql.names import raw_name
from pgscope.sql.names import sql_name


@pytest.mark.parametrize(
    ("parts", "expected"),
    [
        (("orders",), "orders"),
        (("sales", "orders"), "sales.orders"),
        ((None, "Users"), '"Users"'),
        (("order",), '"order"'),
        (("a b", "a.b"), '"a b"."a.b"'),
        (('a"b',), '"a""b"'),
        (("1a",), '"1a"'),
        (("a\n",), '"a\n"'),
        (("ação",), '"ação"'),
    ],
)
def test_sql_name(parts, expected):
    assert sql_name(*parts) == expected


@pytest.mark.parametrize("name", ["orders", "Users", "order", 'a"b', "a.b", 'x"; DROP TABLE t; --', "back\\slash", "it's"])
def test_raw_name_undoes_sql_name(name):
    assert raw_name(sql_name(name)) == name


@pytest.mark.parametrize("name", ['x"; DROP TABLE t; --', "back\\slash", "it's", "a;b", "a) WHERE (true"])
def test_hostile_names_stay_inside_the_index_definition(name):
    statements = parse_sql(IndexDefinition(sql_name(name, name), (sql_name(name),)).definition)
    assert len(statements) == 1
    index = statements[0].stmt
    assert (index.relation.schemaname, index.relation.relname) == (name, name)  # type: ignore[union-attr]
    assert [column.name for column in index.indexParams] == [name]  # type: ignore[union-attr]


def test_index_name_has_no_quotes_or_dots():
    assert IndexDefinition("sales.orders", ('"userId"',)).name == "crystaldba_idx_sales_orders_userId_1"
