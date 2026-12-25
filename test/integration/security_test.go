//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func adminConn(t *testing.T, s *testServer, dbname string) *pgx.Conn {
	t.Helper()
	conn, err := s.admin(t.Context(), dbname)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func execute(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// newDatabase creates a database that lives as long as the test and runs setup in it.
func newDatabase(t *testing.T, s *testServer, setup string) string {
	t.Helper()
	name := "it_" + randomHex()[:8]
	execute(t, adminConn(t, s, "postgres"), "CREATE DATABASE "+name)
	t.Cleanup(func() {
		admin, err := s.admin(context.Background(), "postgres")
		if err == nil {
			_, err = admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
			_ = admin.Close(context.Background())
		}
		if err != nil {
			t.Error(err)
		}
	})
	execute(t, adminConn(t, s, name), setup)
	return name
}

func newConnector(t *testing.T, uri string, maxConns int32, logger *slog.Logger) *postgres.Connector {
	t.Helper()
	cfg, err := postgres.ParseURI(uri)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewConnector(cfg, postgres.PoolOptions{MaxConns: maxConns, Idle: time.Minute}, logger)
}

// newPools serves only the database of the URI.
func newPools(t *testing.T, s *testServer, dbname string) *app.Pools {
	t.Helper()
	connector := newConnector(t, s.mcpURI(dbname, "sslmode=disable"), 2, slog.New(slog.DiscardHandler))
	directory := app.NewDirectory(app.DirectoryConfig{Default: dbname}, nil, time.Now)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 1, Idle: time.Minute}, directory, connector, time.Now)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pools.Close(ctx)
	})
	return pools
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if fe, ok := err.(*fault.Error); !ok || fe.Code != code { //nolint:errorlint // a public error wraps nothing
		t.Errorf("got %v, want %s", err, code)
	}
}

// newExecutor runs SQL in the database of the URI in restricted mode, without guardrails.
func newExecutor(t *testing.T, s *testServer, dbname string) *app.Executor {
	t.Helper()
	return app.NewExecutor(newPools(t, s, dbname), app.ExecutorConfig{Restricted: true, MaxResultBytes: 1 << 20, MaxConcurrency: 4},
		sqlparse.Inspect, sqlparse.CheckScript, sqlparse.Paginator{}, sqlparse.Binder{}, postgres.Indexes{})
}

// executeOne runs sql in the default database and returns its result.
func executeOne(ctx context.Context, e *app.Executor, sql string) (app.Execution, error) {
	got, err := e.Execute(ctx, app.ExecuteRequest{SQL: sql})
	if err != nil {
		return app.Execution{}, err
	}
	return got[0].Data, got[0].Err
}

func wantRows(t *testing.T, e *app.Executor, sql, want string) {
	t.Helper()
	got, err := executeOne(t.Context(), e, sql)
	if err != nil || joined(got.Rows) != want {
		t.Errorf("%s = %s, %v, want %s", sql, joined(got.Rows), err, want)
	}
}

