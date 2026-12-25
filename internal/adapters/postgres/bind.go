package postgres

import (
	"context"
	"strings"

	"github.com/Diaszano/pgscope/internal/domain/plan"
)

// columnStatsSQL is the query of _get_column_statistics of the Python version. The arrays of pg_stats are anyarray,
// which only their text turns into text[].
const columnStatsSQL = `SELECT c.data_type::text, s.most_common_vals::text::text[], s.most_common_freqs::float8[],
       s.histogram_bounds::text::text[]
FROM pg_catalog.pg_class AS t
JOIN pg_catalog.pg_namespace AS n ON n.oid = t.relnamespace
JOIN information_schema.columns AS c ON c.table_schema::text = n.nspname::text AND c.table_name::text = t.relname::text
LEFT JOIN pg_catalog.pg_stats AS s ON s.schemaname = n.nspname AND s.tablename = t.relname AND s.attname::text = c.column_name::text
WHERE t.oid = pg_catalog.to_regclass($1::text) AND c.column_name::text = $2::text`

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

// ColumnStats implements app.Session.
func (s session) ColumnStats(ctx context.Context, table, column string) (*plan.ColumnStats, error) {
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
