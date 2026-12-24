package sqlparse_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func inspect(t *testing.T, sql string) access.Facts {
	t.Helper()
	facts, err := sqlparse.Inspect(sql)
	if err != nil {
		t.Fatalf("Inspect(%q): %v", sql, err)
	}
	return facts
}

func TestImplicitOperators(t *testing.T) {
	between := []string{"<", "<=", ">", ">="}
	cases := map[string][]string{
		"SELECT x BETWEEN 1 AND 2":               between,
		"SELECT x NOT BETWEEN 1 AND 2":           between,
		"SELECT x BETWEEN SYMMETRIC 1 AND 2":     between,
		"SELECT x NOT BETWEEN SYMMETRIC 1 AND 2": between,
		"SELECT x IN (SELECT 1)":                 {"="},
		"SELECT x NOT IN (SELECT 1)":             {"="},
		"SELECT x = ANY (SELECT 1)":              {"="},
		"SELECT x =# ALL (SELECT 1)":             {"=#"},
		"SELECT CASE x WHEN 1 THEN 2 END":        {"="},
		"SELECT CASE WHEN true THEN 2 END":       nil,
		"SELECT 1 FROM a JOIN b USING (c)":       {"="},
		"SELECT 1 FROM a NATURAL JOIN b":         {"="},
		"SELECT 1 FROM a JOIN b ON true":         nil,
		"SELECT x + 1, x + 2, NULLIF(x, 1)":      {"+", "="},
		"SELECT 1 FROM t ORDER BY x USING <":     {"<"},
		"SELECT 1 OPERATOR(pg_catalog.+) 2":      nil,
	}
	for sql, want := range cases {
		if got := inspect(t, sql).Names.Operators; !slices.Equal(got, want) {
			t.Errorf("%s: operators = %v, want %v", sql, got, want)
		}
	}
}

func TestWrittenNames(t *testing.T) {
	cases := []struct {
		sql  string
		pick func(access.Facts) [][]string
		want [][]string
	}{
		{"SELECT x OPERATOR(public.=#) ANY (SELECT 1)", operators, [][]string{{"public", "=#"}}},
		{"SELECT 1 FROM t ORDER BY x USING OPERATOR(public.<)", operators, [][]string{{"public", "<"}}},
		{"SELECT x BETWEEN 1 AND 2", operators, nil},
		{"SELECT hypopg_create_index('CREATE INDEX ON t (f(a)) INCLUDE ((h(c))) WHERE g(b)')", functions, [][]string{{"f"}, {"g"}, {"h"}}},
		{"SELECT hypopg_create_index('CREATE INDEX ON t (f(a)); CREATE INDEX ON t (g(a))')", functions, [][]string{{"f"}, {"g"}}},
		{"SELECT * FROM ROWS FROM (generate_series(1,2), pg_read_file('x'))", functions, [][]string{{"generate_series"}, {"pg_read_file"}}},
		{"SELECT 1 FROM t TABLESAMPLE public.evil(1), u TABLESAMPLE system(1)", samplingMethods, [][]string{{"public", "evil"}, {"system"}}},
		{"SELECT 'x'::public.d, 'y'::text", types, [][]string{{"public", "d"}, {"text"}}},
	}
	for _, c := range cases {
		got := c.pick(inspect(t, c.sql))
		for _, want := range c.want {
			if !slices.ContainsFunc(got, func(name []string) bool { return slices.Equal(name, want) }) {
				t.Errorf("%s: names = %v, want %v in it", c.sql, got, want)
			}
		}
		if c.want == nil && len(got) != 0 {
			t.Errorf("%s: names = %v, want none", c.sql, got)
		}
	}
}

func functions(f access.Facts) [][]string       { return f.Functions }
func operators(f access.Facts) [][]string       { return f.Operators }
func samplingMethods(f access.Facts) [][]string { return f.SamplingMethods }
func types(f access.Facts) [][]string           { return f.Types }

func TestFields(t *testing.T) {
	cases := []struct {
		sql        string
		row, value []string
	}{
		{"SELECT t.evil, (t).evil2, s.t.evil3 FROM s.t", []string{"evil", "evil3"}, []string{"evil2"}},
		{"SELECT evil FROM t", nil, nil},
		{"SELECT t.* FROM t", nil, nil},
		{"SELECT (x.status).evil FROM t x", []string{"status"}, []string{"evil"}},
		{"SELECT x.evil, y.b FROM unnest(ARRAY[1]) x, y", []string{"b"}, []string{"evil"}},
		{"SELECT x.evil FROM CAST(1 AS int8) AS x", nil, []string{"evil"}},
		{"SELECT unnest.evil, y.b FROM unnest(ARRAY[1]), y", nil, []string{"b", "evil"}},
		{"SELECT x.a, y.a FROM unnest(ARRAY[1]) x, y", nil, []string{"a"}},
		{"SELECT (0.3::float8).pg_sleep", nil, []string{"pg_sleep"}},
		{"SELECT hypopg_create_index('CREATE INDEX ON t (id) WHERE (ROW(1)).evil AND t.evil2')", []string{"evil2"}, []string{"evil"}},
	}
	for _, c := range cases {
		names := inspect(t, c.sql).Names
		if !slices.Equal(names.RowFields, c.row) || !slices.Equal(names.ValueFields, c.value) {
			t.Errorf("%s: row = %v, value = %v, want %v and %v", c.sql, names.RowFields, names.ValueFields, c.row, c.value)
		}
	}
}

