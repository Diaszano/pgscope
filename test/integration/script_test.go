//go:build integration

package integration

import (
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
)

const scriptSetup = "CREATE TABLE public.t (id integer, name text); INSERT INTO public.t VALUES (1, 'a'), (2, 'b'), (3, 'c'); " +
	"ALTER TABLE public.t OWNER TO " + mcpRole

func TestScriptRunsEveryStatement(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, scriptSetup))
	for _, c := range []struct {
		sql, rows, tag string
	}{
		{"UPDATE t SET name = upper(name)", "", "UPDATE 3"},
		{"INSERT INTO t VALUES (4, 'd'); SELECT id, name FROM t WHERE id > 2 ORDER BY id", `{"id":3,"name":"C"},{"id":4,"name":"d"}`, "SELECT 2"},
		{"SELECT 1 AS a; DELETE FROM t WHERE id = 4", "", "DELETE 1"},
		{"VACUUM t", "", "VACUUM"},
		{"CREATE TEMP TABLE x (a int); DROP TABLE x", "", "DROP TABLE"},
		{"SELECT 1 AS id, 2 AS id", `{"id":1,"id_2":2}`, "SELECT 1"},
		{"", "", ""},
	} {
		x, err := pool.Script(t.Context(), c.sql, app.Bounds{Bytes: unlimited})
		if err != nil || joined(x.Rows) != c.rows || x.Command != c.tag || x.Limit != "" {
			t.Errorf("%s: got %s, %q, %q, %v", c.sql, joined(x.Rows), x.Command, x.Limit, err)
		}
	}
	wantValue(t, pool, app.SessionOptions{}, "SELECT string_agg(name, ',' ORDER BY id) FROM t", "A,B,C")
}

func TestScriptEndsTheTransactionItLeavesOpen(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, scriptSetup)) // one connection: each call reuses it
	if x, err := pool.Script(t.Context(), "BEGIN; INSERT INTO t VALUES (10, 'kept')", app.Bounds{Bytes: unlimited}); err != nil || x.Command != "INSERT 0 1" {
		t.Fatalf("got %q, %v", x.Command, err)
	}
	_, err := pool.Script(t.Context(), "BEGIN; INSERT INTO t VALUES (11, 'lost'); SELECT 1 / 0", app.Bounds{Bytes: unlimited})
	if err == nil || err.Error() != "SQL_ERROR: The database rejected the statement (SQLSTATE 22012)." {
		t.Errorf("got %v", err)
	}
	if _, err := pool.Script(t.Context(), "BEGIN; SELECT * FROM missing", app.Bounds{Bytes: unlimited}); err == nil {
		t.Error("the error was lost")
	}
	wantValue(t, pool, app.SessionOptions{}, "SELECT string_agg(name, ',' ORDER BY id) FROM t WHERE id >= 10", "kept")
	// The connection came back clean: no transaction, and the settings of the text undone by DISCARD ALL.
	if _, err := pool.Script(t.Context(), "SET work_mem = '7MB'; SET standard_conforming_strings = off", app.Bounds{Bytes: unlimited}); err != nil {
		t.Fatal(err)
	}
	page, err := pool.Script(t.Context(), "SELECT current_setting('work_mem') AS w, current_setting('standard_conforming_strings') AS s", app.Bounds{Bytes: unlimited})
	if err != nil || joined(page.Rows) == `{"w":"7MB","s":"off"}` || !strings.Contains(joined(page.Rows), `"s":"on"`) {
		t.Errorf("got %s, %v", joined(page.Rows), err)
	}
}

func TestScriptKeepsRowsWithinTheByteLimit(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, scriptSetup))
	row := `{"v":"` + strings.Repeat("x", 100) + `"}`
	// The rows past the limit are read and dropped: the UPDATE after them still runs.
	x, err := pool.Script(t.Context(), "SELECT repeat('x', 100) AS v FROM generate_series(1, 10000); UPDATE t SET name = 'z'; "+
		"SELECT repeat('x', 100) AS v FROM generate_series(1, 10000)", app.Bounds{Bytes: 3 * app.Cost([]byte(row))})
	if err != nil || len(x.Rows) != 3 || x.Limit != "max_result_bytes" || x.Command != "SELECT 10000" {
		t.Errorf("got %d rows, %q, %q, %v", len(x.Rows), x.Limit, x.Command, err)
	}
	wantValue(t, pool, app.SessionOptions{}, "SELECT count(*) FROM t WHERE name = 'z'", int64(3))
	if _, err := pool.Script(t.Context(), "SELECT repeat('x', 2000) AS v; UPDATE t SET name = 'y'", app.Bounds{Bytes: 1000}); err != nil {
		t.Errorf("the last statement has no rows: %v", err)
	}
	// The statements committed, so a row too large is a cut result, not a failure that a client would retry.
	for sql, tag := range map[string]string{
		"UPDATE t SET name = 'w'; SELECT repeat('x', 2000) AS v":                "SELECT 1",
		"INSERT INTO t VALUES (4, repeat('x', 2000)) RETURNING name":            "INSERT 0 1",
		"BEGIN; INSERT INTO t VALUES (5, repeat('x', 2000)) RETURNING name, id": "INSERT 0 1",
	} {
		x, err := pool.Script(t.Context(), sql, app.Bounds{Bytes: 1000})
		if err != nil || x.Rows != nil || x.Limit != "max_result_bytes" || x.Command != tag || len(x.Columns) == 0 {
			t.Errorf("%s: got %+v, %v", sql, x, err)
		}
	}
	wantValue(t, pool, app.SessionOptions{}, "SELECT count(*) FROM t WHERE name = 'w' AND id <= 3", int64(3))
	wantValue(t, pool, app.SessionOptions{}, "SELECT count(*) FROM t WHERE id IN (4, 5)", int64(2))
}

func TestScriptValuesIgnoreTheSettingsOfTheRole(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	admin := adminConn(t, s, "postgres")
	for _, setting := range []string{"DateStyle = 'SQL, DMY'", "bytea_output = 'escape'", "extra_float_digits = 0"} {
		execute(t, admin, "ALTER ROLE "+mcpRole+" IN DATABASE "+dbname+" SET "+setting)
	}
	page, err := openPool(t, s, dbname).Script(t.Context(), "SELECT '2026-12-24 20:28:45'::timestamp AS m, '\\x01ff'::bytea AS p, 0.1::float8 + 0.2::float8 AS f",
		app.Bounds{Bytes: unlimited})
	if want := `{"m":"2026-12-24T20:28:45","p":"01ff","f":0.30000000000000004}`; err != nil || joined(page.Rows) != want {
		t.Errorf("got %s, %v", joined(page.Rows), err)
	}
}