// probeLocks counts the locks of probe_run, in both forms of the key: (6413403, 5) and its bigint, 27545356141068293.
func probeLocks(t *testing.T, observer *pgx.Conn) (n int) {
	t.Helper()
	const locks = "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid = 6413403 AND objid = 5"
	if err := observer.QueryRow(t.Context(), locks).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// attack runs sql with no check, as the administrator, and fails unless it reaches the code that takes the lock.
// Then it expects the Executor to refuse the same text without running it.
func attack(t *testing.T, s *testServer, dbname string, e *app.Executor, sql string) {
	t.Helper()
	admin, observer := adminConn(t, s, dbname), adminConn(t, s, dbname)
	execute(t, admin, "BEGIN READ ONLY; SET LOCAL search_path = pg_catalog, public, pg_temp")
	execute(t, admin, sql)
	if probeLocks(t, observer) == 0 {
		t.Error("the query must reach the code when nothing checks it")
	}
	execute(t, admin, "ROLLBACK")
	execute(t, admin, "SELECT pg_advisory_unlock_all()")
	if probeLocks(t, observer) != 0 {
		t.Fatal("the lock of the direct run is still held")
	}

	// With the lock taken, code that runs waits until the deadline. Looking for the lock afterwards would miss
	// it, because the pool frees the locks of a session that ended.
	execute(t, observer, "SELECT pg_advisory_lock(6413403, 5), pg_advisory_lock(27545356141068293)")
	defer execute(t, observer, "SELECT pg_advisory_unlock_all()")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result, err := executeOne(ctx, e, sql)
	wantCode(t, err, "SQL_VALIDATION_FAILED")
	if result.Rows != nil || ctx.Err() != nil {
		t.Error("the refused query ran")
	}
}

// probeObjects are objects in public whose code takes an advisory lock, so that a test can see that it ran.
const probeObjects = `
CREATE EXTENSION citext;
CREATE EXTENSION hypopg;
CREATE EXTENSION pg_trgm;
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
CREATE TABLE public.td (id integer, d public.probe_domain);
INSERT INTO public.td VALUES (1);
SELECT pg_advisory_unlock_all();
GRANT SELECT ON public.probe, public.td TO ` + mcpRole

func TestExecutorNeverRunsUntrustedCode(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, probeObjects)
	executor := newExecutor(t, s, dbname)
	for _, sql := range []string{
		"SELECT * FROM ts_stat('SELECT to_tsvector(pg_advisory_lock(6413403, 5)::text)')",
		"SELECT ts_rewrite('a'::tsquery, 'SELECT ''a''::tsquery, ''b''::tsquery FROM (SELECT pg_advisory_lock(6413403, 5)) x')",
		"SELECT hypopg_create_index('CREATE INDEX ON probe (id) WHERE probe_run(1)')",
		"SELECT hypopg_create_index('CREATE INDEX ON probe (id) WHERE (ROW(1)).probe_run')",
		"SELECT x.probe_run FROM public.probe x",
		"SELECT (x).probe_run FROM public.probe x",
		"SELECT x.probe_rows FROM public.probe x",
		"SELECT (x.status).probe_text FROM public.probe x",
		"SELECT ('a'::varchar).probe_text",
		"SELECT x.probe_text FROM unnest(ARRAY['a'::text]) x",
		"SELECT unnest.probe_text FROM unnest(ARRAY['a'::text])",
		"SELECT (27545356141068293::int8).pg_advisory_lock",
		"SELECT x.pg_advisory_lock FROM unnest(ARRAY[27545356141068293::int8]) AS x",
		"SELECT x.pg_advisory_lock FROM CAST(27545356141068293 AS int8) AS x",
		"SELECT 'x'::public.probe_domain",
		"SELECT 'x'::probe_domain",
		"SELECT CAST('x' AS probe_domain)",
		"SELECT '{x}'::probe_domain[]",
		"SELECT ('x'::text).probe_domain",
		"SELECT x.probe_domain FROM unnest(ARRAY['a'::text]) x",
		"SELECT x.probe_row_domain FROM probe x",
		"SELECT ('{x}'::text)._probe_domain",
		"SELECT ('{(x)}'::text)._probe_wrapper",
		"SELECT ('[a,b]'::text).probe_range",
		"SELECT area('x')",
		"SELECT 'a'::varchar = 'b'::varchar",
		"SELECT name BETWEEN 'a'::varchar AND 'b'::varchar FROM probe",
		"SELECT name BETWEEN SYMMETRIC 'a'::varchar AND 'b'::varchar FROM probe",
		"SELECT name = ANY (SELECT name FROM probe) FROM probe",
		"SELECT name =# ANY (SELECT name FROM probe) FROM probe",
		"SELECT name IN (SELECT name FROM probe) FROM probe",
		"SELECT CASE name WHEN 'z'::varchar THEN 1 END FROM probe",
		"SELECT 1 FROM probe a JOIN probe b USING (name)",
		"SELECT 1 FROM probe a NATURAL JOIN probe b",
		"SELECT 6413403 <<<# 5",
		"SELECT json_populate_record(t, '{\"d\":\"x\"}') FROM td t",
	} {
		t.Run(sql, func(t *testing.T) { attack(t, s, dbname, executor, sql) })
	}
	t.Run("pg_input", func(t *testing.T) {
		var version int
		if err := adminConn(t, s, dbname).QueryRow(t.Context(), "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
			t.Fatal(err)
		}
		if version < 160000 {
			t.Skip("these functions are new in PostgreSQL 16")
		}
		attack(t, s, dbname, executor, "SELECT pg_input_is_valid('x', 'public.probe_domain')")
		attack(t, s, dbname, executor, "SELECT * FROM pg_input_error_info('x', 'public.probe_domain')")
	})
	t.Run("row function reached by a cast", func(t *testing.T) {
		execute(t, adminConn(t, s, dbname), `
			CREATE FUNCTION public.probe_cast(public.probe) RETURNS text LANGUAGE sql AS 'SELECT ''x''::text';
			CREATE CAST (public.probe AS text) WITH FUNCTION public.probe_cast(public.probe) AS IMPLICIT`)
		attack(t, s, dbname, executor, "SELECT x.probe_text FROM probe x")
	})
}

