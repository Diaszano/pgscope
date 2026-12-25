package sqlparse

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var dropStatements = map[protoreflect.Name]string{
	"DropdbStmt":           "DROP DATABASE",
	"DropRoleStmt":         "DROP ROLE",
	"DropOwnedStmt":        "DROP OWNED",
	"DropTableSpaceStmt":   "DROP TABLESPACE",
	"DropSubscriptionStmt": "DROP SUBSCRIPTION",
	"DropUserMappingStmt":  "DROP USER MAPPING",
	"TruncateStmt":         "TRUNCATE",
}

// Destructive returns the reasons to ask the user before sql runs, in order and without repeats. Text that
// does not parse has none: the database decides.
//
// This guards against a mistake of the model, not against a hostile caller: DO blocks, function bodies and
// dynamic SQL are not inspected. The security boundary is the restricted mode and the privileges of the role.
func Destructive(sql string) []string {
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil {
		return nil
	}
	var reasons []string
	add := func(reason string) {
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	var visit func(protoreflect.Message)
	visit = func(message protoreflect.Message) {
		if reason, ok := dropStatements[message.Descriptor().Name()]; ok {
			add(reason)
		}
		switch n := message.Interface().(type) {
		case *pg.DropStmt:
			add("DROP " + strings.ReplaceAll(strings.TrimPrefix(n.GetRemoveType().String(), "OBJECT_"), "_", " "))
		case *pg.DeleteStmt:
			if n.GetWhereClause() == nil {
				add("DELETE without WHERE")
			}
		case *pg.UpdateStmt:
			if n.GetWhereClause() == nil {
				add("UPDATE without WHERE")
			}
		case *pg.AlterTableCmd:
			if n.GetSubtype() == pg.AlterTableType_AT_DropColumn {
				add("ALTER TABLE DROP COLUMN")
			}
		case *pg.CreateFunctionStmt:
			return // a function body runs only when called, which is a declared limit
		case *pg.ExplainStmt:
			if !slices.ContainsFunc(n.GetOptions(), func(o *pg.Node) bool { return o.GetDefElem().GetDefname() == "analyze" }) {
				return // a plain EXPLAIN only plans
			}
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.Message() == nil:
			case field.IsList():
				for i := range value.List().Len() {
					visit(value.List().Get(i).Message())
				}
			default:
				visit(value.Message())
			}
			return true
		})
	}
	for _, statement := range tree.GetStmts() {
		visit(statement.ProtoReflect())
	}
	return reasons
}
