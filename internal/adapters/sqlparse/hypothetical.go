package sqlparse

import (
	"strings"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func invalidIndex() error {
	return fault.New("INVALID_ARGUMENT", "Each hypothetical index must be a single CREATE INDEX definition.", false)
}

// HypotheticalIndex builds "CREATE INDEX ON t USING m (cols)" and the facts of SELECT hypopg_create_index('<it>').
// The name is left out: HypoPG makes its own.
func (Binder) HypotheticalIndex(table string, columns []string, using string) (string, access.Facts, error) {
	if using == "" {
		using = "btree"
	}
	definition := "CREATE INDEX ON " + table + " USING " + using + " (" + strings.Join(columns, ", ") + ")"
	tree, err := parse(definition)
	if len(columns) == 0 || err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetIndexStmt() == nil {
		return "", access.Facts{}, invalidIndex()
	}
	facts, err := Inspect("SELECT hypopg_create_index('" + strings.ReplaceAll(definition, "'", "''") + "')")
	if err != nil {
		return "", access.Facts{}, invalidIndex()
	}
	return definition, facts, nil
}
