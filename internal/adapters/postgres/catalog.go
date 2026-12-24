package postgres

import (
	"context"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/catalog"
)

// Catalog reads the catalog of PostgreSQL. It implements app.CatalogReader.
//
// Text columns are cast with ::text because pgx does not know the domains of information_schema. A column
// of any other type is an error, never an empty value.
type Catalog struct{}

const (
	schemasSQL = `SELECT s.schema_name::text, s.schema_owner::text,
       CASE WHEN s.schema_name LIKE 'pg\_%' THEN 'System Schema'
            WHEN s.schema_name = 'information_schema' THEN 'System Information Schema'
            ELSE 'User Schema' END AS schema_type
FROM information_schema.schemata AS s
ORDER BY schema_type, s.schema_name`

	relationsSQL = `SELECT t.table_schema::text, t.table_name::text, t.table_type::text
FROM information_schema.tables AS t
WHERE t.table_schema = $1::text AND t.table_type = $2
ORDER BY t.table_name`

	sequencesSQL = `SELECT q.sequence_schema::text, q.sequence_name::text, q.data_type::text
FROM information_schema.sequences AS q
WHERE q.sequence_schema = $1::text
ORDER BY q.sequence_name`

	extensionsSQL = `SELECT e.extname::text, e.extversion::text, e.extrelocatable
FROM pg_catalog.pg_extension AS e
ORDER BY e.extname`

	// Not information_schema.columns: it hides the columns the role cannot read, next to constraints and indexes
	// that show everything. A relation is visible when the role has any privilege on it, as in list_objects.
	// A relation without columns gives one row with a NULL name; no rows means missing or not visible.
	columnsSQL = `SELECT a.attname::text,
       CASE WHEN b.typelem <> 0 AND b.typlen = -1 THEN 'ARRAY'
            WHEN b.typnamespace = 'pg_catalog'::pg_catalog.regnamespace THEN pg_catalog.format_type(b.oid, NULL)
            ELSE 'USER-DEFINED' END,
       CASE WHEN a.attnotnull OR (t.typtype = 'd' AND t.typnotnull) THEN 'NO' ELSE 'YES' END,
       CASE WHEN a.attgenerated = '' THEN pg_catalog.pg_get_expr(d.adbin, d.adrelid) END
FROM pg_catalog.pg_class AS r
JOIN pg_catalog.pg_namespace AS n ON n.oid = r.relnamespace
LEFT JOIN pg_catalog.pg_attribute AS a ON a.attrelid = r.oid AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_catalog.pg_type AS t ON t.oid = a.atttypid
LEFT JOIN pg_catalog.pg_type AS b ON b.oid = CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE t.oid END
LEFT JOIN pg_catalog.pg_attrdef AS d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE n.nspname = $1::text AND r.relname = $2::text AND r.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND (pg_catalog.pg_has_role(r.relowner, 'USAGE')
       OR pg_catalog.has_table_privilege(r.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
       OR pg_catalog.has_any_column_privilege(r.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))
ORDER BY a.attnum`

	// Not information_schema.table_constraints: it hides every constraint from a role that only has SELECT.
	constraintsSQL = `SELECT c.conname::text,
       CASE c.contype WHEN 'c' THEN 'CHECK' WHEN 'f' THEN 'FOREIGN KEY' WHEN 'p' THEN 'PRIMARY KEY'
                      WHEN 'u' THEN 'UNIQUE' ELSE 'EXCLUDE' END,
       a.attname::text
FROM pg_catalog.pg_constraint AS c
JOIN pg_catalog.pg_class AS r ON r.oid = c.conrelid
JOIN pg_catalog.pg_namespace AS n ON n.oid = r.relnamespace
LEFT JOIN LATERAL pg_catalog.unnest(c.conkey) WITH ORDINALITY AS k(num, pos) ON true
LEFT JOIN pg_catalog.pg_attribute AS a ON a.attrelid = c.conrelid AND a.attnum = k.num
WHERE n.nspname = $1::text AND r.relname = $2::text AND c.contype IN ('c', 'f', 'p', 'u', 'x')
ORDER BY c.conname, k.pos`

	indexesSQL = `SELECT i.indexname::text, i.indexdef::text
FROM pg_catalog.pg_indexes AS i
WHERE i.schemaname = $1::text AND i.tablename = $2::text
ORDER BY i.indexname`

	sequenceSQL = `SELECT q.data_type::text, q.start_value::text, q.increment::text
FROM information_schema.sequences AS q
WHERE q.sequence_schema = $1::text AND q.sequence_name = $2::text`

	extensionSQL = `SELECT e.extname::text, e.extversion::text, e.extrelocatable
FROM pg_catalog.pg_extension AS e
WHERE e.extname = $1::text`
)

var errUnreadable = errSQL("The result has a value that cannot be read.")

// text reads a text column; nullable ones use optional.
func text(v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", errUnreadable
	}
	return s, nil
}

func optional(v any) (*string, error) {
	if v == nil {
		return nil, nil
	}
	s, err := text(v)
	return &s, err
}

