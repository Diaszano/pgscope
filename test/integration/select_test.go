//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
)

func selectPage(t *testing.T, p app.Pool, sql string, args []any, b app.Bounds) (page app.Page, err error) {
	t.Helper()
	err = p.WithSession(t.Context(), app.SessionOptions{ReadOnly: true, Timeout: 10 * time.Second}, func(ctx context.Context, s app.Session) error {
		page, err = s.Select(ctx, sql, args, b)
		return err
	})
	return page, err
}

func joined(rows []json.RawMessage) string {
	parts := make([]string, len(rows))
	for i, row := range rows {
		parts[i] = string(row)
	}
	return strings.Join(parts, ",")
}

const unlimited = 1 << 30

func TestSelectRowLimit(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	for _, c := range []struct {
		count, rows, want int
		limit             string
	}{
		{0, 3, 0, ""},
		{3, 3, 3, ""},
		{4, 3, 3, "max_rows"},
		{250, 250, 250, ""}, // more than one FETCH
		{251, 250, 250, "max_rows"},
		{250, 0, 250, ""},
	} {
		page, err := selectPage(t, pool, "SELECT g AS n FROM generate_series(1, $1::int) g", []any{c.count}, app.Bounds{Rows: c.rows, Bytes: unlimited})
		if err != nil || len(page.Rows) != c.want || page.Limit != c.limit || len(page.Columns) != 1 || page.Columns[0] != "n" {
			t.Errorf("%d rows, limit %d: got %d rows, %q, %q, %v", c.count, c.rows, len(page.Rows), page.Limit, page.Columns, err)
			continue
		}
		if c.want > 0 && (string(page.Rows[c.want-1]) != `{"n":`+itoa(c.want)+`}` || len(page.Last) != 1 || *page.Last[0] != itoa(c.want)) {
			t.Errorf("last row %s, %v", page.Rows[c.want-1], page.Last)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestSelectByteLimit(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	const sql = "SELECT repeat('x', 100) AS v FROM generate_series(1, 10)"
	cost := app.Cost([]byte(`{"v":"` + strings.Repeat("x", 100) + `"}`))
	for _, c := range []struct {
		bytes, want int
		limit       string
	}{
		{3 * cost, 3, "max_result_bytes"},
		{4*cost - 1, 3, "max_result_bytes"},
		{10 * cost, 10, ""},
	} {
		page, err := selectPage(t, pool, sql, nil, app.Bounds{Rows: 0, Bytes: c.bytes})
		if err != nil || len(page.Rows) != c.want || page.Limit != c.limit {
			t.Errorf("%d bytes: got %d rows, %q, %v", c.bytes, len(page.Rows), page.Limit, err)
		}
	}

	_, err := selectPage(t, pool, "SELECT repeat('x', 5000000) || generate_series(1, 1000000000) AS v", nil, app.Bounds{Rows: 10, Bytes: 1 << 20})
	wantCode(t, err, "RESULT_TOO_LARGE")
	if err == nil || err.Error() != "RESULT_TOO_LARGE: The query result exceeds the response size limit." {
		t.Errorf("got %v", err)
	}
}

// A row past the one that crosses the limit divides by zero: reading it would fail the query.
func TestSelectFetchesNoRowPastTheByteLimit(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	row := `{"v":"` + strings.Repeat("x", 100) + `"}`
	page, err := selectPage(t, pool, "SELECT CASE WHEN g <= 3 THEN repeat('x', 100) ELSE (1 / (g - g))::text END AS v FROM generate_series(1, 100) g",
		nil, app.Bounds{Rows: 0, Bytes: 2*app.Cost([]byte(row)) + 10})
	if err != nil || len(page.Rows) != 2 || page.Limit != "max_result_bytes" {
		t.Errorf("got %d rows, %q, %v", len(page.Rows), page.Limit, err)
	}
	_, err = selectPage(t, pool, "SELECT CASE WHEN g = 1 THEN repeat('x', 2000000) ELSE (1 / (g - g))::text END AS v FROM generate_series(1, 100) g",
		nil, app.Bounds{Rows: 0, Bytes: 1 << 20})
	wantCode(t, err, "RESULT_TOO_LARGE")
}

func TestSelectStopsEarlyOnAHugeResult(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	// In the select list, not in FROM, where PostgreSQL would build the whole set before the first row.
	for _, b := range []app.Bounds{{Rows: 5, Bytes: unlimited}, {Rows: 0, Bytes: 1 << 20}} {
		start := time.Now()
		page, err := selectPage(t, pool, "SELECT generate_series(1, 1000000000) AS g", nil, b)
		if err != nil || page.Limit == "" || time.Since(start) > 5*time.Second {
			t.Errorf("%+v: got %d rows, %q, %v in %v", b, len(page.Rows), page.Limit, err, time.Since(start))
		}
	}
}

func TestSelectParameters(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	page, err := selectPage(t, pool, "SELECT $1::int + $2::int AS sum, $3::text AS label -- a comment at the end", []any{1, 2, "a'b"}, app.Bounds{Rows: 10, Bytes: unlimited})
	if err != nil || joined(page.Rows) != `{"sum":3,"label":"a'b"}` {
		t.Errorf("got %s, %v", joined(page.Rows), err)
	}
}

func TestSelectValues(t *testing.T) {
	s := startPostgres(t)
	plain := newDatabase(t, s, "")
	// Settings of the role that would change the text of the values.
	altered := newDatabase(t, s, "")
	admin := adminConn(t, s, "postgres")
	for _, setting := range []string{"DateStyle = 'SQL, DMY'", "bytea_output = 'escape'", "TimeZone = 'America/Sao_Paulo'", "extra_float_digits = 0"} {
		execute(t, admin, "ALTER ROLE "+mcpRole+" IN DATABASE "+altered+" SET "+setting)
	}
	const sql = `SELECT 1::int2 AS a, 2::int4 AS b, 3::int8 AS c, 4::oid AS d, true AS e, 1.5::float8 AS f, 'NaN'::float8 AS g,
		'-Infinity'::float4 AS h, 0.1::float4 AS i, 0.1::float8 + 0.2::float8 AS ab, 1.10::numeric AS j, 'NaN'::numeric AS k, '2026-12-24'::date AS l,
		'2026-12-24 20:28:45.500501'::timestamp AS m, '2026-12-24 20:28:45.5-03'::timestamptz AS n, 'infinity'::timestamptz AS o,
		'\x01ff'::bytea AS p, '{"n": 1.0, "big": 12345678901234567890}'::json AS q, '{"n": 1.0}'::jsonb AS r,
		ARRAY[[1, NULL], [3, 4]]::int[] AS s, ARRAY['a', NULL, 'b,c']::text[] AS t, ARRAY['{"a": 1}'::jsonb] AS u,
		ARRAY['2026-12-24'::date] AS v, ARRAY[1.5, 'NaN']::float8[] AS w, ARRAY['\x01'::bytea] AS x, '{}'::int[] AS y,
		NULL::int AS z, '1 day 2 hours'::interval AS aa, 'abc'::varchar AS a`
	for _, dbname := range []string{plain, altered} {
		pool := openPool(t, s, dbname)
		page, err := selectPage(t, pool, sql, nil, app.Bounds{Rows: 1, Bytes: unlimited})
		var want string
		if dbname == plain {
			want = `"n":"2026-12-24T23:28:45.5+00:00"`
		} else {
			want = `"n":"2026-12-24T20:28:45.5-03:00"`
		}
		want = `{"a":1,"b":2,"c":3,"d":4,"e":true,"f":1.5,"g":null,"h":null,"i":0.1,"ab":0.30000000000000004,"j":"1.10","k":"NaN","l":"2026-12-24",` +
			`"m":"2026-12-24T20:28:45.500501",` + want + `,"o":"infinity","p":"01ff","q":{"n":1.0,"big":12345678901234567890},"r":{"n":1.0},` +
			`"s":[[1,null],[3,4]],"t":["a",null,"b,c"],"u":[{"a":1}],"v":["2026-12-24"],"w":[1.5,null],"x":["01"],"y":[],` +
			`"z":null,"aa":"1 day 02:00:00","a_2":"abc"}`
		if err != nil || joined(page.Rows) != want {
			t.Errorf("%s:\n got %s, %v\nwant %s", dbname, joined(page.Rows), err, want)
		}
	}
}

// The cursor takes one statement, so a second one never runs, outside the read-only transaction or in it.
func TestSelectRefusesTwoStatements(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	for _, sql := range []string{"SELECT 1; COMMIT", "SELECT 1; SELECT 2", "SELECT 1; COMMIT; DROP SCHEMA public CASCADE"} {
		_, err := selectPage(t, pool, sql, nil, app.Bounds{Rows: 10, Bytes: unlimited})
		if err == nil || err.Error() != "SQL_ERROR: The database rejected the statement (SQLSTATE 42601)." {
			t.Errorf("%s: got %v", sql, err)
		}
	}
	wantValue(t, pool, app.SessionOptions{}, "SELECT count(*) FROM pg_namespace WHERE nspname = 'public'", int64(1))
}

func TestReadRunsWhatACursorCannot(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	read := func(sql string, b app.Bounds) (page app.Page, err error) {
		err = pool.WithSession(t.Context(), app.SessionOptions{ReadOnly: true, Timeout: 10 * time.Second}, func(ctx context.Context, s app.Session) error {
			page, err = s.Read(ctx, sql, b)
			return err
		})
		return page, err
	}
	page, err := read("SHOW standard_conforming_strings", app.Bounds{Bytes: unlimited})
	if err != nil || joined(page.Rows) != `{"standard_conforming_strings":"on"}` {
		t.Errorf("got %s, %v", joined(page.Rows), err)
	}
	page, err = read("EXPLAIN (FORMAT JSON) SELECT 1", app.Bounds{Bytes: unlimited})
	if err != nil || !strings.HasPrefix(joined(page.Rows), `{"QUERY PLAN":[{"Plan":`) {
		t.Errorf("got %s, %v", joined(page.Rows), err)
	}
	page, err = read("EXPLAIN SELECT * FROM generate_series(1, 10) a, generate_series(1, 10) b WHERE a = b", app.Bounds{Bytes: 200})
	if err != nil || len(page.Rows) == 0 || page.Limit != "max_result_bytes" {
		t.Errorf("got %s, %q, %v", joined(page.Rows), page.Limit, err)
	}
	if _, err := read("SHOW work_mem; COMMIT", app.Bounds{Bytes: unlimited}); err == nil || err.Error() != "SQL_ERROR: The database rejected the statement (SQLSTATE 42601)." {
		t.Errorf("got %v", err)
	}
}
