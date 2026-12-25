package sqlparse_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

func usages(t *testing.T, sql string) string {
	t.Helper()
	got, _, err := sqlparse.Binder{}.Conditions(sql)
	if err != nil {
		t.Fatalf("Conditions(%s): %v", sql, err)
	}
	return show(got)
}

func show(usages []indexing.Usage) string {
	out := ""
	for _, u := range usages {
		out += fmt.Sprintf("%s%v ", u.Table, u.Columns)
	}
	return out
}

// The cases of test_condition_column_collector_*, test_extract_condition_columns, test_complex_query_with_alias_in_conditions,
// test_condition_collector_with_order_by* and test_extract_columns_subquery of the Python version.
func TestConditions(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"SELECT hobby FROM users WHERE name = 'Alice' AND age > 25", "users[name age] "},
		{`SELECT u.name, o.order_date FROM users u JOIN orders o ON u.id = o.user_id
			WHERE o.status = 'pending' AND u.active = true`, "users[id active] orders[user_id status] "},
		{`SELECT u.name, u.age, COUNT(o.id) as order_count, o.order_date as begin_order_date, o.status as order_status
			FROM users u LEFT JOIN orders o ON u.id = o.user_id WHERE u.status = 'active'
			GROUP BY u.name HAVING COUNT(o.id) > 5 ORDER BY order_count DESC`, "users[id status] orders[user_id id] "},
		{`SELECT u.name, u.email, EXTRACT(YEAR FROM u.created_at) as join_year, COUNT(o.id) as order_count,
			SUM(o.total) as revenue FROM users u LEFT JOIN orders o ON u.id = o.user_id
			WHERE u.status = 'active' AND EXTRACT(YEAR FROM u.created_at) > 2020 GROUP BY u.name, u.email, join_year
			HAVING COUNT(o.id) > 10 AND SUM(o.total) > 1000 ORDER BY revenue DESC`, "users[id status created_at] orders[user_id id total] "},
		{"SELECT u.name, o.order_date FROM users u, orders o WHERE o.status = 'pending' AND u.active = true", "orders[status] users[active] "},
		{`SELECT u.name, o.order_date, o.amount FROM orders o JOIN users u ON o.user_id = u.id
			WHERE o.status = 'completed' ORDER BY o.order_date DESC`, "orders[user_id status order_date] users[id] "},
		{`SELECT u.name, COUNT(o.id) as order_count FROM users u LEFT JOIN orders o ON u.id = o.user_id
			WHERE u.status = 'active' GROUP BY u.name ORDER BY order_count DESC`, "users[id status] orders[user_id id] "},
		// The column of the subquery's SELECT list is not a condition.
		{"SELECT * FROM users WHERE id IN (SELECT user_id FROM orders WHERE status = 'pending')", "users[id] orders[status] "},
	} {
		if got := usages(t, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

// The cases of test_condition_columns_name_the_real_table of the Python version, and the scope of subqueries.
func TestConditionsNameTheRealTable(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"SELECT * FROM sales.orders o WHERE o.cust = 1", "sales.orders[cust] "},
		{"SELECT * FROM sales.orders WHERE orders.cust = 1", "sales.orders[cust] "},
		{"SELECT * FROM sales.orders WHERE sales.orders.cust = 1", "sales.orders[cust] "},
		{"SELECT * FROM orders WHERE public.orders.cust = 1", "orders[cust] "},
		{"SELECT * FROM sales.orders, public.orders WHERE sales.orders.a = 1 AND public.orders.b = 1", "sales.orders[a] public.orders[b] "},
		{`SELECT * FROM "Users" WHERE "userId" = 1`, `"Users"["userId"] `},
		{`SELECT * FROM "a""b" WHERE "x;y" = 1`, `"a""b"["x;y"] `},
		{"SELECT * FROM a JOIN b ON true WHERE zip = 1", "a[zip] b[zip] "},
		{"WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x WHERE city = 1", "people[zip] "},
		{"WITH x AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM x y WHERE y.city = 1", "people[zip] "},
		{"WITH people AS (SELECT * FROM people WHERE zip = 5) SELECT * FROM people WHERE city = 1", "people[zip] "},
		{"WITH x AS (SELECT * FROM people WHERE zip = 5), y AS (SELECT * FROM x WHERE a = 1) SELECT * FROM y WHERE b = 1", "people[zip] "},
		{"WITH x AS (SELECT 1) SELECT * FROM public.x WHERE a = 1", "public.x[a] "},
		{"WITH RECURSIVE x AS (SELECT * FROM t WHERE a = 1 UNION ALL SELECT * FROM x WHERE b = 1) SELECT * FROM x WHERE c = 1", "t[a] "},
		{"SELECT * FROM a o WHERE EXISTS (SELECT 1 FROM b WHERE b.x = o.y)", "b[x] a[y] "},
		// The alias of a subquery, of a function or of a CTE names no table, and hides the same alias outside.
		{"SELECT * FROM orders o JOIN (SELECT * FROM users o) s ON s.id = o.user_id WHERE o.total > 1", "orders[user_id total] "},
		{"SELECT * FROM (SELECT * FROM t) s WHERE x = 1 AND s.y = 1", ""},
		{"SELECT * FROM t s WHERE EXISTS (SELECT 1 FROM (SELECT 1 AS x) s WHERE s.x = 1)", ""},
		{"SELECT * FROM t s WHERE EXISTS (SELECT 1 FROM generate_series(1, 3) s WHERE s.x = 1)", ""},
		{"WITH c AS (SELECT 1 AS x) SELECT * FROM t s WHERE EXISTS (SELECT 1 FROM c s WHERE s.x = 1)", ""},
		{`SELECT * FROM t s WHERE EXISTS (SELECT 1 FROM XMLTABLE('/r' PASSING '<r/>' COLUMNS x int) s WHERE s.x = 1)`, ""},
		{`SELECT * FROM t s WHERE EXISTS (SELECT 1 FROM JSON_TABLE('[]'::jsonb, '$[*]' COLUMNS (x int PATH '$')) s WHERE s.x = 1)`, ""},
		{"SELECT * FROM t j WHERE EXISTS (SELECT 1 FROM a JOIN b USING (id) AS j WHERE j.id = 1)", ""},
		{"SELECT * FROM t j WHERE EXISTS (SELECT 1 FROM (a JOIN b ON true) j WHERE j.id = 1)", ""},
		{"SELECT * FROM t WHERE t.* IS NOT NULL", ""},
		{
			`SELECT * FROM "select" WHERE "userId" = 1 AND "a b" = 1 AND name = 1 AND "between" = 1 AND a$b = 1 AND "Ab" = 1`,
			`"select"["userId" "a b" name "between" a$b "Ab"] `,
		},
		{"SELECT a FROM t UNION SELECT b FROM u WHERE c = 1 ORDER BY 1", "u[c] "},
	} {
		if got := usages(t, c.sql); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, got, c.want)
		}
	}
}

