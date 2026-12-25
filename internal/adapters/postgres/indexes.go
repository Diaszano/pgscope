package postgres

import (
	"context"
	"fmt"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// Indexes reads what the index analysis needs. It implements app.IndexReader.
type Indexes struct{}

const (
	// The filters of _get_query_stats_direct, without the statements of other roles that the role may not read, whose
	// text is <insufficient privilege> and queryid NULL, nor texts over the 1 MiB a client may send. %s is the
	// quoted schema of the extension.
	statementsSQL = `SELECT query, total_exec_time::float8
FROM %s.pg_stat_statements` + currentDatabase + `
  AND queryid IS NOT NULL AND calls >= $1 AND total_exec_time / calls >= $2 AND pg_catalog.octet_length(query) <= 1048576
ORDER BY total_exec_time DESC
LIMIT $3`

	analyzedSQL = `SELECT max(greatest(last_analyze, last_autoanalyze)) IS NOT NULL FROM pg_catalog.pg_stat_user_tables`

	// Visible as in list_objects: the role has any privilege on the relation.
	relationSQL = `SELECT pg_catalog.pg_total_relation_size(r.oid), r.reltuples::float8
FROM pg_catalog.pg_class AS r
WHERE r.oid = pg_catalog.to_regclass($1::text) AND r.relkind IN ('r', 'p', 'm')
  AND (pg_catalog.pg_has_role(r.relowner, 'USAGE')
       OR pg_catalog.has_table_privilege(r.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
       OR pg_catalog.has_any_column_privilege(r.oid, 'SELECT, INSERT, UPDATE, REFERENCES'))`

	// sqlName gives a column the name the caller wrote ($3), so that the two compare equal even where the keywords
	// of the parser and of the server differ; any other is quoted as quote_ident does, as the parser would.
	sqlName = `COALESCE(($3::text[])[pg_catalog.array_position($2::text[], a.attname::text)], pg_catalog.quote_ident(a.attname))`

	// pg_attribute, not information_schema.columns, which hides the columns of materialized views. The stats of a
	// partitioned table are those of its partitions; a plain table has only its own. A domain counts as its base
	// type, and its typmod is the length + 4, or -1 without a limit.
	tableColumnsSQL = `SELECT ` + sqlName + `, COALESCE(s.avg_width, 0), s.attname IS NOT NULL,
       b.oid = 'pg_catalog.text'::pg_catalog.regtype
       OR b.oid IN ('pg_catalog.varchar'::pg_catalog.regtype, 'pg_catalog.bpchar'::pg_catalog.regtype)
          AND NOT (CASE WHEN y.typtype = 'd' THEN y.typtypmod ELSE a.atttypmod END) BETWEEN 0 AND 104
FROM pg_catalog.pg_class AS r
JOIN pg_catalog.pg_namespace AS n ON n.oid = r.relnamespace
JOIN pg_catalog.pg_attribute AS a ON a.attrelid = r.oid AND a.attnum > 0 AND NOT a.attisdropped
JOIN pg_catalog.pg_type AS y ON y.oid = a.atttypid
JOIN pg_catalog.pg_type AS b ON b.oid = CASE WHEN y.typtype = 'd' THEN y.typbasetype ELSE y.oid END
LEFT JOIN pg_catalog.pg_stats AS s ON s.schemaname = n.nspname AND s.tablename = r.relname AND s.attname = a.attname
     AND s.inherited = (r.relkind = 'p')
WHERE r.oid = pg_catalog.to_regclass($1::text) AND a.attname = ANY($2::text[])
  AND pg_catalog.has_column_privilege(r.oid, a.attnum, 'SELECT, INSERT, UPDATE, REFERENCES')`

	// One row per key column, in the order of indkey; INCLUDE columns come after indnkeyatts. An invalid index is
	// not used by the planner, and one with a column the role cannot read is left out whole, which neither names
	// the column nor passes the rest for another index.
	existingSQL = `SELECT c.relname::text, am.amname::text, ` + sqlName + `
FROM pg_catalog.pg_index AS i
JOIN pg_catalog.pg_class AS c ON c.oid = i.indexrelid
JOIN pg_catalog.pg_am AS am ON am.oid = c.relam
CROSS JOIN LATERAL pg_catalog.unnest(i.indkey) WITH ORDINALITY AS k(num, pos)
JOIN pg_catalog.pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = k.num
WHERE i.indrelid = pg_catalog.to_regclass($1::text) AND i.indpred IS NULL AND i.indexprs IS NULL
  AND i.indisvalid AND i.indislive AND k.pos <= i.indnkeyatts
  AND NOT EXISTS (SELECT FROM pg_catalog.unnest(i.indkey[0:i.indnkeyatts - 1]) AS u(num)
                  WHERE NOT pg_catalog.has_column_privilege(i.indrelid, u.num, 'SELECT, INSERT, UPDATE, REFERENCES'))
ORDER BY c.relname, k.pos`
)

func (Indexes) Statements(ctx context.Context, s app.Session) ([]app.Statement, error) {
	schema, err := statementsSchema(ctx, s)
	if err != nil {
		return nil, err
	}
	res, err := s.Query(ctx, fmt.Sprintf(statementsSQL, schema), 50, 5.0, 100)
	if err != nil {
		return nil, err
	}
	out := make([]app.Statement, 0, len(res.Rows))
	for _, row := range res.Rows {
		if len(row) != 2 {
			return nil, errUnreadable
		}
		sql, err := text(row[0])
		weight, ok := row[1].(float64)
		if err != nil || !ok {
			return nil, errUnreadable
		}
		out = append(out, app.Statement{SQL: sql, Weight: weight})
	}
	return out, nil
}

func (Indexes) Analyzed(ctx context.Context, s app.Session) (bool, error) {
	res, err := s.Query(ctx, analyzedSQL)
	if err != nil {
		return false, err
	}
	if len(res.Rows) != 1 || len(res.Rows[0]) != 1 {
		return false, errUnreadable
	}
	analyzed, ok := res.Rows[0][0].(bool)
	if !ok {
		return false, errUnreadable
	}
	return analyzed, nil
}

func (Indexes) Table(ctx context.Context, s app.Session, table string, columns []string) (*indexing.Table, error) {
	var res app.Result
	err := s.Savepoint(ctx, func() (err error) {
		res, err = s.Query(ctx, relationSQL, table)
		return err
	})
	if denied(err) { // a schema without USAGE, which to_regclass refuses instead of finding nothing
		return nil, nil
	}
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	row := res.Rows[0]
	if len(row) != 2 {
		return nil, errUnreadable
	}
	size, sizeOK := row[0].(int64)
	rows, rowsOK := row[1].(float64)
	if !sizeOK || !rowsOK {
		return nil, errUnreadable
	}
	t := &indexing.Table{Size: size, Rows: rows, Columns: map[string]indexing.Column{}}
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = unquote(c)
	}
	if res, err = s.Query(ctx, tableColumnsSQL, table, names, columns); err != nil {
		return nil, err
	}
	for _, row := range res.Rows {
		if len(row) != 4 {
			return nil, errUnreadable
		}
		name, err := text(row[0])
		width, widthOK := row[1].(int32)
		measured, measuredOK := row[2].(bool)
		long, longOK := row[3].(bool)
		if err != nil || !widthOK || !measuredOK || !longOK {
			return nil, errUnreadable
		}
		t.Columns[name] = indexing.Column{Width: int(width), Measured: measured, Text: long}
	}
	if res, err = s.Query(ctx, existingSQL, table, names, columns); err != nil {
		return nil, err
	}
	last := ""
	for _, row := range res.Rows { // grouped by index
		v, err := texts(row, 3)
		if err != nil {
			return nil, err
		}
		if len(t.Existing) == 0 || v[0] != last {
			t.Existing = append(t.Existing, indexing.Existing{Method: v[1]})
			last = v[0]
		}
		e := &t.Existing[len(t.Existing)-1]
		e.Columns = append(e.Columns, v[2])
	}
	return t, nil
}
