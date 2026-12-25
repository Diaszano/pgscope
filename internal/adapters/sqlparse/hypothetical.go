package sqlparse

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

// HypotheticalIndex builds "CREATE INDEX ON t USING m (cols)" and the facts of SELECT hypopg_create_index('<it>').
// The name is left out: HypoPG makes its own. The definition is the parsed tree printed back, with names quoted only
// when they need it, so HypoPG gets and the user sees the same text that was checked.
func (Binder) HypotheticalIndex(table string, columns []string, using string) (string, access.Facts, error) {
	if using == "" {
		using = "btree"
	}
	definition := "CREATE INDEX ON " + table + " USING " + using + " (" + strings.Join(columns, ", ") + ")"
	tree, err := parse(definition)
	if len(columns) == 0 || err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
		return "", access.Facts{}, app.ErrHypotheticalIndex()
	}
	if definition, err = pg.Deparse(tree); err != nil {
		return "", access.Facts{}, app.ErrHypotheticalIndex()
	}
	facts, err := Inspect("SELECT hypopg_create_index('" + strings.ReplaceAll(definition, "'", "''") + "')")
	if err != nil {
		return "", access.Facts{}, app.ErrHypotheticalIndex()
	}
	return definition, facts, nil
}
