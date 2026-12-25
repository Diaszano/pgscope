package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// uniqueKeySQL is the query of eligibility.py in the Python version, v0.12.3: keep its rules when changing it.
// The table is found by name instead of to_regclass, so that no name is quoted into a text.
const uniqueKeySQL = `
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_class AS c
    JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
    JOIN pg_catalog.pg_attribute AS a ON a.attrelid = c.oid
    JOIN pg_catalog.pg_index AS i ON i.indrelid = c.oid AND i.indkey[0] = a.attnum
    JOIN pg_catalog.pg_opclass AS o ON o.oid = i.indclass[0]
    JOIN pg_catalog.pg_am AS m ON m.oid = o.opcmethod
    WHERE c.relname = @table
        AND (CASE WHEN @schema::pg_catalog.text = '' THEN pg_catalog.pg_table_is_visible(c.oid) ELSE n.nspname = @schema END)
        AND a.attname = @column
        AND c.relkind = 'r' AND a.attnotnull AND NOT a.attisdropped
        AND i.indisunique AND i.indisvalid AND i.indisready AND i.indimmediate
        AND i.indnkeyatts = 1 AND i.indexprs IS NULL AND i.indpred IS NULL
        AND i.indcollation[0] = a.attcollation AND o.opcdefault AND m.amname = 'btree'
        AND o.opcnamespace = 'pg_catalog'::pg_catalog.regnamespace
        AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_inherits AS h WHERE h.inhparent = c.oid)
) AS verified`

// UniqueKey implements app.Session.
func (s session) UniqueKey(ctx context.Context, schema, table, column string) (bool, error) {
	var unique bool
	err := s.conn.QueryRow(ctx, uniqueKeySQL, pgx.NamedArgs{"schema": schema, "table": table, "column": column}).Scan(&unique)
	if err != nil {
		return false, publicError(ctx, err)
	}
	return unique, nil
}
