package app_test

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// bindSession answers what bind asks: the version, the types of the parameters and the statistics of columns.
type bindSession struct {
	app.Session
	version   int32
	types     []string
	describe  error
	stats     map[[2]string]*plan.ColumnStats
	asked     [][2]string // the statistics asked for, in order
	described int
	savepoint int
}

func (s *bindSession) Query(context.Context, string, ...any) (app.Result, error) {
	return app.Result{Columns: []string{"current_setting"}, Rows: [][]any{{s.version}}}, nil
}

func (s *bindSession) Savepoint(_ context.Context, fn func() error) error {
	s.savepoint++
	return fn()
}

func (s *bindSession) Describe(context.Context, string) ([]string, error) {
	s.described++
	return s.types, s.describe
}

func (s *bindSession) ColumnStats(_ context.Context, table, column string) (*plan.ColumnStats, error) {
	s.asked = append(s.asked, [2]string{table, column})
	return s.stats[[2]string{table, column}], nil
}

// textBinder finds each $n by its text, takes the word before it as its keyword, and gives every parameter the
// column and tables in compared. The parser does all this in sqlparse; here only what bind makes of it matters.
type textBinder struct {
	compared plan.Parameter
	like     bool
	err      error
}

var parameter = regexp.MustCompile(`(\w*)\s*\$(\d+)`)

func (b textBinder) Parameters(sql string) ([]plan.Parameter, bool, error) {
	var params []plan.Parameter
	for _, m := range parameter.FindAllStringSubmatchIndex(sql, -1) {
		p := b.compared
		p.Number, _ = strconv.Atoi(sql[m[4]:m[5]])
		p.Start, p.End = m[4]-1, m[5]
		if word := strings.ToUpper(sql[m[2]:m[3]]); word == "LIMIT" || word == "INTERVAL" {
			p.Keyword = word
		}
		params = append(params, p)
	}
	return params, b.like, b.err
}

func (textBinder) Replace(sql string, literals []string) (string, error) {
	matches := parameter.FindAllStringSubmatchIndex(sql, -1)
	for i, m := range slices.Backward(matches) {
		if literals[i] != "" {
			sql = sql[:m[4]-1] + literals[i] + sql[m[5]:]
		}
	}
	return sql, nil
}

// HypotheticalIndex gives the facts of a call of hypopg_create_index, and of a function of public in a column.
func (textBinder) HypotheticalIndex(table string, columns []string, using string) (string, access.Facts, error) {
	if len(columns) == 0 {
		return "", access.Facts{}, app.ErrHypotheticalIndex()
	}
	f := access.Facts{
		Statements: []string{"SelectStmt"}, Nodes: []string{"SelectStmt"}, Functions: [][]string{{"hypopg_create_index"}},
		Names: access.Names{Functions: []string{"hypopg_create_index"}},
	}
	if strings.Contains(columns[0], "public.") {
		f.Functions = append(f.Functions, []string{"public", "f"})
	}
	return "CREATE INDEX ON " + table + " USING " + cmp.Or(using, "btree") + " (" + strings.Join(columns, ", ") + ")", f, nil
}

func (textBinder) Conditions(string) ([]indexing.Usage, bool, error) { return nil, true, nil }

func bindExecutor(b textBinder) *app.Executor {
	return app.NewExecutor(nil, app.ExecutorConfig{}, accept, acceptScript, pagePaginator{}, b, nil)
}

