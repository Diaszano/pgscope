//go:build integration

package integration

import (
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/app"
)

// explainer explains in the database of the URI, in restricted mode or not.
func explainer(t *testing.T, s *testServer, db string, restricted bool) *app.Executor {
	t.Helper()
	return app.NewExecutor(newPools(t, s, db), app.ExecutorConfig{Restricted: restricted, MaxResultBytes: 1 << 20, MaxConcurrency: 4},
		sqlparse.Inspect, sqlparse.CheckScript, sqlparse.Paginator{}, sqlparse.Binder{}, postgres.Indexes{})
}

// explainOne explains r in its one database and returns the plan as text.
func explainOne(t *testing.T, e *app.Executor, r app.ExplainRequest) (string, error) {
	t.Helper()
	got, err := e.Explain(t.Context(), r)
	if err != nil {
		return "", err
	}
	if len(got) != 1 {
		t.Fatalf("%d outcomes", len(got))
	}
	return got[0].Data.Text, got[0].Err
}

// hostileValues become the most common value of the name column of h0, h1, ... in that order.
var hostileValues = []string{`x'; DROP TABLE t; --`, `a\'; DROP TABLE t; --`, `$1`, `*/ DROP TABLE t; /*`}

func hostileSetup() string {
	var b strings.Builder
	for i, v := range hostileValues {
		name := "h" + string(rune('0'+i))
		b.WriteString("CREATE TABLE " + name + " (name text); INSERT INTO " + name + " SELECT '" + strings.ReplaceAll(v, "'", "''") +
			"' FROM generate_series(1, 50); INSERT INTO " + name + " VALUES ('other'); ANALYZE " + name + "; GRANT SELECT ON " + name + " TO " + mcpRole + "; ")
	}
	return b.String()
}

func TestExplainAStatementOfPgStatStatements(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; CREATE EXTENSION pg_stat_statements")
	admin := adminConn(t, s, db)
	execute(t, admin, "SELECT * FROM t WHERE a = 7 AND created > now() - interval '1 day' LIMIT 10")
	var query string
	if err := admin.QueryRow(t.Context(), "SELECT query FROM pg_stat_statements WHERE query LIKE '%interval%' AND query NOT LIKE '%pg_stat_statements%'").Scan(&query); err != nil {
		t.Fatal(err)
	}
	if want := "SELECT * FROM t WHERE a = $1 AND created > now() - interval $2 LIMIT $3"; query != want {
		t.Fatalf("pg_stat_statements has %q", query)
	}
	for _, restricted := range []bool{true, false} {
		text, err := explainOne(t, explainer(t, s, db, restricted), app.ExplainRequest{SQL: query})
		if err != nil || !strings.Contains(text, "→ Limit") || !strings.Contains(text, "on t") {
			t.Errorf("restricted %v: %q, %v", restricted, text, err)
		}
	}
	// analyze replaces every parameter, on every version.
	text, err := explainOne(t, explainer(t, s, db, false), app.ExplainRequest{SQL: query, Analyze: true})
	if err != nil || !strings.Contains(text, "Execution Time:") || !strings.Contains(text, "[Actual: ") {
		t.Errorf("analyze: %q, %v", text, err)
	}
}

func TestExplainWithAHypotheticalIndex(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; "+withHypoPG)
	for _, restricted := range []bool{true, false} {
		e := explainer(t, s, db, restricted)
		got, err := e.Explain(t.Context(), app.ExplainRequest{SQL: "SELECT * FROM t WHERE a = $1", Indexes: []app.HypotheticalIndex{{Table: "t", Columns: []string{"a"}}}})
		if err != nil || got[0].Err != nil || !strings.Contains(string(got[0].Data.Plan), "btree_t_a") || strings.Contains(got[0].Data.Text, "Seq Scan") {
			t.Errorf("restricted %v: %+v, %v", restricted, got, err)
		}
		if text, err := explainOne(t, e, app.ExplainRequest{SQL: "SELECT * FROM t WHERE a = 7"}); err != nil || !strings.Contains(text, "→ Seq Scan") {
			t.Errorf("restricted %v: the index stayed: %q, %v", restricted, text, err)
		}
	}
}

