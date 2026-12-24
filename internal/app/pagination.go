package app

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
	"github.com/Diaszano/pgscope/internal/domain/query"
)

// pageEnvelopeBytes is the share of the response limit kept for what surrounds the rows of a page: the
// envelope and the fields of the page, with a database name of 63 bytes that JSON escapes, all carried twice.
const pageEnvelopeBytes = 4096

// Pageable is a SELECT that can be read page by page: one table, ordered by one column.
type Pageable struct {
	SQL           string // as the parser writes it back
	Schema, Table string // Schema is empty when the SQL does not name it
	Key           string // the column of ORDER BY, which needs a unique index to make the order total
	Desc          bool
}

// Paginator checks and rewrites the SQL of paginated queries.
type Paginator interface {
	Pageable(sql string) (Pageable, error)
	// Page returns the query of a page of at most limit rows: after offset rows or, when after is not nil,
	// after the row whose key has the PostgreSQL text after. Values reach the server only as arguments.
	Page(p Pageable, limit, offset int, after *string) (sql string, args []any, err error)
}

// PaginationConfig holds the DATABASE_PAGINATION_* settings.
type PaginationConfig struct {
	Enabled                      bool
	DefaultPageSize, MaxPageSize int
	CursorTTL                    time.Duration
	MaxCursors                   int
}

// Paging describes one page of a paginated query.
type Paging struct {
	Database                     string // the resolved name
	TotalRows, MaxRows, PageSize int
	Mode                         string
	HasMore                      *bool  // nil when a byte limit cut the page before it could tell
	Cursor                       string // of the next page; empty when there is none
	Expires                      time.Duration
}

func errNotPageable() *fault.Error {
	return fault.New("PAGINATION_NOT_SUPPORTED", "The query does not support pagination.", false)
}

func invalidOptions(message string) *fault.Error {
	return fault.New("INVALID_QUERY_OPTIONS", message, false)
}

// pageSize returns the requested page size, or the default one when size is nil.
func (e *Executor) pageSize(size *int) (int, error) {
	c := e.cfg.Pagination
	switch {
	case !c.Enabled:
		return 0, invalidOptions("Query pagination is disabled.")
	case size == nil:
		return c.DefaultPageSize, nil
	case *size <= 0:
		return 0, invalidOptions("page_size must be a positive integer.")
	case *size > c.MaxPageSize:
		return 0, fault.New("LIMIT_EXCEEDED", "page_size exceeds the configured limit of "+strconv.Itoa(c.MaxPageSize)+".", false)
	}
	return *size, nil
}

// firstPage runs the first page of a paginated execute_sql and keeps a cursor for the next one. The query
// always passes the restricted policy and runs within the limits, as with several databases.
func (e *Executor) firstPage(ctx context.Context, r ExecuteRequest) ([]Outcome[Execution], error) {
	size, err := e.pageSize(r.PageSize)
	if err != nil {
		return nil, err
	}
	if len(distinct(r.Databases)) > 1 {
		return nil, invalidOptions("Query pagination accepts only one database.")
	}
	budget := e.cfg.Budget
	budget.Enabled = true
	limits, err := query.Resolve(budget, r.MaxRows, r.TimeoutSeconds)
	if err != nil {
		return nil, err
	}
	p, err := e.paginator.Pageable(r.SQL)
	if err != nil {
		return nil, errNotPageable()
	}
	facts, err := e.inspect(r.SQL)
	if err == nil {
		err = access.CheckRestricted(facts)
	}
	if err != nil {
		return nil, err
	}
	state := cursorState{
		query: p, names: facts.Names, principal: r.Principal, mode: r.Pagination,
		maxRows: limits.Rows, timeout: limits.Timeout, pageSize: size,
	}
	return across(ctx, e.pools, r.Databases, e.bounded(limits.Timeout, func(ctx context.Context, c *call, name string) (Execution, error) {
		s := state
		s.database = name
		x, next, err := e.page(ctx, c, s, true)
		if err == nil && next != nil {
			x.Paging.Cursor, err = e.cursors.issue(*next)
		}
		return x, err
	}))
}

