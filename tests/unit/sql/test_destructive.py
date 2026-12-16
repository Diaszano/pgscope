import pytest

from pgscope.sql.destructive import destructive_reasons


@pytest.mark.parametrize(
    ("sql", "reasons"),
    [
        ("DROP TABLE orders", ["DROP TABLE"]),
        ("DROP TABLE IF EXISTS orders CASCADE", ["DROP TABLE"]),
        ("DROP INDEX idx", ["DROP INDEX"]),
        ("DROP SCHEMA app", ["DROP SCHEMA"]),
        ("DROP FUNCTION f(int)", ["DROP FUNCTION"]),
        ("DROP DATABASE app", ["DROP DATABASE"]),
        ("DROP ROLE bob", ["DROP ROLE"]),
        ("DROP OWNED BY bob", ["DROP OWNED"]),
        ("TRUNCATE orders", ["TRUNCATE"]),
        ("DELETE FROM orders", ["DELETE without WHERE"]),
        ("DELETE FROM orders USING customers", ["DELETE without WHERE"]),
        ("UPDATE orders SET total = 0", ["UPDATE without WHERE"]),
        ("ALTER TABLE orders DROP COLUMN total", ["ALTER TABLE DROP COLUMN"]),
        ("WITH gone AS (DELETE FROM orders RETURNING *) SELECT * FROM gone", ["DELETE without WHERE"]),
        ("EXPLAIN ANALYZE DELETE FROM orders", ["DELETE without WHERE"]),
        ("EXPLAIN (ANALYZE, BUFFERS) UPDATE orders SET total = 0", ["UPDATE without WHERE"]),
        ("COPY (DELETE FROM orders RETURNING *) TO STDOUT", ["DELETE without WHERE"]),
        ("SELECT 1; DROP TABLE orders", ["DROP TABLE"]),
        ("BEGIN; DELETE FROM orders; ROLLBACK", ["DELETE without WHERE"]),
        ("TRUNCATE a; DROP TABLE b; TRUNCATE c", ["TRUNCATE", "DROP TABLE"]),
        # Preparing or installing a rule is one step away from running it in the same call.
        ("PREPARE wipe AS DELETE FROM orders; EXECUTE wipe", ["DELETE without WHERE"]),
        ("CREATE RULE r AS ON INSERT TO orders DO INSTEAD DELETE FROM orders", ["DELETE without WHERE"]),
        ("SELECT 1 /* " + "x" * 5000 + " */; DROP TABLE orders", ["DROP TABLE"]),
    ],
)
def test_destructive_statements(sql: str, reasons: list[str]):
    assert destructive_reasons(sql) == reasons


@pytest.mark.parametrize(
    "sql",
    [
        "SELECT * FROM orders",
        "INSERT INTO orders VALUES (1)",
        "DELETE FROM orders WHERE id = 1",
        "UPDATE orders SET total = 0 WHERE id = 1",
        "CREATE TABLE t (id int)",
        "ALTER TABLE orders ADD COLUMN note text",
        "ALTER TABLE orders DROP CONSTRAINT orders_pkey",
        # Nothing below executes the statement it contains.
        "EXPLAIN DELETE FROM orders",
        "CREATE FUNCTION wipe() RETURNS void LANGUAGE sql BEGIN ATOMIC DELETE FROM orders; END",
        # Declared limits of the detector.
        "DELETE FROM orders WHERE true",
        "DO $$ BEGIN DELETE FROM orders; END $$",
        "MERGE INTO orders o USING src s ON o.id = s.id WHEN MATCHED THEN DELETE",
        # Unparseable input is left to the database.
        "DROP TABEL orders",
        "\\d orders",
        "",
        "-- just a comment",
        "SELECT '\ud800'",
    ],
)
def test_statements_that_do_not_ask(sql: str):
    assert destructive_reasons(sql) == []


@pytest.mark.parametrize(
    ("sql", "reasons"),
    [
        ("DELETE FROM orders", []),
        ("SELECT 1; DROP TABLE orders", ["DROP TABLE"]),
        ("DELETE FROM orders; TRUNCATE orders", ["TRUNCATE"]),
        ("SELECT 1; SELECT 2", []),
    ],
)
def test_only_later_statements_count_when_the_first_is_merely_planned(sql: str, reasons: list[str]):
    assert destructive_reasons(sql, first_statement_runs=False) == reasons