func TestExecutorRunsOrdinaryQueries(t *testing.T) {
	s := startPostgres(t)
	e := newExecutor(t, s, newDatabase(t, s, probeObjects))
	// public.status(text) and the domain public.name cannot take a row; the public < belongs to citext, an allowed extension
	wantRows(t, e, "SELECT p.status, p.name, p.id < 2 AS small FROM probe p, unnest(ARRAY[1]) AS n", `{"status":"ok","name":"a","small":true}`)
	wantRows(t, e, "SELECT (p).id, e.key, (e).value FROM probe p, jsonb_each('{\"a\": 1}') AS e", `{"id":1,"key":"a","value":1}`)
	wantRows(t, e, "SELECT s.stddev, s.sha256, s.system FROM (SELECT 1 AS stddev, 2 AS sha256, 3 AS system) s", `{"stddev":1,"sha256":2,"system":3}`)
	// an enum or a table may share the name of an allowed function
	wantRows(t, e, "SELECT rank() OVER (ORDER BY p.id), version() IS NOT NULL FROM probe p", `{"rank":1,"?column?":true}`)
	wantRows(t, e, "SELECT hypopg_create_index('CREATE INDEX ON probe (lower(name), id) WHERE id > 0') IS NOT NULL", `{"?column?":true}`)
	wantRows(t, e, "SELECT similarity('same', 'same')", `{"similarity":1}`)
	wantRows(t, e, "SELECT id FROM public.probe", `{"id":1}`)
	wantRows(t, e, "SELECT id::pg_catalog.text FROM probe", `{"id":"1"}`)
	wantRows(t, e, "SELECT 'a'::varchar OPERATOR(pg_catalog.=) 'b'::varchar", `{"?column?":false}`)
	wantRows(t, e, "SHOW standard_conforming_strings", `{"standard_conforming_strings":"on"}`)
}

func TestExecutorTrustsTheOperatorsOfAnAllowedExtension(t *testing.T) {
	s := startPostgres(t)
	e := newExecutor(t, s, newDatabase(t, s, "CREATE EXTENSION citext"))
	wantRows(t, e, "SELECT x BETWEEN 1 AND 2 FROM (SELECT 1 AS x) t", `{"?column?":true}`) // citext has <, <=, > and >= in public
}

func TestExecutorDoesNotTrustShadowedFunctions(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, probeObjects+`;
		CREATE FUNCTION public.lower(character varying) RETURNS text LANGUAGE sql AS $$ SELECT public.probe_run(1)::text $$`)
	e := newExecutor(t, s, dbname)
	// PostgreSQL prefers the exact public overload despite pg_catalog coming first.
	attack(t, s, dbname, e, "SELECT lower('X'::varchar)")
	wantRows(t, e, "SELECT pg_catalog.lower('X'::varchar)", `{"lower":"x"}`)
}

// An allowed extension also has functions that are not in the list, and x.name may call them. No name is
// written as a function here, and a NULL list would make PostgreSQL answer that nothing is wrong.
func TestExecutorRefusesUnlistedExtensionFunctionsReachedAsFields(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "CREATE EXTENSION pg_trgm")
	admin := adminConn(t, s, dbname)
	const sql = "SELECT (0.7::real).set_limit"
	execute(t, admin, sql)
	var limit float32
	if err := admin.QueryRow(t.Context(), "SELECT show_limit()").Scan(&limit); err != nil || limit != 0.7 {
		t.Fatalf("the query must reach the function when nothing checks it: %v, %v", limit, err)
	}
	_, err := executeOne(t.Context(), newExecutor(t, s, dbname), sql)
	wantCode(t, err, "SQL_VALIDATION_FAILED")
}

