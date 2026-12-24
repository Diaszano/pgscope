package access_test

import (
	"reflect"
	"testing"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func TestCheckSingleSelect(t *testing.T) {
	refused := fault.New("SQL_VALIDATION_FAILED", "Query guardrails require a single read-only SELECT statement.", false)
	for name, c := range map[string]struct {
		change func(*access.Facts)
		want   error
	}{
		"select":                 {func(*access.Facts) {}, nil},
		"no statement":           {func(f *access.Facts) { f.Statements = nil }, refused},
		"other statement":        {func(f *access.Facts) { f.Statements = []string{"ExplainStmt"} }, refused},
		"second statement":       {func(f *access.Facts) { f.Statements = append(f.Statements, "SelectStmt") }, refused},
		"into":                   {func(f *access.Facts) { f.Nodes = append(f.Nodes, "IntoClause") }, refused},
		"locking clause":         {func(f *access.Facts) { f.Nodes = append(f.Nodes, "LockingClause") }, refused},
		"insert in a CTE":        {func(f *access.Facts) { f.Nodes = append(f.Nodes, "InsertStmt") }, refused},
		"update in a CTE":        {func(f *access.Facts) { f.Nodes = append(f.Nodes, "UpdateStmt") }, refused},
		"delete in a CTE":        {func(f *access.Facts) { f.Nodes = append(f.Nodes, "DeleteStmt") }, refused},
		"merge in a CTE":         {func(f *access.Facts) { f.Nodes = append(f.Nodes, "MergeStmt") }, refused},
		"function not in a list": {func(f *access.Facts) { f.Functions = [][]string{{"public", "f"}} }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := selectOne()
			c.change(&f)
			if err := access.CheckSingleSelect(f); !reflect.DeepEqual(err, c.want) {
				t.Errorf("got %v, want %v", err, c.want)
			}
		})
	}
}
