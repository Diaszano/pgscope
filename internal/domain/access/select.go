package access

import (
	"slices"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// writingNodes are the nodes that make a SELECT write or lock: SELECT INTO, FOR UPDATE and data-modifying CTEs.
var writingNodes = []string{"IntoClause", "LockingClause", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt"}

// CheckSingleSelect accepts one SELECT that neither writes nor locks rows. It checks no function: that is
// the job of CheckRestricted.
func CheckSingleSelect(f Facts) error {
	if !slices.Equal(f.Statements, []string{"SelectStmt"}) || slices.ContainsFunc(f.Nodes, func(n string) bool { return slices.Contains(writingNodes, n) }) {
		return fault.New("SQL_VALIDATION_FAILED", "Query guardrails require a single read-only SELECT statement.", false)
	}
	return nil
}