func TestExplainWithoutHypoPG(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup)
	_, err := explainOne(t, explainer(t, s, db, true), app.ExplainRequest{SQL: "SELECT 1 FROM t", Indexes: []app.HypotheticalIndex{{Table: "t", Columns: []string{"a"}}}})
	wantCode(t, err, "EXTENSION_NOT_INSTALLED")
}

func TestExplainInTwoDatabases(t *testing.T) {
	s := startPostgres(t)
	session := startServer(t, discoverAll(s), "--access-mode=unrestricted").connect(t)
	a := call(t, session, readyLimit, "explain_query", map[string]any{"sql": "SELECT 1", "databases": []string{"app_development", "analytics"}})
	assertSummary(t, a, "app_development=ok", "analytics=ok")
	for _, args := range []map[string]any{
		{"sql": "SELECT 1", "databases": []string{"app_development", "analytics"}, "analyze": true},
		{"sql": "SELECT 1", "analyze": true, "hypothetical_indexes": []map[string]any{{"table": "t", "columns": []string{"a"}}}},
	} {
		if res := callTool(t, session, readyLimit, "explain_query", args); !strings.HasPrefix(structured(t, res), `{"error":{"code":"INVALID_ARGUMENT"`) {
			t.Errorf("%v: %s", args, structured(t, res))
		}
	}
}

// Review Focus 1: no way out of read-only through explain_query, and the table is still there.
func TestExplainCannotEscapeTheRestrictedMode(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, hypopgSetup+"; "+withHypoPG+"; "+hostileSetup())
	e := explainer(t, s, db, true)
	index := func(table string, columns ...string) []app.HypotheticalIndex {
		return []app.HypotheticalIndex{{Table: table, Columns: columns}}
	}
	execute(t, adminConn(t, s, db), "CREATE FUNCTION public.f(integer) RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT $1'")
	for _, c := range []struct {
		r    app.ExplainRequest
		code string
	}{
		{app.ExplainRequest{SQL: "DELETE FROM t", Analyze: true}, "SQL_VALIDATION_FAILED"},
		{app.ExplainRequest{SQL: "SELECT 1; DROP TABLE t"}, "SQL_VALIDATION_FAILED"},
		{app.ExplainRequest{SQL: "SELECT 1 FROM t; DELETE FROM t"}, "SQL_VALIDATION_FAILED"},
		{app.ExplainRequest{SQL: "DELETE FROM t"}, "SQL_VALIDATION_FAILED"},
		{app.ExplainRequest{SQL: "SELECT 1", Indexes: index("t", `"); DROP TABLE t; --`)}, "INVALID_ARGUMENT"},
		{app.ExplainRequest{SQL: "SELECT 1", Indexes: index("t", "a); DROP TABLE t; --")}, "INVALID_ARGUMENT"},
		{app.ExplainRequest{SQL: "SELECT 1", Indexes: index("t", "a); CREATE INDEX ON t (name")}, "INVALID_ARGUMENT"},
		{app.ExplainRequest{SQL: "SELECT 1", Indexes: index("t", "public.f(a)")}, "SQL_VALIDATION_FAILED"},
		{app.ExplainRequest{SQL: "SELECT 1", Indexes: index("t", "f(a)")}, "SQL_VALIDATION_FAILED"}, // f is found in public
	} {
		got, err := e.Explain(t.Context(), c.r)
		if err == nil && len(got) == 1 {
			err = got[0].Err
		}
		wantCode(t, err, c.code)
	}
	// A sampled value stays inside its literal, whether the server describes the parameter or not.
	for i := range hostileValues {
		sql := "SELECT * FROM h" + string(rune('0'+i)) + " WHERE name = $1"
		if _, err := explainOne(t, e, app.ExplainRequest{SQL: sql}); err != nil {
			t.Errorf("%s: %v", sql, err)
		}
		text, err := explainOne(t, explainer(t, s, db, false), app.ExplainRequest{SQL: sql, Analyze: true})
		if quoted := "'" + strings.ReplaceAll(hostileValues[i], "'", "''") + "'::text"; err != nil || !strings.Contains(text, quoted) {
			t.Errorf("%s: %q, %v", sql, text, err)
		}
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM t"); n != 20000 {
		t.Errorf("t has %d rows", n)
	}
}