// texts reads the first n columns of a row as text.
func texts(row []any, n int) ([]string, error) {
	if len(row) != n {
		return nil, errUnreadable
	}
	out := make([]string, n)
	for i, v := range row {
		s, err := text(v)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

func (Catalog) Schemas(ctx context.Context, s app.Session) ([]catalog.Schema, error) {
	res, err := s.Query(ctx, schemasSQL)
	if err != nil {
		return nil, err
	}
	out := make([]catalog.Schema, 0, len(res.Rows))
	for _, row := range res.Rows {
		v, err := texts(row, 3)
		if err != nil {
			return nil, err
		}
		out = append(out, catalog.Schema{Name: v[0], Owner: v[1], Type: v[2]})
	}
	return out, nil
}

func (Catalog) Objects(ctx context.Context, s app.Session, schema string, t catalog.ObjectType) ([]catalog.Object, error) {
	var sql string
	var args []any
	switch t {
	case catalog.TypeTable:
		sql, args = relationsSQL, []any{schema, "BASE TABLE"}
	case catalog.TypeView:
		sql, args = relationsSQL, []any{schema, "VIEW"}
	case catalog.TypeSequence:
		sql, args = sequencesSQL, []any{schema}
	default:
		sql = extensionsSQL
	}
	res, err := s.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out := make([]catalog.Object, 0, len(res.Rows))
	for _, row := range res.Rows {
		o, err := object(t, row)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// object reads one row of relationsSQL, sequencesSQL or extensionsSQL.
func object(t catalog.ObjectType, row []any) (catalog.Object, error) {
	if t == catalog.TypeExtension {
		if len(row) != 3 {
			return catalog.Object{}, errUnreadable
		}
		name, err := text(row[0])
		if err != nil {
			return catalog.Object{}, err
		}
		version, err := text(row[1])
		if err != nil {
			return catalog.Object{}, err
		}
		relocatable, ok := row[2].(bool)
		if !ok {
			return catalog.Object{}, errUnreadable
		}
		return catalog.Object{Name: name, Version: version, Relocatable: &relocatable}, nil
	}
	v, err := texts(row, 3)
	if err != nil {
		return catalog.Object{}, err
	}
	if t == catalog.TypeSequence {
		return catalog.Object{Schema: v[0], Name: v[1], DataType: v[2]}, nil
	}
	return catalog.Object{Schema: v[0], Name: v[1], Type: v[2]}, nil
}

func (Catalog) Details(ctx context.Context, s app.Session, schema, name string, t catalog.ObjectType) (*catalog.Details, error) {
	d := &catalog.Details{Schema: schema, Name: name, Type: t}
	switch t {
	case catalog.TypeSequence:
		res, err := s.Query(ctx, sequenceSQL, schema, name)
		if err != nil || len(res.Rows) == 0 {
			return nil, err
		}
		v, err := texts(res.Rows[0], 3)
		if err != nil {
			return nil, err
		}
		d.Sequence = &catalog.Sequence{DataType: v[0], StartValue: v[1], Increment: v[2]}
	case catalog.TypeExtension:
		res, err := s.Query(ctx, extensionSQL, name)
		if err != nil || len(res.Rows) == 0 {
			return nil, err
		}
		o, err := object(t, res.Rows[0])
		if err != nil {
			return nil, err
		}
		d.Extension = &o
	default:
		r, err := relation(ctx, s, schema, name)
		if err != nil || r == nil {
			return nil, err
		}
		d.Relation = r
	}
	return d, nil
}

// relation returns nil when the table or view is missing or not visible to the role.
func relation(ctx context.Context, s app.Session, schema, name string) (*catalog.Relation, error) {
	r := &catalog.Relation{Columns: []catalog.Column{}, Constraints: []catalog.Constraint{}, Indexes: []catalog.Index{}}
	res, err := s.Query(ctx, columnsSQL, schema, name)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, nil
	}
	for _, row := range res.Rows {
		if len(row) != 4 {
			return nil, errUnreadable
		}
		if row[0] == nil { // a relation without columns
			continue
		}
		v, err := texts(row[:3], 3)
		if err != nil {
			return nil, err
		}
		def, err := optional(row[3])
		if err != nil {
			return nil, err
		}
		r.Columns = append(r.Columns, catalog.Column{Name: v[0], DataType: v[1], IsNullable: v[2], Default: def})
	}
	if res, err = s.Query(ctx, constraintsSQL, schema, name); err != nil {
		return nil, err
	}
	for _, row := range res.Rows { // one row per column, grouped by name
		if len(row) != 3 {
			return nil, errUnreadable
		}
		v, err := texts(row[:2], 2)
		if err != nil {
			return nil, err
		}
		column, err := optional(row[2])
		if err != nil {
			return nil, err
		}
		if n := len(r.Constraints); n == 0 || r.Constraints[n-1].Name != v[0] {
			r.Constraints = append(r.Constraints, catalog.Constraint{Name: v[0], Type: v[1], Columns: []string{}})
		}
		if column != nil {
			last := &r.Constraints[len(r.Constraints)-1]
			last.Columns = append(last.Columns, *column)
		}
	}
	if res, err = s.Query(ctx, indexesSQL, schema, name); err != nil {
		return nil, err
	}
	for _, row := range res.Rows {
		v, err := texts(row, 2)
		if err != nil {
			return nil, err
		}
		r.Indexes = append(r.Indexes, catalog.Index{Name: v[0], Definition: v[1]})
	}
	return r, nil
}