func TestExecutorErrorsAreFixedTexts(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	e := newExecutor(t, s, dbname)
	for sql, state := range map[string]string{"SELECT s3cret FROM s3cret": "42P01", "SELECT $1": "08P01"} {
		_, err := executeOne(t.Context(), e, sql)
		want := fault.New("SQL_ERROR", "The database rejected the statement (SQLSTATE "+state+").", false)
		want.SQLState = state
		if !reflect.DeepEqual(err, error(want)) || errors.Unwrap(err) != nil || fmt.Sprintf("%+v", err) != want.Error() {
			t.Errorf("%s: got %#v", sql, err)
		}
	}
	// deeper than encoding/json accepts
	_, err := run(t.Context(), openPool(t, s, dbname), app.SessionOptions{ReadOnly: true}, "SELECT (repeat('[', 10001) || repeat(']', 10001))::json")
	if want := fault.New("SQL_ERROR", "The result has a value that cannot be read.", false); !reflect.DeepEqual(err, error(want)) {
		t.Errorf("got %#v", err)
	}
}

func TestQueryKeepsTheDigitsOfJSONNumbers(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	const long = "12345678901234567890"
	wantValues := func(sql string, want ...any) {
		t.Helper()
		got, err := run(t.Context(), pool, app.SessionOptions{ReadOnly: true}, sql)
		if err != nil || len(got.Rows) != 1 || !reflect.DeepEqual(got.Rows[0], want) {
			t.Errorf("%s = %#v, %v, want %#v", sql, got.Rows, err, want)
		}
	}
	for _, name := range []string{"json", "jsonb"} {
		wantValues(fmt.Sprintf(`SELECT '%s'::%s, '{"a": [%s, "x", null]}'::%s, NULL::%s`, long, name, long, name, name),
			json.Number(long), map[string]any{"a": []any{json.Number(long), "x", nil}}, nil)
		wantValues(fmt.Sprintf("SELECT ARRAY['%s'::%s, NULL]", long, name), []any{json.Number(long), nil})
	}
	wantValues("SELECT '1e400'::json", json.Number("1e400"))
	wantValues("SELECT '1e400'::jsonb", json.Number("1"+strings.Repeat("0", 400)))
}

// Review Focus 1 of stage 6: the index analysis runs nothing but EXPLAIN, and the table is still there.
func TestIndexAnalysisRunsOnlyExplain(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; "+withHypoPG+"; "+hostileSetup()+
		`; CREATE FUNCTION public.f(integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT $1';
CREATE TABLE hostile AS SELECT i AS "x); DROP TABLE t; --" FROM generate_series(1, 20000) i;
GRANT SELECT ON hostile TO `+mcpRole+"; ANALYZE hostile")
	restricted := explainer(t, s, db, true)
	queries := []string{
		"SELECT * FROM t WHERE a = 1; DROP TABLE t",
		"SELECT * FROM t WHERE a = 1 FOR UPDATE",
		"SELECT * FROM t WHERE public.f(a) = 1",
		`SELECT * FROM hostile WHERE "x); DROP TABLE t; --" = 1`,
	}
	a, err := analyzeQueries(t, restricted, 10000, queries...)
	want := []app.Skipped{
		{Query: queries[0], Reason: "The query has more than one statement."},
		{Query: queries[1], Reason: "The SQL statement is not allowed."},
		{Query: queries[2], Reason: "The SQL statement is not allowed."},
	}
	if err != nil || !reflect.DeepEqual(a.Skipped, want) || len(a.Recommendations) != 1 ||
		a.Recommendations[0].Definition != `CREATE INDEX ON hostile USING btree ("x); DROP TABLE t; --")` {
		t.Errorf("%+v, %v", a, err)
	}
	// A sampled value of pg_stats stays inside its literal.
	for i := range hostileValues {
		for _, e := range []*app.Executor{restricted, explainer(t, s, db, false)} {
			sql := "SELECT * FROM h" + string(rune('0'+i)) + " WHERE name = $1"
			if a, err := analyzeQueries(t, e, 10000, sql); err != nil || len(a.Skipped) != 0 {
				t.Errorf("%s: %+v, %v", sql, a.Skipped, err)
			}
		}
	}
	// With two databases, the restricted policy applies in the unrestricted mode too.
	session := startServer(t, discoverAll(s), "--access-mode=unrestricted").connect(t)
	raw, got := indexesOf(t, session, &mcp.CallToolParams{Name: "analyze_query_indexes", Arguments: map[string]any{
		"queries": []string{queries[2], "SELECT * FROM t WHERE a = 1"}, "databases": []string{db, "app_development"},
	}})
	if len(got) != 2 || !got[0].OK || len(got[0].Data.SkippedQueries) != 1 || got[0].Data.SkippedQueries[0].Reason != "The SQL statement is not allowed." {
		t.Errorf("%.900s", raw)
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM t"); n != 20000 {
		t.Errorf("t has %d rows", n)
	}
}

