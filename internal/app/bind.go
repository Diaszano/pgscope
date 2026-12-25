package app

import (
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// Binder reads bind parameters and hypothetical indexes with the parser. Every error is a *fault.Error.
type Binder interface {
	Parameters(sql string) (params []plan.Parameter, like bool, err error) // only of a single statement
	Replace(sql string, literals []string) (string, error)                 // SQL_VALIDATION_FAILED if the statements change
	// HypotheticalIndex builds "CREATE INDEX ON t USING m (cols)" and the facts of SELECT hypopg_create_index('<it>').
	HypotheticalIndex(table string, columns []string, using string) (definition string, facts access.Facts, err error)
}
