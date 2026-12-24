// Package sqlparse turns SQL text into the facts that the access policy checks.
package sqlparse

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Diaszano/pgscope/internal/domain/access"
)

// Inspect parses sql. Every failure is the same *fault.Error with code SQL_VALIDATION_FAILED.
func Inspect(sql string) (access.Facts, error) {
	// The parser stops at a zero byte, so the text after it would go unchecked.
	if strings.Contains(sql, "\x00") {
		return access.Facts{}, access.NotAllowed()
	}
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil {
		return access.Facts{}, access.NotAllowed()
	}
	v := visitor{fromFunctions: map[string]bool{}}
	for _, statement := range tree.GetStmts() {
		first := len(v.facts.Nodes)
		v.visit(statement.ProtoReflect())
		if len(v.facts.Nodes) == first {
			return access.Facts{}, access.NotAllowed()
		}
		v.facts.Statements = append(v.facts.Statements, v.facts.Nodes[first])
	}
	if v.refused {
		return access.Facts{}, access.NotAllowed()
	}
	return v.finish(), nil
}

type visitor struct {
	facts         access.Facts
	columns       [][2]string     // the last qualifier and the name of each qualified column
	fromFunctions map[string]bool // aliases of the functions in FROM; "" is a function without alias
	inIndex       bool            // inside the text given to hypopg_create_index
	refused       bool
}

// visit records message and everything below it, parents first.
//
// The C library writes an empty Node for a type it cannot serialize, which this walk would skip. No
// statement reaches that in v18.1.0; check it again when upgrading the library.
func (v *visitor) visit(message protoreflect.Message) {
	switch name := string(message.Descriptor().Name()); name {
	case "RawStmt", "Node": // wrappers, not nodes of the statement
	default:
		v.facts.Nodes = append(v.facts.Nodes, name)
	}
	v.record(message.Interface())
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Message() == nil:
		case field.IsList():
			for i := range value.List().Len() {
				v.visit(value.List().Get(i).Message())
			}
		default:
			v.visit(value.Message())
		}
		return true
	})
}

func (v *visitor) record(node any) {
	names := &v.facts.Names
	switch n := node.(type) {
	case *pg.FuncCall:
		name := texts(n.GetFuncname())
		v.facts.Functions = append(v.facts.Functions, name)
		if len(name) == 1 {
			names.Functions = append(names.Functions, name[0])
		}
		if len(name) > 0 && name[len(name)-1] == "hypopg_create_index" {
			v.visitIndexText(n.GetArgs())
		}
	case *pg.TypeName:
		name := texts(n.GetNames())
		v.facts.Types = append(v.facts.Types, name)
		if len(name) > 0 {
			names.Types = append(names.Types, name[len(name)-1])
		}
	case *pg.ColumnRef:
		if path := texts(n.GetFields()); len(path) > 1 {
			v.columns = append(v.columns, [2]string(path[len(path)-2:]))
		}
	case *pg.A_Indirection:
		names.ValueFields = append(names.ValueFields, texts(n.GetIndirection())...)
	case *pg.RangeFunction:
		v.fromFunctions[n.GetAlias().GetAliasname()] = true
	case *pg.ExplainStmt:
		for _, option := range n.GetOptions() {
			v.facts.ExplainOptions = append(v.facts.ExplainOptions, option.GetDefElem().GetDefname())
		}
	case *pg.RangeTableSample:
		v.facts.SamplingMethods = append(v.facts.SamplingMethods, texts(n.GetMethod()))
	case *pg.A_Expr:
		v.recordExpression(n)
	case *pg.SubLink:
		if n.GetSubLinkType() == pg.SubLinkType_ANY_SUBLINK && len(n.GetOperName()) == 0 { // x IN (SELECT ...)
			names.Operators = append(names.Operators, "=")
		}
		v.recordOperator(n.GetOperName())
	case *pg.SortBy:
		v.recordOperator(n.GetUseOp())
	case *pg.CaseExpr:
		if n.GetArg() != nil {
			names.Operators = append(names.Operators, "=")
		}
	case *pg.JoinExpr:
		if len(n.GetUsingClause()) > 0 || n.GetIsNatural() {
			names.Operators = append(names.Operators, "=")
		}
	}
}