func TestBindUsesTheGenericPlanFromVersion16(t *testing.T) {
	const sql = "SELECT * FROM t WHERE id = $1 AND created > now() - interval $2 LIMIT $3"
	for _, c := range []struct {
		version     int32
		analyze     bool
		sql, want   string
		genericPlan bool
	}{
		{160000, false, sql, "SELECT * FROM t WHERE id = $1 AND created > now() - interval '2 days' LIMIT $3", true},
		{180007, false, "SELECT * FROM t WHERE id = $1", "SELECT * FROM t WHERE id = $1", true},
		{150020, false, sql, "SELECT * FROM t WHERE id = 41 AND created > now() - interval '2 days' LIMIT 100", false},
		{180007, true, sql, "SELECT * FROM t WHERE id = 41 AND created > now() - interval '2 days' LIMIT 100", false},
		{180007, false, "SELECT * FROM t WHERE name LIKE $1", "SELECT * FROM t WHERE name LIKE '%test%'", false},
	} {
		s := &bindSession{version: c.version, types: []string{"int4", "interval", "int8"}}
		if c.sql != sql {
			s.types = []string{"text"}
		}
		like := strings.Contains(c.sql, "LIKE")
		var b textBinder
		b.like = like
		if like {
			b.compared.Comparison = "like"
		}
		got, generic, err := bindExecutor(b).Bind(t.Context(), s, c.sql, c.analyze)
		if err != nil || got != c.want || generic != c.genericPlan {
			t.Errorf("%d, analyze %v: %q, %v, %v", c.version, c.analyze, got, generic, err)
		}
		if replaced := !c.genericPlan; replaced != (s.described == 1 && s.savepoint == 1) {
			t.Errorf("%d, analyze %v: described %d times in %d savepoints", c.version, c.analyze, s.described, s.savepoint)
		}
	}
}

func TestBindWithoutParametersAsksNothing(t *testing.T) {
	s := &bindSession{} // version 0 would replace: nothing may be asked
	got, generic, err := bindExecutor(textBinder{}).Bind(t.Context(), s, "SELECT 1 FROM t", true)
	if err != nil || got != "SELECT 1 FROM t" || generic || s.described != 0 {
		t.Errorf("%q, %v, %v, described %d", got, generic, err, s.described)
	}
}

func TestBindTakesTheTypeFromTheServer(t *testing.T) {
	// The Python version wrote 44 for lower(name) = $1, which PostgreSQL refuses.
	s := &bindSession{version: 150000, types: []string{"text", "", "int4"}}
	got, _, err := bindExecutor(textBinder{}).Bind(t.Context(), s, "SELECT * FROM t WHERE lower(name) = $1 AND user_id = $2 AND a > $3", false)
	if want := "SELECT * FROM t WHERE lower(name) = 'sample_value' AND user_id = 46 AND a > 41"; err != nil || got != want {
		t.Errorf("%q, %v", got, err)
	}
}

func TestBindFallsBackToTheTextWhenTheServerCannotDescribe(t *testing.T) {
	s := &bindSession{version: 150000, describe: errors.New("42883")}
	got, _, err := bindExecutor(textBinder{}).Bind(t.Context(), s, "SELECT * FROM t WHERE created > now() - $1 AND status = $2", false)
	if want := "SELECT * FROM t WHERE created > now() - 'sample_value' AND status = 'active'"; err != nil || got != want {
		t.Errorf("%q, %v", got, err)
	}
}

func TestBindReadsTheStatisticsOfTheFirstTableWithTheColumnOnce(t *testing.T) {
	s := &bindSession{version: 150000, types: []string{"int4", "int4"}, stats: map[[2]string]*plan.ColumnStats{
		{`"b"`, `"v"`}: {DataType: "integer", CommonValues: values("7"), CommonFreqs: []float64{1}},
	}}
	got, _, err := bindExecutor(textBinder{compared: plan.Parameter{Tables: []string{`"a"`, `"b"`}, Column: `"v"`, Comparison: "="}}).
		Bind(t.Context(), s, "SELECT * FROM a, b WHERE v = $1 OR v = $2", false)
	if want := "SELECT * FROM a, b WHERE v = 7 OR v = 7"; err != nil || got != want {
		t.Errorf("%q, %v", got, err)
	}
	if want := [][2]string{{`"a"`, `"v"`}, {`"b"`, `"v"`}}; !slices.Equal(s.asked, want) {
		t.Errorf("asked %v", s.asked)
	}
}

func TestBindStopsAtAnErrorOfTheParser(t *testing.T) {
	s := &bindSession{version: 150000}
	failure := errors.New("unparsed")
	if _, _, err := bindExecutor(textBinder{err: failure}).Bind(t.Context(), s, "SELECT $1; SELECT $2", false); !errors.Is(err, failure) || s.described != 0 {
		t.Errorf("%v, described %d", err, s.described)
	}
}

func values(texts ...string) []*string {
	out := make([]*string, len(texts))
	for i := range texts {
		out[i] = &texts[i]
	}
	return out
}
