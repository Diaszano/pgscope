package sqlparse

import (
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
	c := conditions{cte: map[*pg.RangeVar]bool{}, system: true, at: map[string]int{}, seen: map[[2]string]bool{}, names: map[string]string{}}
	cteReferences(statement, map[string]bool{}, c.cte)
	c.visit(statement, false)
	if c.pairs > maxPairs {
		return nil, false, fault.New("SQL_VALIDATION_FAILED", "The SQL text is too complex to analyze.", false)
	}
	return c.usages, c.system, nil
}

// maxPairs bounds the (table, column) pairs a statement may name, counted with repeats: a bare column goes to
// every table in scope, so 1 MiB of conditions over 1,000 tables would otherwise be hundreds of millions.
const maxPairs = 1_000_000

// conditionClauses are the clauses of a SELECT whose columns an index may serve; JOIN ... ON is found in the FROM.
var conditionClauses = map[protoreflect.Name]bool{"where_clause": true, "having_clause": true, "sort_clause": true}

type conditions struct {
	cte    map[*pg.RangeVar]bool
	scopes []scope
	usages []indexing.Usage
	at     map[string]int     // the index of each table in usages
	seen   map[[2]string]bool // the (table, column) pairs in usages
	names  map[string]string  // ident of each column name
	pairs  int                // pairs named so far, with repeats
	system bool               // no table outside pg_ and aurora_ so far
}

func (c *conditions) visit(m protoreflect.Message, collecting bool) {
	switch n := m.Interface().(type) {
	case *pg.RangeVar:
		// As in _is_analyzable_stmt, every RangeVar counts, the name of a CTE included.
		if table := ident(n.GetSchemaname(), n.GetRelname()); table != "" && !strings.HasPrefix(table, "pg_") && !strings.HasPrefix(table, "aurora_") {
			c.system = false
		}
		return
	case *pg.SelectStmt:
		c.scopes = append(c.scopes, newScope(n.GetFromClause(), c.cte))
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
		if !collecting || len(fields) == 0 || fields[len(fields)-1] == "*" || c.pairs > maxPairs {
			return
		}
		tables := tablesOf(c.scopes, fields)
		if c.pairs += len(tables); c.pairs > maxPairs {
			return
		}
		name, ok := c.names[fields[len(fields)-1]]
		if !ok {
			name = ident(fields[len(fields)-1])
			c.names[fields[len(fields)-1]] = name
		}
		for _, table := range tables {
			c.add(table, name)
		}
		return
	}
	each(m, func(_ protoreflect.FieldDescriptor, child protoreflect.Message) { c.visit(child, collecting) })
}

func (c *conditions) add(table, column string) {
	if c.seen[[2]string{table, column}] {
		return
	}
	c.seen[[2]string{table, column}] = true
	i, ok := c.at[table]
	if !ok {
		i = len(c.usages)
		c.at[table] = i
		c.usages = append(c.usages, indexing.Usage{Table: table})
	}
	c.usages[i].Columns = append(c.usages[i].Columns, column)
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
