package access_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func selectOne() access.Facts {
	return access.Facts{
		Statements: []string{"SelectStmt"},
		Nodes:      []string{"A_Const", "Integer", "ResTarget", "SelectStmt"},
	}
}

func TestCheckRestrictedRefuses(t *testing.T) {
	cases := map[string]func(*access.Facts){
		"no statement":              func(f *access.Facts) { f.Statements = nil },
		"other statement":           func(f *access.Facts) { f.Statements = []string{"DeleteStmt"} },
		"second statement":          func(f *access.Facts) { f.Statements = append(f.Statements, "DeleteStmt") },
		"allowed node as statement": func(f *access.Facts) { f.Statements = []string{"A_Const"} },
		"locking clause":            func(f *access.Facts) { f.Nodes = append(f.Nodes, "LockingClause") },
		"unknown node":              func(f *access.Facts) { f.Nodes = append(f.Nodes, "NoSuchNode") },
		"function in public":        func(f *access.Facts) { f.Functions = [][]string{{"public", "lower"}} },
		"schema in another case":    func(f *access.Facts) { f.Functions = [][]string{{"PG_CATALOG", "lower"}} },
		"function not listed":       func(f *access.Facts) { f.Functions = [][]string{{"pg_sleep"}} },
		"qualified, not listed":     func(f *access.Facts) { f.Functions = [][]string{{"pg_catalog", "pg_sleep"}} },
		"three name parts":          func(f *access.Facts) { f.Functions = [][]string{{"x", "pg_catalog", "lower"}} },
		"function without name":     func(f *access.Facts) { f.Functions = [][]string{{}} },
		"second function":           func(f *access.Facts) { f.Functions = [][]string{{"lower"}, {"pg_sleep"}} },
		"operator in public":        func(f *access.Facts) { f.Operators = [][]string{{"public", "+"}} },
		"type in public":            func(f *access.Facts) { f.Types = [][]string{{"public", "d"}} },
		"type without name":         func(f *access.Facts) { f.Types = [][]string{{}} },
		"like not constant":         func(f *access.Facts) { f.LikeNotConstant = true },
		"explain analyze":           func(f *access.Facts) { f.ExplainOptions = []string{"format", "analyze"} },
		"unknown explain option":    func(f *access.Facts) { f.ExplainOptions = []string{"evil"} },
		"unknown sampling method":   func(f *access.Facts) { f.SamplingMethods = [][]string{{"evil"}} },
		"sampling method in public": func(f *access.Facts) { f.SamplingMethods = [][]string{{"public", "system"}} },
		"sampling without name":     func(f *access.Facts) { f.SamplingMethods = [][]string{{}} },
	}
	want := fault.Error{Code: "SQL_VALIDATION_FAILED", Message: "The SQL statement is not allowed."}
	for name, change := range cases {
		f := selectOne()
		change(&f)
		var got *fault.Error
		if err := access.CheckRestricted(f); !errors.As(err, &got) || *got != want {
			t.Errorf("%s: error = %v, want %v", name, err, &want)
		}
	}
}

func TestCheckRestrictedAccepts(t *testing.T) {
	cases := map[string]func(*access.Facts){
		"select 1":           func(*access.Facts) {},
		"function":           func(f *access.Facts) { f.Functions = [][]string{{"lower"}} },
		"qualified function": func(f *access.Facts) { f.Functions = [][]string{{"pg_catalog", "lower"}} },
		"qualified operator": func(f *access.Facts) { f.Operators = [][]string{{"pg_catalog", "="}} },
		"explain":            func(f *access.Facts) { f.Statements = []string{"ExplainStmt"} },
		"explain options": func(f *access.Facts) {
			f.ExplainOptions = []string{"format", "verbose", "costs", "settings", "generic_plan", "buffers", "summary", "memory"}
		},
		"sampling methods": func(f *access.Facts) { f.SamplingMethods = [][]string{{"system"}, {"pg_catalog", "bernoulli"}} },
		"show":             func(f *access.Facts) { f.Statements = []string{"VariableShowStmt"} },
		"two selects":      func(f *access.Facts) { f.Statements = []string{"SelectStmt", "SelectStmt"} },
	}
	for name, change := range cases {
		f := selectOne()
		change(&f)
		if err := access.CheckRestricted(f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFunctionsThatRunTextAreNotAllowed(t *testing.T) {
	for _, name := range []string{"ts_stat", "ts_rewrite", "pg_input_is_valid", "pg_input_error_info"} {
		f := selectOne()
		f.Functions = [][]string{{name}}
		if access.CheckRestricted(f) == nil {
			t.Errorf("%s is allowed", name)
		}
	}
}

func TestAllowedListsAreSortedCopies(t *testing.T) {
	for name, list := range map[string]func() []string{
		"functions": access.AllowedFunctions, "extensions": access.AllowedExtensions,
	} {
		first := list()
		if len(first) == 0 || !slices.IsSorted(first) {
			t.Fatalf("%s: empty or not sorted", name)
		}
		original := first[0]
		first[0] = "changed"
		if list()[0] != original {
			t.Errorf("%s: a caller changed the list", name)
		}
	}
}