func (v *visitor) recordExpression(n *pg.A_Expr) {
	switch n.GetKind() {
	case pg.A_Expr_Kind_AEXPR_BETWEEN, pg.A_Expr_Kind_AEXPR_NOT_BETWEEN,
		pg.A_Expr_Kind_AEXPR_BETWEEN_SYM, pg.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM:
		// The name of these is the keyword; PostgreSQL looks these operators up instead.
		v.facts.Names.Operators = append(v.facts.Names.Operators, "<", "<=", ">", ">=")
		return
	case pg.A_Expr_Kind_AEXPR_LIKE, pg.A_Expr_Kind_AEXPR_ILIKE:
		if !isText(n.GetRexpr()) {
			v.facts.LikeNotConstant = true
		}
	}
	v.recordOperator(n.GetName())
}

func (v *visitor) recordOperator(written []*pg.Node) {
	if len(written) == 0 {
		return
	}
	name := texts(written)
	v.facts.Operators = append(v.facts.Operators, name)
	if len(name) == 1 {
		v.facts.Names.Operators = append(v.facts.Names.Operators, name[0])
	}
}

// visitIndexText records the expressions in the text given to hypopg_create_index: the planner may evaluate them.
func (v *visitor) visitIndexText(args []*pg.Node) {
	// A call inside an index definition is never valid, and following it would let nested text multiply the work.
	if v.inIndex || len(args) != 1 || !isText(args[0]) {
		v.refused = true
		return
	}
	tree, err := pg.Parse(args[0].GetAConst().GetSval().GetSval(), pg.ParseDefault)
	if err != nil || len(tree.GetStmts()) == 0 {
		v.refused = true
		return
	}
	v.inIndex = true
	defer func() { v.inIndex = false }()
	for _, statement := range tree.GetStmts() {
		index := statement.GetStmt().GetIndexStmt()
		if index == nil {
			v.refused = true
			return
		}
		expressions := []*pg.Node{index.GetWhereClause()}
		for _, element := range slices.Concat(index.GetIndexParams(), index.GetIndexIncludingParams()) {
			expressions = append(expressions, element.GetIndexElem().GetExpr())
		}
		for _, expression := range expressions {
			if expression != nil {
				v.visit(expression.ProtoReflect())
			}
		}
	}
}

// finish sorts out the column names, which depend on every alias in the text, and orders the lists.
func (v *visitor) finish() access.Facts {
	names := &v.facts.Names
	for _, column := range v.columns {
		// Without an alias, PostgreSQL picks the name of the function, so any qualifier may be it.
		if v.fromFunctions[""] || v.fromFunctions[column[0]] {
			names.ValueFields = append(names.ValueFields, column[1])
		}
	}
	names.ValueFields = sorted(names.ValueFields)
	for _, column := range v.columns {
		if _, isValue := slices.BinarySearch(names.ValueFields, column[1]); !isValue {
			names.RowFields = append(names.RowFields, column[1])
		}
	}
	names.RowFields = sorted(names.RowFields)
	names.Functions = sorted(names.Functions)
	names.Operators = sorted(names.Operators)
	names.Types = sorted(names.Types)
	v.facts.Nodes = sorted(v.facts.Nodes)
	return v.facts
}

func sorted(list []string) []string {
	slices.Sort(list)
	return slices.Compact(list)
}

func isText(node *pg.Node) bool { return node.GetAConst().GetSval() != nil }

// texts returns the String nodes of a name or path, leaving out the * of a.* and array subscripts.
func texts(nodes []*pg.Node) []string {
	var out []string
	for _, node := range nodes {
		if text := node.GetString_(); text != nil {
			out = append(out, text.GetSval())
		}
	}
	return out
}
