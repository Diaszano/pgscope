package sqlparse_test

import (
	"fmt"
	"strings"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Diaszano/pgscope/internal/adapters/sqlparse"
	"github.com/Diaszano/pgscope/internal/domain/plan"
	"github.com/Diaszano/pgscope/internal/sqlcorpus"
)

func FuzzRestricted(f *testing.F) {
	for _, sql := range sqlcorpus.Accepted {
		f.Add(sql)
	}
	for _, sql := range sqlcorpus.Rejected {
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

// FuzzConditions checks that every name Conditions gives back reads as one table or column name, never as more SQL.
func FuzzConditions(f *testing.F) {
	for _, sql := range []string{
		`SELECT * FROM "x); DROP TABLE t; --" o JOIN s."a""b" ON o."c; --" = s."a""b".d WHERE "Év" > 1 ORDER BY 1`,
		"WITH c AS (SELECT * FROM t WHERE a = 1) SELECT * FROM c, (SELECT 1) s WHERE s.x = c.y AND z IN (SELECT w FROM u WHERE v = 2)",
		`SELECT count(*) AS n FROM "select" GROUP BY "user" HAVING sum(between) > 0 ORDER BY n`,
	} {
		f.Add(sql)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		usages, _, err := sqlparse.Binder{}.Conditions(sql)
		if err != nil {
			return
		}
		for _, u := range usages {
			if !name(u.Table, 2) {
				t.Errorf("%q gave the table %q", sql, u.Table)
			}
			for _, column := range u.Columns {
				if !name(column, 1) {
					t.Errorf("%q gave the column %q", sql, column)
				}
			}
		}
	})
}

// name reports whether text parses as a column reference of 1 to most names.
func name(text string, most int) bool {
	tree, err := pg.Parse("SELECT "+text, pg.ParseDefault)
	if err != nil || len(tree.GetStmts()) != 1 {
		return false
	}
	targets := tree.GetStmts()[0].GetStmt().GetSelectStmt().GetTargetList()
	if len(targets) != 1 || targets[0].GetResTarget().GetName() != "" {
		return false
	}
	fields := targets[0].GetResTarget().GetVal().GetColumnRef().GetFields()
	for _, field := range fields {
		if field.GetString_() == nil {
			return false
		}
	}
	return len(fields) >= 1 && len(fields) <= most
}
