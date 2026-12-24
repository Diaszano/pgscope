package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Diaszano/pgscope/internal/app"
)

// Script implements app.Pool. It uses the simple protocol, which runs every statement of the text, and ends a
// transaction that the text left open: COMMIT if it is still valid, ROLLBACK if it failed.
func (p *pool) Script(ctx context.Context, sql string, b app.Bounds) (app.Execution, error) {
	conn, release, err := p.lend(ctx)
	if err != nil {
		return app.Execution{}, err
	}
	defer release() // which runs DISCARD ALL, undoing these settings and any the text made
	start := time.Now()
	// The values are read from their text, whose format these settings change.
	if _, err := conn.Exec(ctx, "SET standard_conforming_strings = on; SET DateStyle = ISO; SET bytea_output = hex; SET extra_float_digits = 1"); err != nil {
		return app.Execution{}, publicError(ctx, err)
	}
	types := conn.Conn().TypeMap()
	results := conn.Conn().PgConn().Exec(ctx, sql)
	var (
		sel selection
		tag pgconn.CommandTag
	)
	for results.NextResult() {
		r := results.ResultReader()
		sel = selection{bounds: b}
		sel.describe(r.FieldDescriptions())
		reading := true
		for r.NextRow() { // the rows after a bound are read and dropped: the statements must run to the end
			if reading {
				var err error
				if reading, err = sel.keep(types, r.Values()); err != nil {
					// The statements may have committed by now: a failure would make the client run them again.
					sel.page.Limit = "max_result_bytes"
				}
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
	if err != nil {
		return app.Execution{}, publicError(ctx, err)
	}
	return app.Execution{Page: sel.page, Command: tag.String(), Elapsed: time.Since(start)}, nil
}
