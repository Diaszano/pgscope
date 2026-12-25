package sqlparse

import (
	"strings"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

// HypotheticalIndex builds "CREATE INDEX ON t USING m (cols)" and the facts of SELECT hypopg_create_index('<it>').
// The name is left out: HypoPG makes its own.
func (Binder) HypotheticalIndex(table string, columns []string, using string) (string, access.Facts, error) {
	if using == "" {
		using = "btree"
	}
	definition := "CREATE INDEX ON " + table + " USING " + using + " (" + strings.Join(columns, ", ") + ")"
	tree, err := parse(definition)
	if len(columns) == 0 || err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
		return "", access.Facts{}, app.ErrHypotheticalIndex()
	}
	facts, err := Inspect("SELECT hypopg_create_index('" + strings.ReplaceAll(definition, "'", "''") + "')")
	if err != nil {
		return "", access.Facts{}, app.ErrHypotheticalIndex()
	}
	return definition, facts, nil
}
