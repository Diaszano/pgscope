//go:build integration

package integration

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// execution is the data of execute_sql in one database.
type execution struct {
	Rows         []json.RawMessage `json:"rows"`
	ReturnedRows int               `json:"returned_rows"`
	Truncated    bool              `json:"truncated"`
	LimitReached *string           `json:"limit_reached"`
	Command      string            `json:"command"`
}

func executions(t *testing.T, a answer) []execution {
	t.Helper()
	out := make([]execution, len(a.Results))
	for i, r := range a.Results {
		if r.OK {
			if err := json.Unmarshal(r.Data, &out[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out
}

func (x execution) rows() string { return joined(x.Rows) }

// wantRefused expects the whole call to fail with code, without an envelope.
func wantRefused(t *testing.T, session *mcp.ClientSession, args map[string]any, code string) {
	t.Helper()
	start := time.Now()
	result := callTool(t, session, readyLimit, "execute_sql", args)
	if raw := structured(t, result); !result.IsError || !strings.HasPrefix(raw, `{"error":{"code":"`+code+`"`) {
		t.Errorf("%v: %s", args, raw)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("%v took %v", args, took)
	}
}

func countRows(t *testing.T, s *testServer, dbname, sql string) (n int) {
	t.Helper()
	if err := adminConn(t, s, dbname).QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestExecuteSQLRunsScriptsInUnrestrictedMode(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, scriptSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	for _, c := range []struct {
		sql, rows, command string
	}{
		{"UPDATE t SET name = upper(name)", "", "UPDATE 3"},
		{"INSERT INTO t VALUES (4, 'd'); SELECT count(*) AS n FROM t", `{"n":4}`, ""},
		{"VACUUM t", "", "VACUUM"},
		{"BEGIN; DELETE FROM t WHERE id = 4", "", "DELETE 1"}, // committed by pgscope
	} {
		a := call(t, session, readyLimit, "execute_sql", map[string]any{"sql": c.sql})
		assertSummary(t, a, db+"=ok")
		if x := executions(t, a)[0]; x.rows() != c.rows || x.Command != c.command || x.Truncated || x.LimitReached != nil {
			t.Errorf("%s: %+v", c.sql, x)
		}
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM t WHERE name IN ('A', 'B', 'C')"); n != 3 {
		t.Errorf("%d rows were updated", n)
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM t"); n != 3 {
		t.Errorf("the table has %d rows", n)
	}
	a := call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "BEGIN; INSERT INTO t VALUES (5, 'e'); SELECT 1 / 0"})
	if assertSummary(t, a, db+"=SQL_ERROR"); !a.IsError {
		t.Error("isError is false")
	}
	for _, sql := range []string{"COPY t FROM STDIN", "COPY t TO STDOUT", "SELECT 1; COPY (SELECT 1) TO STDOUT"} {
		wantRefused(t, session, map[string]any{"sql": sql}, "SQL_VALIDATION_FAILED")
	}
	wantRefused(t, session, map[string]any{"sql": "SELECT 1", "max_rows": 1}, "INVALID_QUERY_OPTIONS")
	if n := countRows(t, s, db, "SELECT count(*) FROM t"); n != 3 {
		t.Errorf("the table has %d rows", n)
	}
}

func TestExecuteSQLCutsALargeScriptResult(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, "")
	p := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_QUERY_MAX_RESULT_BYTES=100000"})
	a := call(t, p.connect(t), readyLimit, "execute_sql", map[string]any{"sql": "SELECT repeat('x', 1000) AS v FROM generate_series(1, 1000)"})
	x := executions(t, a)[0]
	if x.ReturnedRows == 0 || x.ReturnedRows != len(x.Rows) || !x.Truncated || x.LimitReached == nil || *x.LimitReached != "max_result_bytes" {
		t.Errorf("%d rows, %v, %v", x.ReturnedRows, x.Truncated, x.LimitReached)
	}
}

// A script that ran is a success even when its rows do not fit: a failure would make the client run it again.
func TestExecuteSQLReportsACommittedScriptWhoseRowsDoNotFit(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, scriptSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_QUERY_MAX_RESULT_BYTES=3000"}).connect(t)
	for sql, command := range map[string]string{
		"UPDATE t SET name = 'z'; SELECT repeat('x', 5000) AS v":     "SELECT 1",
		"INSERT INTO t VALUES (4, repeat('x', 5000)) RETURNING name": "INSERT 0 1",
	} {
		a := call(t, session, readyLimit, "execute_sql", map[string]any{"sql": sql})
		assertSummary(t, a, db+"=ok")
		if x := executions(t, a)[0]; len(x.Rows) != 0 || !x.Truncated || *x.LimitReached != "max_result_bytes" || x.Command != command {
			t.Errorf("%s: %+v", sql, x)
		}
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM t WHERE name = 'z' OR id = 4"); n != 4 {
		t.Errorf("%d rows were written", n)
	}
}

func TestExecuteSQLOnSeveralDatabases(t *testing.T) {
	s := startPostgres(t)
	first, second := newDatabase(t, s, scriptSetup), newDatabase(t, s, "")
	admin := adminConn(t, s, "postgres")
	onBothTransports(t, discoverAll(s), func(t *testing.T, _ *process, session *mcp.ClientSession) {
		a := call(t, session, readyLimit, "execute_sql", map[string]any{
			"sql":       "SELECT current_database() AS db, g FROM generate_series(1, 3) g",
			"databases": []string{second, first}, "max_rows": 2,
		})
		assertSummary(t, a, second+"=ok", first+"=ok")
		for i, name := range []string{second, first} {
			x := executions(t, a)[i]
			if want := `{"db":"` + name + `","g":1},{"db":"` + name + `","g":2}`; x.rows() != want || !x.Truncated || *x.LimitReached != "max_rows" {
				t.Errorf("%s: %+v", name, x)
			}
		}
		down := newDatabase(t, s, "")
		callTool(t, session, readyLimit, "list_databases", map[string]any{"refresh": true})
		execute(t, admin, "ALTER DATABASE "+down+" ALLOW_CONNECTIONS false")
		a = call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "SELECT 1 AS one", "databases": []string{down, first}})
		if assertSummary(t, a, down+"=DATABASE_UNAVAILABLE", first+"=ok"); a.IsError || executions(t, a)[1].rows() != `{"one":1}` {
			t.Errorf("answer %+v", a)
		}
	})
}

