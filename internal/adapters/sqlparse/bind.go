package sqlparse

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// Binder implements app.Binder with the parser and the scanner, the way bind_params.py of the Python version does.
type Binder struct{}

func unparsed() error {
	return fault.New("SQL_VALIDATION_FAILED", "The SQL statement could not be parsed.", false)
}

func changed() error {
	return fault.New("SQL_VALIDATION_FAILED", "The SQL statement changed when its parameters were replaced.", false)
}

var keywords = map[string]bool{"LIMIT": true, "OFFSET": true, "INTERVAL": true}

// Parameters finds each $n of a single statement. like reports a LIKE or ILIKE anywhere in it.
func (Binder) Parameters(sql string) (params []plan.Parameter, like bool, err error) {
	tree, err := parse(sql)
	if err != nil || len(tree.GetStmts()) != 1 {
		return nil, false, unparsed()
	}
	tokens, err := pg.Scan(sql)
	if err != nil {
		return nil, false, unparsed()
	}
	statement := tree.GetStmts()[0].GetStmt()
	c := collector{found: map[int32]plan.Parameter{}, cte: map[*pg.RangeVar]bool{}}
	c.compare = statement.GetSelectStmt() != nil // as in the Python version, other statements are bound by their text
	if c.compare {
		cteReferences(statement.ProtoReflect(), map[string]bool{}, c.cte)
	}
	c.visit(statement.ProtoReflect())
	previous := ""
	for _, token := range tokens.GetTokens() {
		if token.GetToken() == pg.Token_PARAM {
			start, end := int(token.GetStart()), int(token.GetEnd())
			number, err := strconv.ParseInt(sql[start+1:end], 10, 32)
			if err != nil {
				return nil, false, unparsed()
			}
			p := c.found[int32(number)]
			p.Number, p.Start, p.End = int(number), start, end
			if keywords[previous] {
				p.Keyword = previous
			}
			params = append(params, p)
		}
		if t := token.GetToken(); t != pg.Token_SQL_COMMENT && t != pg.Token_C_COMMENT {
			previous = t.String()
		}
	}
	return params, c.like, nil
}

// Replace puts literals[i] in place of the i-th parameter, and refuses a text that is no longer the same statements.
// An empty literal keeps its parameter.
func (Binder) Replace(sql string, literals []string) (string, error) {
	before, err := statementKinds(sql)
	if err != nil {
		return "", err
	}
	tokens, err := pg.Scan(sql)
	if err != nil {
		return "", unparsed()
	}
	var params []*pg.ScanToken
	for _, token := range tokens.GetTokens() {
		if token.GetToken() == pg.Token_PARAM {
			params = append(params, token)
		}
	}
	if len(params) != len(literals) {
		return "", changed()
	}
	size := len(sql)
	for i, p := range params {
		size += len(literals[i]) - int(p.GetEnd()-p.GetStart())
	}
	if size > maxReplaced {
		return "", unparsed()
	}
	var out strings.Builder
	out.Grow(size)
	var spans [][2]int // where each literal lands in out
	previous := 0
	for i, p := range params {
		if literals[i] == "" {
			continue // the parameter stays in the text between this one and the next
		}
		out.WriteString(sql[previous:p.GetStart()])
		spans = append(spans, [2]int{out.Len(), out.Len() + len(literals[i])})
		out.WriteString(literals[i])
		previous = int(p.GetEnd())
	}
	out.WriteString(sql[previous:])
	after, err := statementKinds(out.String())
	if err != nil {
		return "", err
	}
	if !slices.Equal(before, after) || !constants(out.String(), spans) {
		return "", changed()
	}
	return out.String(), nil
}

const maxReplaced = 4 << 20

// constantShapes are the token sequences a literal may scan as: a string, a number, true, or a negative number in
// parentheses. Anything else, such as U&'...' or a string joined to the text before it, means another meaning.
var constantShapes = [][]pg.Token{
	{pg.Token_SCONST},
	{pg.Token_ICONST},
	{pg.Token_FCONST},
	{pg.Token_TRUE_P},
	{pg.Token_ASCII_40, pg.Token_ASCII_45, pg.Token_ICONST, pg.Token_ASCII_41},
	{pg.Token_ASCII_40, pg.Token_ASCII_45, pg.Token_FCONST, pg.Token_ASCII_41},
}

// constants reports whether each span of sql scans as exactly one constant, beginning and ending at its edges.
func constants(sql string, spans [][2]int) bool {
	tokens, err := pg.Scan(sql)
	if err != nil {
		return false
	}
	all, next := tokens.GetTokens(), 0
	for _, span := range spans {
		for next < len(all) && int(all[next].GetEnd()) <= span[0] {
			next++
		}
		var shape []pg.Token
		first := next
		for ; next < len(all) && int(all[next].GetStart()) < span[1]; next++ {
			shape = append(shape, all[next].GetToken())
		}
		if next == first || int(all[first].GetStart()) != span[0] || int(all[next-1].GetEnd()) != span[1] ||
			!slices.ContainsFunc(constantShapes, func(s []pg.Token) bool { return slices.Equal(s, shape) }) {
			return false
		}
	}
	return true
}