func TestConditionsSystem(t *testing.T) {
	for sql, want := range map[string]bool{
		"SELECT 1":   true,
		"VALUES (1)": true,
		"SELECT * FROM pg_class WHERE relname = 'x'":                     true,
		"SELECT * FROM pg_catalog.pg_class c JOIN aurora_stat x ON true": true,
		"WITH t AS (SELECT 1) SELECT * FROM t":                           false, // as in the Python version, a CTE counts as a table "WITH pg_t AS (SELECT 1) SELECT * FROM pg_t": true,
		"SELECT * FROM pg_class WHERE oid IN (SELECT a FROM t)":          false,
		"SELECT * FROM information_schema.tables":                        false,
		`SELECT * FROM "pg_Class"`:                                       false,
	} {
		_, system, err := sqlparse.Binder{}.Conditions(sql)
		if err != nil || system != want {
			t.Errorf("%s: system = %v, %v", sql, system, err)
		}
	}
}

func TestConditionsRefuseAnythingButOneSelect(t *testing.T) {
	for _, sql := range []string{
		"UPDATE t SET a = 1 WHERE b = 2",
		"SELECT 1; SELECT 2",
		"SELECT * FROM t WHERE a = 1; DROP TABLE t",
		"EXPLAIN SELECT 1",
		"",
	} {
		_, _, err := sqlparse.Binder{}.Conditions(sql)
		wantCode(t, err, "SQL_VALIDATION_FAILED", "The SQL text is not a single SELECT statement.")
	}
	_, _, err := sqlparse.Binder{}.Conditions("SELEC 1")
	wantCode(t, err, "SQL_VALIDATION_FAILED", "The SQL statement could not be parsed.")
}

func TestConditionsBoundTheWork(t *testing.T) {
	tables := make([]string, 1000)
	for i := range tables {
		tables[i] = fmt.Sprintf("t%d", i)
	}
	from := "SELECT * FROM " + strings.Join(tables, ", ") + " WHERE "
	conditions := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf("c%d = 1", i%10)
		}
		return strings.Join(parts, " AND ")
	}
	// Every bare column goes to the 1,000 tables: 100,000 conditions would be 100 million pairs.
	_, _, err := sqlparse.Binder{}.Conditions(from + conditions(100_000))
	wantCode(t, err, "SQL_VALIDATION_FAILED", "The SQL text is too complex to analyze.")

	got, _, err := sqlparse.Binder{}.Conditions(from + conditions(500))
	if err != nil || len(got) != 1000 || len(got[999].Columns) != 10 {
		t.Errorf("Conditions gave %d tables, %v", len(got), err)
	}
	many := make([]string, 50_000)
	for i := range many {
		many[i] = fmt.Sprintf("c%d = 1", i)
	}
	got, _, err = sqlparse.Binder{}.Conditions("SELECT * FROM t WHERE " + strings.Join(many, " AND "))
	if err != nil || len(got) != 1 || len(got[0].Columns) != 50_000 || got[0].Columns[49_999] != "c49999" {
		t.Errorf("Conditions of 50,000 columns: %v", err)
	}
}
