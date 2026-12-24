package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Diaszano/pgscope/internal/app"
)

// Script implements app.Pool. It uses the simple protocol, which runs every statement of the text, and ends a
// transaction that the text left open: COMMIT if it is still valid, ROLLBACK if it failed.
func (p *pool) Script(ctx context.Context, sql string, b app.Bounds) (app.Page, string, error) {
	conn, release, err := p.lend(ctx)
	if err != nil {
		return app.Page{}, "", err
	}
	defer release() // which runs DISCARD ALL, undoing these settings and any the text made
	// The values are read from their text, whose format these settings change.
	if _, err := conn.Exec(ctx, "SET standard_conforming_strings = on; SET DateStyle = ISO; SET bytea_output = hex; SET extra_float_digits = 1"); err != nil {
		return app.Page{}, "", publicError(ctx, err)
	}
	types := conn.Conn().TypeMap()
	results := conn.Conn().PgConn().Exec(ctx, sql)
	var (
		sel  selection
		kept error // why the rows of the last result could not be kept
		tag  pgconn.CommandTag
	)
	for results.NextResult() {
		r := results.ResultReader()
		sel, kept = selection{bounds: b}, nil
		sel.describe(r.FieldDescriptions())
		reading := true
		for r.NextRow() { // the rows after a bound are read and dropped: the statements must run to the end
			if reading {
				reading, kept = sel.keep(types, r.Values())
			}
		}
		tag, _ = r.Close() // its error is also the one of results.Close
	}
	err = results.Close()
	end := map[byte]string{'T': "COMMIT", 'E': "ROLLBACK"}[conn.Conn().PgConn().TxStatus()]
	if end != "" && ctx.Err() == nil { // otherwise the pool drops the connection, which is still in a transaction
		if _, endErr := conn.Exec(ctx, end); err == nil {
			err = endErr
		}
	}
	switch {
	case err != nil:
		return app.Page{}, "", publicError(ctx, err)
	case kept != nil:
		return app.Page{}, "", kept
	}
	return sel.page, tag.String(), nil
}
