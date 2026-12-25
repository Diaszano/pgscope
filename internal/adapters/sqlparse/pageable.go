package sqlparse

import (
	"errors"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Diaszano/pgscope/internal/app"
)

var errNotPageable = errors.New("not pageable")

// pageableNodes are the only nodes a paginated SELECT may hold, as in the Python version: no function, cast,
// subquery or parameter. Node and List only wrap others.
var pageableNodes = map[string]bool{
	"Node": true, "List": true, "SelectStmt": true, "ResTarget": true, "RangeVar": true, "Alias": true, "ColumnRef": true,
	"String": true, "A_Star": true, "SortBy": true, "A_Expr": true, "A_Const": true, "Integer": true, "Float": true,
	"Boolean": true, "BoolExpr": true, "NullTest": true, "BooleanTest": true,
}

// Paginator implements app.Paginator with the rules of eligibility.py and planner.py of the Python version.
type Paginator struct{}

// Pageable accepts one SELECT of one table, ordered by one column that it projects, without aliases.
func (Paginator) Pageable(sql string) (app.Pageable, error) {
	tree, s, err := parseSelect(sql)
	if err != nil {
		return app.Pageable{}, err
	}
	from := s.GetFromClause()
	if len(s.GetDistinctClause()) > 0 || s.GetIntoClause() != nil || len(s.GetGroupClause()) > 0 || s.GetGroupDistinct() ||
		s.GetHavingClause() != nil || len(s.GetWindowClause()) > 0 || len(s.GetValuesLists()) > 0 || s.GetLimitOffset() != nil ||
		s.GetLimitCount() != nil || len(s.GetLockingClause()) > 0 || s.GetWithClause() != nil || s.GetOp() != pg.SetOperation_SETOP_NONE ||
		len(from) != 1 || from[0].GetRangeVar() == nil || len(s.GetSortClause()) != 1 || !allowed(s.ProtoReflect()) {
		return app.Pageable{}, errNotPageable
	}
	relation := from[0].GetRangeVar()
	order := s.GetSortClause()[0].GetSortBy()
	key, ok := columnName(order.GetNode(), relation)
	if relation.GetCatalogname() != "" || len(relation.GetAlias().GetColnames()) > 0 || !ok ||
		order.GetSortbyDir() == pg.SortByDir_SORTBY_USING || order.GetSortbyNulls() != pg.SortByNulls_SORTBY_NULLS_DEFAULT {
		return app.Pageable{}, errNotPageable
	}
	projected := false
	for _, target := range s.GetTargetList() {
		t := target.GetResTarget()
		name, named := columnName(t.GetVal(), relation)
		star := len(t.GetVal().GetColumnRef().GetFields()) == 1 && t.GetVal().GetColumnRef().GetFields()[0].GetAStar() != nil
		if t.GetName() != "" || (!named && !star) {
			return app.Pageable{}, errNotPageable
		}
		projected = projected || star || name == key
	}
	if !projected {
		return app.Pageable{}, errNotPageable
	}
	text, err := pg.Deparse(tree)
	if err != nil {
		return app.Pageable{}, errNotPageable
	}
	return app.Pageable{
		SQL: text, Schema: relation.GetSchemaname(), Table: relation.GetRelname(), Key: key,
		Desc: order.GetSortbyDir() == pg.SortByDir_SORTBY_DESC,
	}, nil
}

// Page rewrites the tree of p.SQL, never its text: values only go in arguments, and the comparison names the
// operator of pg_catalog, so that search_path cannot pick another.
func (Paginator) Page(p app.Pageable, limit, offset int, after *string) (string, []any, error) {
	tree, s, err := parseSelect(p.SQL)
	if err != nil {
		return "", nil, err
	}
	var args []any
	param := func(v any) *pg.Node {
		args = append(args, v)
		return pg.MakeParamRefNode(int32(len(args)), 0) //nolint:gosec // at most three arguments
	}
	if after != nil {
		operator := ">"
		if p.Desc {
			operator = "<"
		}
		key := s.GetSortClause()[0].GetSortBy().GetNode()
		comparison := pg.MakeAExprNode(pg.A_Expr_Kind_AEXPR_OP, []*pg.Node{pg.MakeStrNode("pg_catalog"), pg.MakeStrNode(operator)}, key, param(*after), 0)
		if s.WhereClause != nil {
			comparison = pg.MakeBoolExprNode(pg.BoolExprType_AND_EXPR, []*pg.Node{s.WhereClause, comparison}, 0)
		}
		s.WhereClause = comparison
	}
	s.LimitCount, s.LimitOption = param(limit), pg.LimitOption_LIMIT_OPTION_COUNT
	if offset > 0 {
		s.LimitOffset = param(offset)
	}
	text, err := pg.Deparse(tree)
	return text, args, err
}

func parseSelect(sql string) (*pg.ParseResult, *pg.SelectStmt, error) {
	if strings.Contains(sql, "\x00") { // the parser stops at a zero byte
		return nil, nil, errNotPageable
	}
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetSelectStmt() == nil {
		return nil, nil, errNotPageable
	}
	return tree, tree.GetStmts()[0].GetStmt().GetSelectStmt(), nil
}

// allowed reports whether message and everything below it are pageableNodes.
func allowed(message protoreflect.Message) bool {
	ok := pageableNodes[string(message.Descriptor().Name())]
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Message() == nil:
		case field.IsList():
			for i := 0; ok && i < value.List().Len(); i++ {
				ok = allowed(value.List().Get(i).Message())
			}
		default:
			ok = allowed(value.Message())
		}
		return ok
	})
	return ok
}

// columnName returns the name of a column of relation written as c, r.c, or s.t.c without alias.
func columnName(node *pg.Node, relation *pg.RangeVar) (string, bool) {
	var names []string
	for _, field := range node.GetColumnRef().GetFields() {
		if field.GetString_() == nil {
			return "", false
		}
		names = append(names, field.GetString_().GetSval())
	}
	qualifier := relation.GetRelname()
	if relation.GetAlias() != nil {
		qualifier = relation.GetAlias().GetAliasname()
	}
	switch {
	case len(names) == 1, len(names) == 2 && names[0] == qualifier,
		relation.GetAlias() == nil && len(names) == 3 && names[0] == relation.GetSchemaname() && names[1] == relation.GetRelname():
		return names[len(names)-1], true
	}
	return "", false
}