// Review Focus 2 of stage 6: after a failed EXPLAIN, an index too wide, a cancellation or a deadline, the next
// session on the same connection sees no hypothetical index.
func TestIndexAnalysisLeavesNoHypotheticalIndex(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; "+withHypoPG+`;
CREATE TABLE wide (id int, p bytea);
ALTER TABLE wide ALTER COLUMN p SET STORAGE PLAIN;
INSERT INTO wide SELECT i, decode(repeat(lpad(to_hex(i), 4, '0'), 1600), 'hex') FROM generate_series(1, 50) i;
GRANT SELECT ON wide TO `+mcpRole+"; ANALYZE wide")
	// One connection, so that every session and script uses the backend that held the indexes.
	connector := newConnector(t, s.mcpURI(db, "sslmode=disable"), 1, slog.New(slog.DiscardHandler))
	pools := app.NewPools(app.PoolsConfig{MaxPools: 1, Idle: time.Minute}, app.NewDirectory(app.DirectoryConfig{Default: db}, nil, time.Now), connector, time.Now)
	t.Cleanup(func() { pools.Close(context.Background()) })
	e := app.NewExecutor(pools, app.ExecutorConfig{MaxResultBytes: 1 << 20, MaxConcurrency: 4},
		sqlparse.Inspect, sqlparse.CheckScript, sqlparse.Paginator{}, sqlparse.Binder{}, postgres.Indexes{})
	left := func(scenario string) {
		t.Helper()
		got, err := e.Execute(t.Context(), app.ExecuteRequest{SQL: "SELECT count(*) AS n FROM hypopg_list_indexes"})
		if err != nil || got[0].Err != nil || joined(got[0].Data.Rows) != `{"n":0}` {
			t.Errorf("%s: %+v, %v", scenario, got, err)
		}
	}
	good := "SELECT * FROM t WHERE a = 7"
	if _, err := analyzeQueries(t, e, 10000, "SELECT * FROM missing WHERE a = 1", good); err != nil {
		t.Fatal(err)
	}
	left("failed EXPLAIN")
	if a, err := analyzeQueries(t, e, 10000, `SELECT id FROM wide WHERE p = '\x00'`, good); err != nil || hasRecommendation(a, "wide", "p") {
		t.Fatalf("%v, %v", recommended(a), err)
	}
	left("index too wide")
	for _, scenario := range []string{"cancellation", "deadline"} {
		ctx, cancel := context.WithCancel(t.Context())
		if scenario == "deadline" {
			ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
		}
		// The search has created and removed indexes by its first round; it ends there, between two EXPLAIN.
		stop := func(_, _ float64, message string) {
			if strings.HasPrefix(message, "Round 1") {
				if scenario == "cancellation" {
					cancel()
				}
				<-ctx.Done()
			}
		}
		_, err := e.Indexes(ctx, app.IndexRequest{Queries: []string{good}, Progress: stop}, func(app.IndexAnalysis) int { return 0 })
		cancel()
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v", scenario, err)
		}
		left(scenario)
	}
}
