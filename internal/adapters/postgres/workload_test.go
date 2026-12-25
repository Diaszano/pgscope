package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// statsSession answers the schema of the extension, or no row when it is empty, whether the library is
// preloaded, and records the Select.
type statsSession struct {
	app.Session
	schema   string
	unloaded bool
	sql      string
	args     []any
	bounds   app.Bounds
}

func (s *statsSession) Query(_ context.Context, sql string, args ...any) (app.Result, error) {
	if sql == preloadedSQL {
		if s.unloaded {
			return app.Result{Columns: []string{"?column?"}}, nil
		}
		return app.Result{Columns: []string{"?column?"}, Rows: [][]any{{int32(1)}}}, nil
	}
	if len(args) != 1 || args[0] != "pg_stat_statements" {
		panic("unexpected extension")
	}
	if s.schema == "" {
		return app.Result{Columns: []string{"nspname"}}, nil
	}
	return app.Result{Columns: []string{"nspname"}, Rows: [][]any{{s.schema}}}, nil
}

func (s *statsSession) Select(_ context.Context, sql string, args []any, b app.Bounds) (app.Page, error) {
	s.sql, s.args, s.bounds = sql, args, b
	return app.Page{Columns: []string{"query"}}, nil
}

const dbidFilter = "WHERE dbid = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())"

func TestTopQueriesByTime(t *testing.T) {
	for sortBy, column := range map[string]string{"total_time": "total_exec_time", "mean_time": "mean_exec_time"} {
		s := &statsSession{schema: `my "stats"`}
		b := app.Bounds{Bytes: 77}
		if _, err := (Workload{}).TopQueries(t.Context(), s, sortBy, 5, b); err != nil {
			t.Fatal(err)
		}
		// The filter by database comes before the ordering and the limit.
		order := []string{`FROM "my ""stats""".pg_stat_statements`, dbidFilter, "ORDER BY " + column + " DESC", "LIMIT $1"}
		if !inOrder(s.sql, order...) || len(s.args) != 1 || s.args[0] != 5 || s.bounds != b {
			t.Errorf("%s: %s %v %v", sortBy, s.sql, s.args, s.bounds)
		}
	}
}

func TestTopQueriesByResources(t *testing.T) {
	s := &statsSession{schema: "public"}
	if _, err := (Workload{}).TopQueries(t.Context(), s, "resources", 5, app.Bounds{Bytes: 77}); err != nil {
		t.Fatal(err)
	}
	// The filter by database comes before the sums of the fractions; the limit does not apply.
	if !inOrder(s.sql, `FROM "public".pg_stat_statements`, dbidFilter, "SELECT query, calls, rows, total_exec_time,", "> 0.05", "ORDER BY total_exec_time DESC") ||
		strings.Contains(s.sql, "LIMIT") || len(s.args) != 0 {
		t.Errorf("%s %v", s.sql, s.args)
	}
}

// Created but not preloaded, the view would fail with an error that looks like an outage.
func TestTopQueriesWithoutTheExtensionOrItsLibrary(t *testing.T) {
	for _, s := range []*statsSession{{}, {schema: "public", unloaded: true}} {
		_, err := (Workload{}).TopQueries(t.Context(), s, "resources", 5, app.Bounds{Bytes: 77})
		fe, ok := err.(*fault.Error) //nolint:errorlint // public errors wrap nothing
		if !ok || fe.Code != "EXTENSION_NOT_INSTALLED" || fe.Retryable || s.sql != "" || fe.Message != "The pg_stat_statements extension is not installed "+
			"in this database. Install it with CREATE EXTENSION pg_stat_statements; the server also needs shared_preload_libraries = 'pg_stat_statements'." {
			t.Errorf("%+v: got %#v, ran %q", s, err, s.sql)
		}
	}
}

// inOrder reports whether every part is in text, each after the one before.
func inOrder(text string, parts ...string) bool {
	for _, p := range parts {
		i := strings.Index(text, p)
		if i < 0 {
			return false
		}
		text = text[i+len(p):]
	}
	return true
}
