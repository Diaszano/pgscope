package sqlparse

import (
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// Conditions implements app.Binder with a port of ConditionColumnCollector of the Python version.
func (Binder) Conditions(sql string) ([]indexing.Usage, bool, error) {
	tree, err := parse(sql)
	if err != nil {
		return nil, false, err
	}
	if len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetSelectStmt() == nil {
		return nil, false, fault.New("SQL_VALIDATION_FAILED", "The SQL text is not a single SELECT statement.", false)
	}
	statement := tree.GetStmts()[0].GetStmt().ProtoReflect()
	c := conditions{cte: map[*pg.RangeVar]bool{}, system: true}
	cteReferences(statement, map[string]bool{}, c.cte)
	c.visit(statement, false)
	return c.usages, c.system, nil
}

// conditionClauses are the clauses of a SELECT whose columns an index may serve; JOIN ... ON is found in the FROM.
var conditionClauses = map[protoreflect.Name]bool{"where_clause": true, "having_clause": true, "sort_clause": true}

type conditions struct {
	cte    map[*pg.RangeVar]bool
	scopes []scope
	usages []indexing.Usage
	system bool // no table outside pg_ and aurora_ so far
}

func (c *conditions) visit(m protoreflect.Message, collecting bool) {
	switch n := m.Interface().(type) {
	case *pg.SelectStmt:
		s := newScope(n.GetFromClause(), c.cte)
		for _, table := range s.tables {
			if !strings.HasPrefix(table, "pg_") && !strings.HasPrefix(table, "aurora_") {
				c.system = false
			}
		}
		c.scopes = append(c.scopes, s)
		each(m, func(field protoreflect.FieldDescriptor, child protoreflect.Message) {
			if field.Name() == "sort_clause" {
				child = sortKey(child.Interface().(*pg.Node), n.GetTargetList()).ProtoReflect()
			}
			c.visit(child, conditionClauses[field.Name()])
		})
		c.scopes = c.scopes[:len(c.scopes)-1]
		return
	case *pg.JoinExpr:
		each(m, func(field protoreflect.FieldDescriptor, child protoreflect.Message) {
			c.visit(child, collecting || field.Name() == "quals")
		})
		return
	case *pg.ColumnRef:
		fields := refFields(n)
		if !collecting || len(fields) == 0 || fields[len(fields)-1] == "*" {
			return
		}
		for _, table := range tablesOf(c.scopes, fields) {
			c.add(table, ident(fields[len(fields)-1]))
		}
		return
	}
	each(m, func(_ protoreflect.FieldDescriptor, child protoreflect.Message) { c.visit(child, collecting) })
}

func (c *conditions) add(table, column string) {
	i := slices.IndexFunc(c.usages, func(u indexing.Usage) bool { return u.Table == table })
	if i < 0 {
		c.usages = append(c.usages, indexing.Usage{Table: table})
		i = len(c.usages) - 1
	}
	if !slices.Contains(c.usages[i].Columns, column) {
		c.usages[i].Columns = append(c.usages[i].Columns, column)
	}
}

// sortKey ports _sort_keys: a bare ORDER BY name that is an alias of the SELECT list stands for its expression.
func sortKey(item *pg.Node, targets []*pg.Node) *pg.Node {
	fields := item.GetSortBy().GetNode().GetColumnRef().GetFields()
	if len(fields) != 1 || fields[0].GetString_() == nil {
		return item
	}
	for _, target := range targets {
		if target.GetResTarget().GetName() == fields[0].GetString_().GetSval() && target.GetResTarget().GetVal() != nil {
			return target.GetResTarget().GetVal()
		}
	}
	return item
}
