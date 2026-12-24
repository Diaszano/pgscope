package postgres

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const fetchSize = 100

func errResultTooLarge() *fault.Error {
	return fault.New("RESULT_TOO_LARGE", "The query result exceeds the response size limit.", false)
}

// selection is what Select has kept so far.
type selection struct {
	page   app.Page
	keys   [][]byte
	oids   []uint32
	used   int
	most   int // largest Cost seen
	bounds app.Bounds
}

// Select implements app.Session. The cursor makes the server produce only the rows that are read.
func (s session) Select(ctx context.Context, sql string, args []any, b app.Bounds) (app.Page, error) {
	if err := s.run(ctx, "DECLARE pgscope_select NO SCROLL CURSOR FOR "+sql, args...); err != nil {
		return app.Page{}, err
	}
	defer func() { _ = s.run(ctx, "CLOSE pgscope_select") }()
	sel := selection{bounds: b}
	for {
		// The server sends every row of a FETCH, so each one asks only for the rows the budget may still hold.
		n := 1
		if sel.most > 0 {
			n = min(max((b.Bytes-sel.used)/sel.most, 1), fetchSize)
		}
		if b.Rows > 0 { // one row more tells whether the limit cut the result
			n = min(n, b.Rows+1-len(sel.page.Rows))
		}
		got, err := s.collect(ctx, "FETCH FORWARD "+strconv.Itoa(n)+" FROM pgscope_select", &sel)
		if err != nil {
			return app.Page{}, err
		}
		if sel.page.Limit != "" || got < n {
			return sel.page, nil
		}
	}
}

// run uses Query, not Exec: Exec sends a text without arguments by the simple protocol, which runs several statements.
func (s session) run(ctx context.Context, sql string, args ...any) error {
	rows, err := s.conn.Query(ctx, sql, args...)
	if err == nil {
		rows.Close()
		err = rows.Err()
	}
	if err != nil {
		return publicError(ctx, err)
	}
	return nil
}

// Read implements app.Session. Without a cursor, the server sends every row; the ones after a bound are dropped.
func (s session) Read(ctx context.Context, sql string, b app.Bounds) (app.Page, error) {
	sel := selection{bounds: b}
	if _, err := s.collect(ctx, sql, &sel); err != nil {
		return app.Page{}, err
	}
	return sel.page, nil
}

// collect keeps the rows of sql in sel until a bound refuses one, and returns how many arrived.
func (s session) collect(ctx context.Context, sql string, sel *selection) (int, error) {
	rows, err := s.conn.Query(ctx, sql)
	if err != nil {
		return 0, publicError(ctx, err)
	}
	defer rows.Close()
	if sel.keys == nil {
		sel.describe(rows.FieldDescriptions())
	}
	types := s.conn.Conn().TypeMap()
	got := 0
	for rows.Next() {
		got++
		if kept, err := sel.keep(types, rows.RawValues()); err != nil || !kept {
			return got, err
		}
	}
	if err := rows.Err(); err != nil {
		return 0, publicError(ctx, err)
	}
	return got, nil
}

func (sel *selection) describe(fields []pgconn.FieldDescription) {
	names := make([]string, len(fields))
	sel.oids = make([]uint32, len(names))
	for i, field := range fields {
		names[i], sel.oids[i] = field.Name, field.DataTypeOID
	}
	sel.page.Columns = columnNames(names)
	sel.keys = columnKeys(sel.page.Columns)
}

// keep adds one row to the page. It reports false, and sets the limit, when a bound refuses the row.
func (sel *selection) keep(types *pgtype.Map, values [][]byte) (bool, error) {
	if sel.bounds.Rows > 0 && len(sel.page.Rows) == sel.bounds.Rows {
		sel.page.Limit = "max_rows"
		return false, nil
	}
	row, err := appendRow(nil, types, sel.keys, sel.oids, values)
	if err != nil {
		return false, errUnreadable
	}
	cost := app.Cost(row)
	sel.most = max(sel.most, cost)
	if sel.used+cost > sel.bounds.Bytes {
		if len(sel.page.Rows) == 0 {
			return false, errResultTooLarge()
		}
		sel.page.Limit = "max_result_bytes"
		return false, nil
	}
	sel.used += cost
	sel.page.Rows = append(sel.page.Rows, row)
	sel.page.Last = lastTexts(values)
	return true, nil
}
