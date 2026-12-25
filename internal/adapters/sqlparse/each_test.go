package sqlparse

import (
	"slices"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// protobuf-go ranges over fields in an order that changes between builds; each must follow the declaration.
func TestEachFollowsTheDeclaredOrder(t *testing.T) {
	tree, err := pg.Parse("SELECT a FROM t WHERE b = 1 GROUP BY c HAVING d > 1 ORDER BY e", pg.ParseDefault)
	if err != nil {
		t.Fatal(err)
	}
	var got []protoreflect.Name
	each(tree.GetStmts()[0].GetStmt().GetSelectStmt().ProtoReflect(), func(field protoreflect.FieldDescriptor, _ protoreflect.Message) {
		if !slices.Contains(got, field.Name()) {
			got = append(got, field.Name())
		}
	})
	want := []protoreflect.Name{"target_list", "from_clause", "where_clause", "group_clause", "having_clause", "sort_clause"}
	if !slices.Equal(got, want) {
		t.Errorf("each visited %v, want %v", got, want)
	}
}
