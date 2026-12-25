package sqlparse_test

import (
	"fmt"
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

func FuzzRestricted(f *testing.F) {
	for _, sql := range accepted {
		f.Add(sql)
	}
	for _, sql := range rejected {
		f.Add(sql)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		if check(sql) == nil && check(sql+"\n;DELETE FROM t") == nil {
			t.Errorf("accepted %q followed by a DELETE", sql)
		}
	})
}

// FuzzReplace binds every parameter with a hostile sample value, as text or as a number.
func FuzzReplace(f *testing.F) {
	for _, sql := range []string{
		"select * from o where name = $1 and n between $2 and $3",
		"select * from o where a-$1 > 0 and b = any($2) limit $3",
		"select 'ação', $q$ $1 $q$, \"$1\" /* $1 */ from o where x = $1 -- $2\n",
		"update o set a = $1 where d > now() - interval $2",
	} {
		f.Add(sql, `x\'; DROP TABLE o; --`)
		f.Add(sql, "-5")
	}
	f.Fuzz(func(t *testing.T, sql, value string) {
		params, _, err := sqlparse.Binder{}.Parameters(sql)
		if err != nil {
			return
		}
		literals := make([]string, len(params))
		for i, p := range params {
			stats := &plan.ColumnStats{DataType: "text", CommonValues: []*string{&value}, CommonFreqs: []float64{1}}
			if i%2 == 1 {
				stats.DataType = "integer"
			}
			literals[i] = plan.Literal(p, "", stats, sql[:p.Start], sql[p.End:])
		}
		out, err := sqlparse.Binder{}.Replace(sql, literals)
		if err != nil {
			return
		}
		if kinds(t, sql) != kinds(t, out) {
			t.Errorf("%q became %q", sql, out)
		}
		tokens, err := pg.Scan(out)
		if err != nil {
			t.Fatalf("Scan(%q): %v", out, err)
		}
		for _, token := range tokens.GetTokens() {
			if token.GetToken() == pg.Token_PARAM {
				t.Errorf("%q kept a parameter in %q", sql, out)
			}
		}
	})
}

func kinds(t *testing.T, sql string) string {
	t.Helper()
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil {
		t.Fatalf("Parse(%q): %v", sql, err)
	}
	var out []string
	for _, statement := range tree.GetStmts() {
		out = append(out, fmt.Sprintf("%T", statement.GetStmt().GetNode()))
	}
	return strings.Join(out, ",")
}
