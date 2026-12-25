package postgres

import (
	"context"
	"strings"

	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// columnStatsSQL is the query of _get_column_statistics of the Python version, by pg_attribute, which unlike
// information_schema.columns has the columns of materialized views. The type is format_type of the base type: the
// data_type of information_schema, except for arrays (integer[], not ARRAY), enums and other types of users (their
// name, not USER-DEFINED) and a domain over a domain (the inner domain). The arrays of pg_stats are anyarray, which
// only their text turns into text[].
const columnStatsSQL = `SELECT pg_catalog.format_type(COALESCE(NULLIF(y.typbasetype, 0), a.atttypid), NULL),
       s.most_common_vals::text::text[], s.most_common_freqs::float8[], s.histogram_bounds::text::text[]
FROM pg_catalog.pg_class AS t
JOIN pg_catalog.pg_namespace AS n ON n.oid = t.relnamespace
JOIN pg_catalog.pg_attribute AS a ON a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped
JOIN pg_catalog.pg_type AS y ON y.oid = a.atttypid
LEFT JOIN pg_catalog.pg_stats AS s ON s.schemaname = n.nspname AND s.tablename = t.relname AND s.attname = a.attname
     AND s.inherited = (t.relkind = 'p')
WHERE t.oid = pg_catalog.to_regclass($1::text) AND t.relkind IN ('r', 'p', 'v', 'm', 'f') AND a.attname = $2::text
  AND pg_catalog.has_column_privilege(t.oid, a.attnum, 'SELECT, INSERT, UPDATE, REFERENCES')`

// Describe implements app.Session. The server parses and plans the statement to name its parameters; nothing runs.
func (s session) Describe(ctx context.Context, sql string) ([]string, error) {
	d, err := s.conn.Conn().PgConn().Prepare(ctx, "", sql, nil)
	if err != nil {
		return nil, publicError(ctx, err)
	}
	types := s.conn.Conn().TypeMap()
	names := make([]string, len(d.ParamOIDs))
	for i, oid := range d.ParamOIDs {
		if t, ok := types.TypeForOID(oid); ok {
			names[i] = t.Name
		}
	}
	return names, nil
}

// ColumnStats implements app.Session. A table in a schema without USAGE is not found: to_regclass refuses it,
// and the savepoint keeps the transaction going.
func (s session) ColumnStats(ctx context.Context, table, column string) (stats *plan.ColumnStats, err error) {
	err = s.Savepoint(ctx, func() error {
		stats, err = s.columnStats(ctx, table, column)
		return err
	})
	if denied(err) {
		return nil, nil
	}
	return stats, err
}

func (s session) columnStats(ctx context.Context, table, column string) (*plan.ColumnStats, error) {
	rows, err := s.conn.Query(ctx, columnStatsSQL, table, unquote(column))
	if err != nil {
		return nil, publicError(ctx, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, publicError(ctx, err)
		}
		return nil, nil // the table has no such column, or the role cannot see it
	}
	var stats plan.ColumnStats
	if err := rows.Scan(&stats.DataType, &stats.CommonValues, &stats.CommonFreqs, &stats.HistogramBounds); err != nil {
		return nil, errUnreadable
	}
	return &stats, nil
}

// unquote turns the quoted name the parser gives back into the name in the catalog.
func unquote(name string) string {
	if len(name) >= 2 && name[0] == '"' && name[len(name)-1] == '"' {
		return strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
	}
	return name
}