func parse(sql string) (*pg.ParseResult, error) {
	if strings.Contains(sql, "\x00") { // the parser stops at a zero byte
		return nil, unparsed()
	}
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil {
		return nil, unparsed()
	}
	return tree, nil
}

func statementKinds(sql string) ([]string, error) {
	tree, err := parse(sql)
	if err != nil {
		return nil, err
	}
	var kinds []string
	for _, statement := range tree.GetStmts() {
		kinds = append(kinds, fmt.Sprintf("%T", statement.GetStmt().GetNode()))
	}
	return kinds, nil
}

// each calls fn with every message right under m, and the field that holds it, in the order the fields are
// declared: protobuf-go ranges over them in an order that changes between builds.
func each(m protoreflect.Message, fn func(protoreflect.FieldDescriptor, protoreflect.Message)) {
	visit := func(field protoreflect.FieldDescriptor) {
		if field.Message() == nil || !m.Has(field) {
			return
		}
		value := m.Get(field)
		if !field.IsList() {
			fn(field, value.Message())
			return
		}
		for j := range value.List().Len() {
			fn(field, value.List().Get(j).Message())
		}
	}
	d := m.Descriptor()
	if oneofs := d.Oneofs(); oneofs.Len() == 1 && oneofs.Get(0).Fields().Len() == d.Fields().Len() {
		// pg.Node is one oneof of every node type: asking for the field that is set beats trying all of them.
		if field := m.WhichOneof(oneofs.Get(0)); field != nil {
			visit(field)
		}
		return
	}
	for i := range d.Fields().Len() {
		visit(d.Fields().Get(i))
	}
}

// cteReferences ports cte_references: it adds to refs each RangeVar that names a CTE in scope instead of a table.
func cteReferences(m protoreflect.Message, visible map[string]bool, refs map[*pg.RangeVar]bool) {
	if r, ok := m.Interface().(*pg.RangeVar); ok {
		if r.GetSchemaname() == "" && visible[r.GetRelname()] {
			refs[r] = true
		}
		return
	}
	var with *pg.WithClause
	if field := m.Descriptor().Fields().ByName("with_clause"); field != nil && m.Has(field) {
		with, _ = m.Get(field).Message().Interface().(*pg.WithClause)
	}
	if with != nil {
		visible = maps.Clone(visible)
		for _, node := range with.GetCtes() {
			if with.GetRecursive() {
				visible[node.GetCommonTableExpr().GetCtename()] = true
			}
		}
		for _, node := range with.GetCtes() {
			cte := node.GetCommonTableExpr()
			cteReferences(cte.GetCtequery().ProtoReflect(), visible, refs)
			visible[cte.GetCtename()] = true
		}
	}
	each(m, func(field protoreflect.FieldDescriptor, child protoreflect.Message) {
		if field.Name() != "with_clause" {
			cteReferences(child, visible, refs)
		}
	})
}

// scope is what one SELECT brings into scope: tables as SQL names, sorted, and the alias of each.
type scope struct {
	tables  []string
	aliases map[string]string
}

// collector ports ColumnCollector and TableAliasVisitor, for the parameters compared directly with a column.
type collector struct {
	compare bool
	cte     map[*pg.RangeVar]bool
	scopes  []scope
	found   map[int32]plan.Parameter // the first comparison of each number
	like    bool
}

func (c *collector) visit(m protoreflect.Message) {
	switch n := m.Interface().(type) {
	case *pg.SelectStmt:
		if c.compare {
			c.scopes = append(c.scopes, newScope(n.GetFromClause(), c.cte))
			defer func() { c.scopes = c.scopes[:len(c.scopes)-1] }()
		}
	case *pg.A_Expr:
		if k := n.GetKind(); k == pg.A_Expr_Kind_AEXPR_LIKE || k == pg.A_Expr_Kind_AEXPR_ILIKE {
			c.like = true
		}
		c.record(n)
	}
	each(m, func(_ protoreflect.FieldDescriptor, child protoreflect.Message) { c.visit(child) })
}

// newScope reads the tables of a FROM clause, without the subqueries, which have their own scope. The alias of a
// subquery, a function, a table function, a join or a CTE names no table, but still hides the same alias of an outer SELECT.
func newScope(from []*pg.Node, cte map[*pg.RangeVar]bool) scope {
	s := scope{aliases: map[string]string{}}
	hide := func(alias string) {
		if alias != "" {
			s.aliases[alias] = ""
		}
	}
	var walk func(protoreflect.Message)
	walk = func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg.RangeVar:
			alias := cmp.Or(n.GetAlias().GetAliasname(), n.GetRelname())
			if cte[n] {
				hide(alias)
			} else if n.GetRelname() != "" {
				table := ident(n.GetSchemaname(), n.GetRelname())
				s.tables = append(s.tables, table)
				s.aliases[alias] = table
			}
			return
		case *pg.RangeSubselect:
			hide(n.GetAlias().GetAliasname())
			return
		case *pg.RangeFunction:
			hide(n.GetAlias().GetAliasname())
			return
		case *pg.RangeTableFunc:
			hide(n.GetAlias().GetAliasname())
			return
		case *pg.JsonTable:
			hide(n.GetAlias().GetAliasname())
			return
		case *pg.JoinExpr:
			hide(n.GetAlias().GetAliasname())
			hide(n.GetJoinUsingAlias().GetAliasname())
		case *pg.SelectStmt:
			return
		}
		each(m, func(_ protoreflect.FieldDescriptor, child protoreflect.Message) { walk(child) })
	}
	for _, node := range from {
		walk(node.ProtoReflect())
	}
	slices.Sort(s.tables)
	s.tables = slices.Compact(s.tables)
	return s
}

