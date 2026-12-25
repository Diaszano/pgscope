package postgres

import (
	"context"
	"reflect"
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// catalogSession answers each statement of Indexes with the rows in answers, and records what ran.
type catalogSession struct {
	statsSession
	answers map[string][][]any
	refuse  string // a part of the statement that the database refuses with 42501
	ran     []string
	args    [][]any
	rolled  int // savepoints rolled back
}

func (s *catalogSession) Savepoint(_ context.Context, fn func() error) error {
	err := fn()
	if err != nil {
		s.rolled++
	}
	return err
}

func (s *catalogSession) Query(ctx context.Context, sql string, args ...any) (app.Result, error) {
	if sql == preloadedSQL || sql == extensionSchemaSQL {
		return s.statsSession.Query(ctx, sql, args...)
	}
	s.ran, s.args = append(s.ran, sql), append(s.args, args)
	if s.refuse != "" && inOrder(sql, s.refuse) {
		return app.Result{}, rejected("42501")
	}
	for prefix, rows := range s.answers {
		if inOrder(sql, prefix) {
			return app.Result{Rows: rows}, nil
		}
	}
	return app.Result{}, nil
}

func TestStatementsOfTheCurrentDatabase(t *testing.T) {
	s := &catalogSession{statsSession: statsSession{schema: `my "stats"`}, answers: map[string][][]any{
		"pg_stat_statements": {{"SELECT 1", 600.5}, {"SELECT 2", 300.0}},
	}}
	got, err := (Indexes{}).Statements(t.Context(), s)
	want := []app.Statement{{SQL: "SELECT 1", Weight: 600.5}, {SQL: "SELECT 2", Weight: 300}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, %v", got, err)
	}
	// The constants of the Python version, as parameters; the filter by database comes before the ordering.
	if !inOrder(s.ran[0], `FROM "my ""stats""".pg_stat_statements`, dbidFilter, "queryid IS NOT NULL", "calls >= $1", "total_exec_time / calls >= $2",
		"ORDER BY total_exec_time DESC", "LIMIT $3") || !reflect.DeepEqual(s.args[0], []any{50, 5.0, 100}) {
		t.Errorf("%s %v", s.ran[0], s.args[0])
	}
}

func TestStatementsWithoutTheExtensionOrItsLibrary(t *testing.T) {
	for _, s := range []*catalogSession{{}, {statsSession: statsSession{schema: "public", unloaded: true}}} {
		_, err := (Indexes{}).Statements(t.Context(), s)
		if fe, ok := err.(*fault.Error); !ok || fe.Code != "EXTENSION_NOT_INSTALLED" || len(s.ran) != 0 { //nolint:errorlint // public errors wrap nothing
			t.Errorf("%+v: %v, ran %q", s.statsSession, err, s.ran)
		}
	}
}

func TestAnalyzed(t *testing.T) {
	for _, want := range []bool{true, false} {
		s := &catalogSession{answers: map[string][][]any{"pg_stat_user_tables": {{want}}}}
		if got, err := (Indexes{}).Analyzed(t.Context(), s); err != nil || got != want {
			t.Errorf("%v: %v, %v", want, got, err)
		}
	}
}

func TestTable(t *testing.T) {
	s := &catalogSession{answers: map[string][][]any{
		"pg_total_relation_size": {{int64(8192), float64(100)}},
		"pg_stats":               {{`"userId"`, int32(4), true, false}, {"note", int32(0), false, true}},
		"pg_index":               {{"a_idx", "btree", `"userId"`}, {"a_idx", "btree", "note"}, {"b_idx", "hash", "note"}},
	}}
	got, err := (Indexes{}).Table(t.Context(), s, `"public"."Orders"`, []string{`"userId"`, "note", "missing"})
	want := &indexing.Table{
		Size: 8192, Rows: 100,
		Columns:  map[string]indexing.Column{`"userId"`: {Width: 4, Measured: true}, "note": {Text: true}},
		Existing: []indexing.Existing{{Method: "btree", Columns: []string{`"userId"`, "note"}}, {Method: "hash", Columns: []string{"note"}}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, %v", got, err)
	}
	// The names go to the catalog as it writes them, and come back as the parser wrote them.
	catalogNames, sqlNames := []string{"userId", "note", "missing"}, []string{`"userId"`, "note", "missing"}
	for i, args := range s.args {
		if args[0] != `"public"."Orders"` || i > 0 && (!reflect.DeepEqual(args[1], catalogNames) || !reflect.DeepEqual(args[2], sqlNames)) {
			t.Errorf("%s: %v", s.ran[i], args)
		}
	}
}

func TestTableThatIsNotOne(t *testing.T) {
	s := &catalogSession{}
	if got, err := (Indexes{}).Table(t.Context(), s, "v", []string{"a"}); got != nil || err != nil || len(s.ran) != 1 {
		t.Errorf("%v, %v, ran %q", got, err, s.ran)
	}
}

// A qualified name in a schema the role may not use makes to_regclass fail instead of finding nothing.
func TestTableInASchemaWithoutUsage(t *testing.T) {
	s := &catalogSession{refuse: "pg_total_relation_size"}
	if got, err := (Indexes{}).Table(t.Context(), s, "hidden.t", []string{"a"}); got != nil || err != nil || s.rolled != 1 {
		t.Errorf("%v, %v, %d rolled back", got, err, s.rolled)
	}
	// Any other refusal is an error.
	s = &catalogSession{refuse: "pg_stats", answers: map[string][][]any{"pg_total_relation_size": {{int64(0), float64(0)}}}}
	if _, err := (Indexes{}).Table(t.Context(), s, "t", []string{"a"}); !denied(err) {
		t.Errorf("got %v", err)
	}
}
