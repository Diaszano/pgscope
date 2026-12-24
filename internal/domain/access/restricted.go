package access

import (
	"slices"

	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// NotAllowed returns the only error for refused SQL. It never says why, so that it cannot repeat the SQL.
func NotAllowed() error {
	return fault.New("SQL_VALIDATION_FAILED", "The SQL statement is not allowed.", false)
}

// CheckRestricted returns nil or a *fault.Error with code SQL_VALIDATION_FAILED.
func CheckRestricted(f Facts) error {
	if len(f.Statements) == 0 || f.LikeNotConstant ||
		slices.ContainsFunc(f.Statements, unknownStatement) ||
		slices.ContainsFunc(f.Nodes, func(node string) bool { return !allowedNodes[node] }) ||
		slices.ContainsFunc(f.ExplainOptions, func(option string) bool { return !allowedExplainOptions[option] }) ||
		slices.ContainsFunc(f.Functions, func(name []string) bool { return unlisted(name, allowedFunctions) }) ||
		slices.ContainsFunc(f.SamplingMethods, func(name []string) bool { return unlisted(name, allowedSamplingMethods) }) ||
		slices.ContainsFunc(f.Operators, untrustedSchema) ||
		slices.ContainsFunc(f.Types, untrustedSchema) {
		return NotAllowed()
	}
	return nil
}

func unknownStatement(node string) bool {
	return node != "SelectStmt" && node != "ExplainStmt" && node != "VariableShowStmt"
}

func unlisted(name []string, allowed map[string]bool) bool {
	return untrustedSchema(name) || !allowed[name[len(name)-1]]
}

// untrustedSchema reports whether name is anything but x or pg_catalog.x.
func untrustedSchema(name []string) bool {
	return len(name) != 1 && (len(name) != 2 || name[0] != "pg_catalog")
}