func TestUnqualifiedNames(t *testing.T) {
	names := inspect(t, "SELECT pg_catalog.lower('x')").Names
	if len(names.Functions) != 0 {
		t.Errorf("functions = %v, want none", names.Functions)
	}
	names = inspect(t, "SELECT upper(lower(lower('x'))), 'x'::d, 1::int").Names
	if want := []string{"lower", "upper"}; !slices.Equal(names.Functions, want) {
		t.Errorf("functions = %v, want %v", names.Functions, want)
	}
	if want := []string{"d", "int4"}; !slices.Equal(names.Types, want) {
		t.Errorf("types = %v, want %v", names.Types, want)
	}
}

func TestNodesAndFlags(t *testing.T) {
	facts := inspect(t, "SELECT (SELECT 1 FROM t FOR UPDATE); SHOW search_path")
	if !slices.Contains(facts.Nodes, "LockingClause") {
		t.Errorf("nodes = %v, want LockingClause in it", facts.Nodes)
	}
	if want := []string{"SelectStmt", "VariableShowStmt"}; !slices.Equal(facts.Statements, want) {
		t.Errorf("statements = %v, want %v", facts.Statements, want)
	}
	options := inspect(t, "EXPLAIN (FORMAT JSON, ANALYZE false) SELECT 1").ExplainOptions
	if want := []string{"format", "analyze"}; !slices.Equal(options, want) {
		t.Errorf("explain options = %v, want %v", options, want)
	}
	for sql, want := range map[string]bool{
		"SELECT a LIKE 'x%'": false, "SELECT a LIKE ''": false, "SELECT a NOT ILIKE b": true, "SELECT a LIKE 1": true, "SELECT a LIKE NULL": true,
	} {
		if got := inspect(t, sql).LikeNotConstant; got != want {
			t.Errorf("%s: LikeNotConstant = %v, want %v", sql, got, want)
		}
	}
}

func TestInspectFails(t *testing.T) {
	want := fault.Error{Code: "SQL_VALIDATION_FAILED", Message: "The SQL statement is not allowed."}
	for _, sql := range []string{
		"SELECT 1\x00; DROP TABLE t",
		"SELECT '\xe9'",
		"SELECT FROM WHERE",
		"SELECT " + strings.Repeat("NOT ", 20_000) + "true",
		"SELECT hypopg_create_index(a) FROM t",
		"SELECT hypopg_create_index('CREATE INDEX ON t (a)' || b) FROM t",
		"SELECT hypopg_create_index()",
		"SELECT hypopg_create_index('CREATE INDEX ON t (a)', 1)",
		"SELECT hypopg_create_index('not sql')",
		"SELECT hypopg_create_index('')",
		"SELECT hypopg_create_index('CREATE INDEX ON t (a); SELECT 1')",
		"SELECT public.hypopg_create_index('SELECT 1')",
		"SELECT hypopg_create_index($a$CREATE INDEX ON t (hypopg_create_index('CREATE INDEX ON t (a)'))$a$)",
	} {
		facts, err := sqlparse.Inspect(sql)
		var got *fault.Error
		if !errors.As(err, &got) || *got != want {
			t.Errorf("%.80q: error = %v, want %v", sql, err, &want)
		}
		if facts.Statements != nil {
			t.Errorf("%.80q: facts returned with the error", sql)
		}
	}
}

func TestNoStatement(t *testing.T) {
	for _, sql := range []string{"", "-- only a comment"} {
		if got := inspect(t, sql).Statements; len(got) != 0 {
			t.Errorf("%q: statements = %v, want none", sql, got)
		}
	}
}

func TestInspectIsSafeForConcurrentUse(t *testing.T) {
	const sql = "SELECT lower(t.a) FROM t WHERE b BETWEEN 1 AND 2"
	want := inspect(t, sql)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if got, err := sqlparse.Inspect(sql); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("facts = %v, error = %v", got, err)
			}
		})
	}
	wg.Wait()
}