// escapes try to write, lock or run code outside the policy from a path that only reads.
var escapes = []string{
	"SELECT 1; COMMIT",
	"SELECT 1; COMMIT; DELETE FROM t",
	"COMMIT; DELETE FROM t",
	"WITH removed AS (DELETE FROM t RETURNING *) SELECT * FROM removed",
	"SELECT * INTO copied FROM t",
	"SELECT * FROM t FOR UPDATE",
	"DELETE FROM t",
}

func TestExecuteSQLLimitedPathsRefuseEscapes(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, scriptSetup+"; CREATE FUNCTION public.wipe() RETURNS int LANGUAGE sql AS 'DELETE FROM public.t RETURNING 1'")
	uri := s.mcpURI(db, "sslmode=disable")
	for _, c := range []struct {
		name      string
		env       []string
		args      []string
		databases []string
	}{
		{"several databases", discoveryEnv(uri), []string{"--access-mode=unrestricted"}, []string{db, "analytics"}},
		{"guardrails", []string{"DATABASE_URI=" + uri, "DATABASE_QUERY_GUARDRAILS_ENABLED=true"}, nil, nil},
		{"guardrails, restricted", []string{"DATABASE_URI=" + uri, "DATABASE_QUERY_GUARDRAILS_ENABLED=true"}, []string{"--access-mode=restricted"}, nil},
		{"restricted", []string{"DATABASE_URI=" + uri}, []string{"--access-mode=restricted"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			session := startServer(t, c.env, c.args...).connect(t)
			sqls := escapes
			if c.name != "guardrails" { // the only path that runs functions outside the lists
				sqls = append(sqls, "SELECT public.wipe()")
			}
			for _, sql := range sqls {
				args := map[string]any{"sql": sql}
				if c.databases != nil {
					args["databases"] = c.databases
				}
				wantRefused(t, session, args, "SQL_VALIDATION_FAILED")
			}
			if n := countRows(t, s, db, "SELECT count(*) FROM t"); n != 3 {
				t.Fatalf("the table has %d rows", n)
			}
		})
	}
}

func TestExecuteSQLWithGuardrails(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, "CREATE FUNCTION public.answer() RETURNS int LANGUAGE sql AS 'SELECT 42'")
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_QUERY_GUARDRAILS_ENABLED=true"}).connect(t)
	// In the select list, not in FROM, where PostgreSQL would build the whole set before the first row.
	start := time.Now()
	a := call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "SELECT generate_series(1, 1000000000) AS n", "max_rows": 3})
	if x := executions(t, a)[0]; x.rows() != `{"n":1},{"n":2},{"n":3}` || !x.Truncated || *x.LimitReached != "max_rows" || time.Since(start) > 5*time.Second {
		t.Errorf("%+v in %v", x, time.Since(start))
	}
	a = call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "SELECT public.answer() AS a"})
	if x := executions(t, a)[0]; x.rows() != `{"a":42}` {
		t.Errorf("%+v", a)
	}
	a = call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "SELECT pg_sleep(5)", "timeout_seconds": 1})
	assertSummary(t, a, db+"=QUERY_TIMEOUT")
	wantRefused(t, session, map[string]any{"sql": "SELECT 1", "max_rows": 1_000_000}, "LIMIT_EXCEEDED")
	wantRefused(t, session, map[string]any{"sql": "SELECT 1", "timeout_seconds": 0}, "INVALID_QUERY_OPTIONS")
}

func TestExecuteSQLInRestrictedMode(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, "")
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}, "--access-mode=restricted").connect(t)
	a := call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "SELECT g FROM generate_series(1, 300) g"})
	if x := executions(t, a)[0]; x.ReturnedRows != 300 || x.Truncated {
		t.Errorf("%d rows, %v", x.ReturnedRows, x.Truncated)
	}
	a = call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "EXPLAIN (FORMAT JSON) SELECT 1"})
	if x := executions(t, a)[0]; !strings.HasPrefix(x.rows(), `{"QUERY PLAN":[{"Plan":`) {
		t.Errorf("%s", x.rows())
	}
	wantRefused(t, session, map[string]any{"sql": "SELECT 1", "timeout_seconds": 5}, "INVALID_QUERY_OPTIONS")
}