// NextPage reads the page of a cursor that execute_sql or NextPage returned. pageSize, when not nil, replaces
// the page size from this page on. A page that fails keeps the cursor for another try.
func (e *Executor) NextPage(ctx context.Context, cursor string, pageSize *int, principal string) (Execution, error) {
	if pageSize != nil || !e.cfg.Pagination.Enabled {
		if _, err := e.pageSize(pageSize); err != nil {
			return Execution{}, err
		}
	}
	r, err := e.cursors.reserve(cursor, principal)
	if err != nil {
		return Execution{}, err
	}
	committed := false
	defer func() {
		if !committed {
			e.cursors.release(r)
		}
	}()
	state := r.state
	if pageSize != nil {
		state.pageSize = *pageSize
	}
	outcomes, err := across(ctx, e.pools, []string{state.database}, e.bounded(state.timeout, func(ctx context.Context, c *call, _ string) (Execution, error) {
		x, next, err := e.page(ctx, c, state, false)
		if err == nil {
			x.Paging.Cursor, err = e.cursors.commit(r, next)
			committed = err == nil
		}
		return x, err
	}))
	if err != nil {
		return Execution{}, err
	}
	return outcomes[0].Data, outcomes[0].Err
}

// page reads the page of s and returns it with the state of the next page, nil when there is none. The first
// page also proves, in the same transaction, that the key is unique: otherwise pages could skip or repeat rows.
func (e *Executor) page(ctx context.Context, c *call, s cursorState, first bool) (x Execution, next *cursorState, err error) {
	size := min(s.pageSize, s.maxRows-s.total)
	offset, after := s.offset, s.last
	if s.mode == "keyset" {
		offset = 0
	} else {
		after = nil
	}
	sql, args, err := e.paginator.Page(s.query, size+1, offset, after) // one row more tells whether there are more
	if err != nil {
		return Execution{}, nil, err
	}
	err = e.pools.withSession(ctx, c, s.database, SessionOptions{ReadOnly: true, Timeout: s.timeout}, func(ctx context.Context, session Session) error {
		untrusted, err := session.Untrusted(ctx, s.names, access.AllowedFunctions(), access.AllowedExtensions())
		if err != nil {
			return err
		}
		if untrusted {
			return access.NotAllowed()
		}
		if first {
			unique, err := session.UniqueKey(ctx, s.query.Schema, s.query.Table, s.query.Key)
			if err != nil {
				return err
			}
			if !unique {
				return errNotPageable()
			}
		}
		start := time.Now()
		x.Page, err = session.Select(ctx, sql, args, Bounds{Rows: size, Bytes: e.cfg.MaxResultBytes - pageEnvelopeBytes})
		x.Elapsed = time.Since(start)
		return err
	})
	if err != nil {
		return Execution{}, nil, err
	}

	var more *bool // as Python: true, false, or unknown when the byte limit cut the page
	switch x.Limit {
	case "max_rows":
		more, x.Limit = new(true), "page_size"
	case "":
		more = new(false)
	}
	total := s.total + len(x.Rows)
	capped := total == s.maxRows
	if capped && x.Limit != "" {
		x.Limit = "max_rows"
	}
	if capped && more != nil {
		more = new(false)
	}
	x.Paging = &Paging{Database: s.database, TotalRows: total, MaxRows: s.maxRows, PageSize: size, Mode: s.mode, HasMore: more}
	if capped || (more != nil && !*more) {
		return x, nil, nil
	}
	x.Paging.Expires = e.cursors.ttl
	n := s
	n.total, n.offset = total, s.offset+len(x.Rows)
	if s.mode == "keyset" {
		// The text of the key, not its JSON: NaN, infinity and timestamps go back to the server as they came.
		n.last = x.Last[slices.Index(x.Columns, s.query.Key)]
	}
	return x, &n, nil
}