var plainOperators = []string{"=", "<>", "<", ">", "<=", ">="}

// record ports ColumnCollector.visit_A_Expr.
func (c *collector) record(n *pg.A_Expr) {
	if len(c.scopes) == 0 {
		return
	}
	column, value := n.GetLexpr(), n.GetRexpr()
	var comparison string
	switch n.GetKind() {
	case pg.A_Expr_Kind_AEXPR_OP:
		name := texts(n.GetName())
		if len(name) == 0 || !slices.Contains(plainOperators, name[len(name)-1]) {
			return
		}
		comparison = name[len(name)-1]
		if column.GetColumnRef() == nil {
			column, value = value, column
		}
	case pg.A_Expr_Kind_AEXPR_BETWEEN, pg.A_Expr_Kind_AEXPR_NOT_BETWEEN,
		pg.A_Expr_Kind_AEXPR_BETWEEN_SYM, pg.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM:
		comparison = "between"
	case pg.A_Expr_Kind_AEXPR_IN:
		comparison = "="
	case pg.A_Expr_Kind_AEXPR_LIKE, pg.A_Expr_Kind_AEXPR_ILIKE:
		comparison = "like"
	case pg.A_Expr_Kind_AEXPR_OP_ANY, pg.A_Expr_Kind_AEXPR_OP_ALL:
		comparison = "any"
	default:
		return
	}
	ref := column.GetColumnRef()
	if ref == nil {
		return
	}
	fields := refFields(ref)
	items := []*pg.Node{value}
	if list := value.GetList(); list != nil {
		items = list.GetItems()
	}
	for i, item := range items {
		for item.GetTypeCast() != nil {
			item = item.GetTypeCast().GetArg()
		}
		number := item.GetParamRef().GetNumber()
		if _, seen := c.found[number]; item.GetParamRef() == nil || seen {
			continue
		}
		bound := comparison
		if bound == "between" {
			bound = []string{"lower", "upper"}[min(i, 1)]
		}
		c.found[number] = plan.Parameter{Tables: tablesOf(c.scopes, fields), Column: ident(fields[len(fields)-1]), Comparison: bound}
	}
}

// refFields gives the names of a column reference, with "*" for a star.
func refFields(ref *pg.ColumnRef) []string {
	var fields []string
	for _, field := range ref.GetFields() {
		if s := field.GetString_(); s != nil {
			fields = append(fields, s.GetSval())
		} else {
			fields = append(fields, "*")
		}
	}
	return fields
}

// tablesOf ports _tables_of: the tables a column may belong to. A column without qualifier goes to every table in
// scope; the statistics are read from the first one that has it.
func tablesOf(scopes []scope, fields []string) []string {
	if len(fields) == 1 {
		return scopes[len(scopes)-1].tables
	}
	for _, s := range slices.Backward(scopes) {
		if table := ident(fields[0], fields[1]); len(fields) == 3 && slices.Contains(s.tables, table) {
			return []string{table}
		}
		if table, ok := s.aliases[fields[len(fields)-2]]; ok {
			if table == "" {
				return nil
			}
			return []string{table}
		}
	}
	return nil
}

// ident ports sql_name: it joins name parts into a SQL name, each quoted only when PostgreSQL needs it.
func ident(parts ...string) string {
	var quoted []string
	for _, part := range parts {
		switch {
		case part == "":
		case plain(part):
			quoted = append(quoted, part)
		default:
			quoted = append(quoted, `"`+strings.ReplaceAll(part, `"`, `""`)+`"`)
		}
	}
	return strings.Join(quoted, ".")
}

// plain reports a lowercase name that is no keyword, or only one that can still name a table or a column.
func plain(name string) bool {
	for i, r := range name {
		first := r >= 'a' && r <= 'z' || r == '_'
		if !first && (i == 0 || (r < '0' || r > '9') && r != '$') {
			return false
		}
	}
	tokens, err := pg.Scan(name)
	if err != nil || len(tokens.GetTokens()) != 1 {
		return false
	}
	kind := tokens.GetTokens()[0].GetKeywordKind()
	return kind == pg.KeywordKind_NO_KEYWORD || kind == pg.KeywordKind_UNRESERVED_KEYWORD
}
