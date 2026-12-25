package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// pageDatabase serves a table of ids from 1 to rows, ordered by id, as the PostgreSQL adapter would.
type pageDatabase struct {
	mu        sync.Mutex
	rows      int
	payload   int // bytes of text added to each row
	databases []string
	notUnique bool
	untrusted bool
	failure   error
	hold      chan struct{} // when set, Select waits for it or for the end of its context
	sessions  []app.SessionOptions
	selects   []app.Bounds
	pages     [][]any // the arguments of each page query
	unique    int     // calls of UniqueKey
	checked   int     // calls of Untrusted
	now       time.Time
}

type pageSession struct {
	app.Session
	d *pageDatabase
}

type pagePool struct{ d *pageDatabase }

func (d *pageDatabase) Discover(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.databases, nil
}

func (d *pageDatabase) Open(context.Context, string) (app.Pool, error) { return pagePool{d}, nil }

func (d *pageDatabase) clock() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

func (d *pageDatabase) set(f func(d *pageDatabase)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f(d)
}

func (pagePool) Close() {}

func (pagePool) Script(context.Context, string, app.Bounds) (app.Execution, error) {
	return app.Execution{}, errors.New("not a script")
}

func (p pagePool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	p.d.set(func(d *pageDatabase) { d.sessions = append(d.sessions, o) })
	return fn(ctx, pageSession{d: p.d})
}

func (s pageSession) Untrusted(_ context.Context, n access.Names, _, _ []string) (bool, error) {
	if !reflect.DeepEqual(n, selectOne().Names) {
		return false, errors.New("the names of the query did not arrive")
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.checked++
	return s.d.untrusted, nil
}

func (s pageSession) UniqueKey(_ context.Context, schema, table, column string) (bool, error) {
	if schema != "s" || table != "items" || column != "id" {
		return false, errors.New("the relation did not arrive")
	}
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.unique++
	return !s.d.notUnique, nil
}

// Select reads the arguments of pagePaginator.Page: limit, offset and the key after which to start.
func (s pageSession) Select(ctx context.Context, sql string, args []any, b app.Bounds) (app.Page, error) {
	d := s.d
	d.mu.Lock()
	d.selects = append(d.selects, b)
	d.pages = append(d.pages, args)
	rows, payload, failure, hold := d.rows, d.payload, d.failure, d.hold
	d.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return app.Page{}, context.Cause(ctx)
		}
	}
	if failure != nil {
		return app.Page{}, failure
	}
	if sql != "page of SELECT x" {
		return app.Page{}, errors.New("not the page query")
	}
	limit, offset, after := args[0].(int), args[1].(int), args[2].(*string)
	first := offset + 1
	if after != nil {
		n, err := strconv.Atoi(*after)
		if err != nil {
			return app.Page{}, err
		}
		first = n + 1
	}
	page := app.Page{Columns: []string{"p", "id"}}
	used := 0
	for id := first; id <= rows && id < first+limit; id++ {
		if len(page.Rows) == b.Rows {
			page.Limit = "max_rows"
			break
		}
		text := strconv.Itoa(id)
		row, _ := json.Marshal(map[string]any{"id": id, "p": strings.Repeat("x", payload)})
		if used+app.Cost(row) > b.Bytes {
			if len(page.Rows) == 0 {
				return app.Page{}, fault.New("RESULT_TOO_LARGE", "The query result exceeds the response size limit.", false)
			}
			page.Limit = "max_result_bytes"
			break
		}
		used += app.Cost(row)
		page.Rows = append(page.Rows, row)
		page.Last = []*string{nil, &text}
	}
	return page, nil
}

type pagePaginator struct{}

func (pagePaginator) Pageable(sql string) (app.Pageable, error) {
	if sql != "SELECT x" {
		return app.Pageable{}, errors.New("not pageable")
	}
	return app.Pageable{SQL: sql, Schema: "s", Table: "items", Key: "id"}, nil
}

func (pagePaginator) Page(p app.Pageable, limit, offset int, after *string) (string, []any, error) {
	return "page of " + p.SQL, []any{limit, offset, after}, nil
}

var paginationConfig = app.PaginationConfig{Enabled: true, DefaultPageSize: 100, MaxPageSize: 1000, CursorTTL: 300 * time.Second, MaxCursors: 100}

func newPageExecutor(t *testing.T, d *pageDatabase, c app.ExecutorConfig) *app.Executor {
	t.Helper()
	if d.databases == nil {
		d.databases = []string{"main", "other"}
	}
	d.now = time.Unix(1000, 0)
	directory := app.NewDirectory(app.DirectoryConfig{AutoDiscover: true, Default: "main", TTL: time.Minute}, d, d.clock)
	pools := app.NewPools(app.PoolsConfig{MaxPools: 2, Idle: time.Minute}, directory, d, d.clock)
	t.Cleanup(func() { pools.Close(context.Background()) })
	c.Budget = budget
	if c.MaxResultBytes == 0 {
		c.MaxResultBytes = 1 << 20
	}
	if c.Pagination == (app.PaginationConfig{}) {
		c.Pagination = paginationConfig
	}
	c.MaxConcurrency = 4
	return app.NewExecutor(pools, c, accept, acceptScript, pagePaginator{}, nil, nil)
}

func firstPage(t *testing.T, e *app.Executor, r app.ExecuteRequest) app.Execution {
	t.Helper()
	if r.SQL == "" {
		r.SQL = "SELECT x"
	}
	got, err := e.Execute(t.Context(), r)
	if err != nil || len(got) != 1 || got[0].Err != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	return got[0].Data
}

func nextPage(t *testing.T, e *app.Executor, cursor string, pageSize *int) app.Execution {
	t.Helper()
	x, err := e.NextPage(t.Context(), cursor, pageSize, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func ids(t *testing.T, pages ...app.Execution) []int {
	t.Helper()
	var out []int
	for _, x := range pages {
		for _, row := range x.Rows {
			var r struct{ ID int }
			if err := json.Unmarshal(row, &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r.ID)
		}
	}
	return out
}

func span(first, last int) []int {
	var out []int
	for i := first; i <= last; i++ {
		out = append(out, i)
	}
	return out
}

func TestPagesReadTheWholeBudget(t *testing.T) {
	for _, mode := range []string{"offset", "keyset"} {
		t.Run(mode, func(t *testing.T) {
			d := &pageDatabase{rows: 300}
			e := newPageExecutor(t, d, app.ExecutorConfig{})
			first := firstPage(t, e, app.ExecuteRequest{Databases: []string{"other"}, Pagination: mode, MaxRows: ptr(250), Principal: "alice"})
			second := nextPage(t, e, first.Paging.Cursor, nil)
			third := nextPage(t, e, second.Paging.Cursor, nil)
			if got := ids(t, first, second, third); !reflect.DeepEqual(got, span(1, 250)) {
				t.Errorf("ids %v", got)
			}
			for i, c := range []struct {
				x            app.Execution
				total, size  int
				limit        string
				more, cursor bool
			}{
				{first, 100, 100, "page_size", true, true},
				{second, 200, 100, "page_size", true, true},
				{third, 250, 50, "max_rows", false, false},
			} {
				p := c.x.Paging
				if p.Database != "other" || p.TotalRows != c.total || p.MaxRows != 250 || p.PageSize != c.size || p.Mode != mode ||
					c.x.Limit != c.limit || *p.HasMore != c.more || (p.Cursor != "") != c.cursor || (p.Expires == 300*time.Second) != c.cursor {
					t.Errorf("page %d: %+v, %+v", i+1, c.x.Limit, p)
				}
			}
			_, err := e.NextPage(t.Context(), first.Paging.Cursor, nil, "alice")
			wantCode(t, err, "CURSOR_INVALID")
			after := []*string{nil, new("100"), new("200")}
			for i, args := range d.pages {
				offset := 100 * i
				if mode == "keyset" {
					offset = 0
				} else {
					after[i] = nil
				}
				if want := []any{[]int{101, 101, 51}[i], offset, after[i]}; !reflect.DeepEqual(args, want) {
					t.Errorf("page %d arguments %v, want %v", i+1, args, want)
				}
			}
			session := app.SessionOptions{ReadOnly: true, Timeout: 15 * time.Second}
			if !reflect.DeepEqual(d.sessions, []app.SessionOptions{session, session, session}) || d.unique != 1 || d.checked != 3 {
				t.Errorf("sessions %+v, unique keys checked %d, untrusted checked %d", d.sessions, d.unique, d.checked)
			}
		})
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if f, ok := errors.AsType[*fault.Error](err); !ok || f.Code != code {
		t.Errorf("err = %v, want %s", err, code)
	}
}

func TestPageAtTheExactEndClaimsNoMore(t *testing.T) {
	d := &pageDatabase{rows: 100}
	x := firstPage(t, newPageExecutor(t, d, app.ExecutorConfig{}), app.ExecuteRequest{Pagination: "offset"})
	if *x.Paging.HasMore || x.Limit != "" || x.Paging.Cursor != "" || x.Paging.Expires != 0 || len(x.Rows) != 100 {
		t.Errorf("%+v", x.Paging)
	}
}

func TestByteLimitCutsThePageAndMovesTheCursor(t *testing.T) {
	for _, mode := range []string{"offset", "keyset"} {
		t.Run(mode, func(t *testing.T) {
			d := &pageDatabase{rows: 30, payload: 1000}
			e := newPageExecutor(t, d, app.ExecutorConfig{MaxResultBytes: 4096 + 10_000})
			first := firstPage(t, e, app.ExecuteRequest{Pagination: mode, PageSize: ptr(10), Principal: "alice"})
			if n := len(first.Rows); n == 0 || n >= 10 || first.Limit != "max_result_bytes" || first.Paging.HasMore != nil || first.Paging.Cursor == "" {
				t.Fatalf("%d rows, %q, %+v", n, first.Limit, first.Paging)
			}
			if d.selects[0] != (app.Bounds{Rows: 10, Bytes: 10_000}) {
				t.Errorf("bounds %+v", d.selects[0])
			}
			next := nextPage(t, e, first.Paging.Cursor, nil)
			got := ids(t, first, next)
			if !reflect.DeepEqual(got, span(1, len(got))) || next.Paging.TotalRows != len(got) {
				t.Errorf("ids %v, total %d", got, next.Paging.TotalRows)
			}
		})
	}
}

func TestFailedPageKeepsTheCursor(t *testing.T) {
	d := &pageDatabase{rows: 300}
	e := newPageExecutor(t, d, app.ExecutorConfig{})
	first := firstPage(t, e, app.ExecuteRequest{Pagination: "offset", Principal: "alice"})
	d.set(func(d *pageDatabase) { d.failure = app.ErrQueryTimeout() })
	_, err := e.NextPage(t.Context(), first.Paging.Cursor, nil, "alice")
	wantCode(t, err, "QUERY_TIMEOUT")
	d.set(func(d *pageDatabase) { d.failure = nil })
	if got := ids(t, nextPage(t, e, first.Paging.Cursor, nil)); got[0] != 101 {
		t.Errorf("ids %v", got)
	}
}

func TestCancelledPageKeepsTheCursor(t *testing.T) {
	d := &pageDatabase{rows: 300}
	e := newPageExecutor(t, d, app.ExecutorConfig{})
	first := firstPage(t, e, app.ExecuteRequest{Pagination: "offset", Principal: "alice"})
	d.set(func(d *pageDatabase) { d.hold = make(chan struct{}) })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.NextPage(ctx, first.Paging.Cursor, nil, "alice"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	d.set(func(d *pageDatabase) { d.hold = nil })
	if got := nextPage(t, e, first.Paging.Cursor, nil); got.Paging.TotalRows != 200 {
		t.Errorf("%+v", got.Paging)
	}
}

func TestEveryPageAuthorizesTheDatabaseAgain(t *testing.T) {
	d := &pageDatabase{rows: 300}
	e := newPageExecutor(t, d, app.ExecutorConfig{})
	first := firstPage(t, e, app.ExecuteRequest{Databases: []string{"other"}, Pagination: "offset", Principal: "alice"})
	d.set(func(d *pageDatabase) { d.databases, d.now = []string{"main"}, d.now.Add(time.Hour) })
	_, err := e.NextPage(t.Context(), first.Paging.Cursor, nil, "alice")
	wantCode(t, err, "DATABASE_NOT_ALLOWED")
	d.set(func(d *pageDatabase) { d.databases, d.now = []string{"main", "other"}, d.now.Add(time.Hour) })
	if got := nextPage(t, e, first.Paging.Cursor, nil); got.Paging.Database != "other" || ids(t, got)[0] != 101 {
		t.Errorf("%+v", got.Paging)
	}
}

func TestEveryPageChecksTheNamesAgain(t *testing.T) {
	d := &pageDatabase{rows: 300}
	e := newPageExecutor(t, d, app.ExecutorConfig{})
	first := firstPage(t, e, app.ExecuteRequest{Pagination: "keyset", Principal: "alice"})
	d.set(func(d *pageDatabase) { d.untrusted = true })
	_, err := e.NextPage(t.Context(), first.Paging.Cursor, nil, "alice")
	wantCode(t, err, "SQL_VALIDATION_FAILED")
	if len(d.selects) != 1 {
		t.Error("the page ran")
	}
}

func TestCursorBelongsToThePrincipal(t *testing.T) {
	e := newPageExecutor(t, &pageDatabase{rows: 300}, app.ExecutorConfig{})
	first := firstPage(t, e, app.ExecuteRequest{Pagination: "offset", Principal: "alice"})
	for _, principal := range []string{"bob", ""} {
		_, err := e.NextPage(t.Context(), first.Paging.Cursor, nil, principal)
		wantCode(t, err, "CURSOR_INVALID")
	}
	nextPage(t, e, first.Paging.Cursor, nil)
}

func TestInvalidPageSizeKeepsTheCursor(t *testing.T) {
	e := newPageExecutor(t, &pageDatabase{rows: 300}, app.ExecutorConfig{})
	first := firstPage(t, e, app.ExecuteRequest{Pagination: "offset", Principal: "alice"})
	for size, code := range map[int]string{0: "INVALID_QUERY_OPTIONS", -1: "INVALID_QUERY_OPTIONS", 1001: "LIMIT_EXCEEDED"} {
		_, err := e.NextPage(t.Context(), first.Paging.Cursor, &size, "alice")
		wantCode(t, err, code)
	}
	x := nextPage(t, e, first.Paging.Cursor, ptr(20))
	if got := ids(t, x); !reflect.DeepEqual(got, span(101, 120)) || x.Paging.PageSize != 20 {
		t.Errorf("ids %v, %+v", got, x.Paging)
	}
	if x = nextPage(t, e, x.Paging.Cursor, nil); x.Paging.PageSize != 20 {
		t.Errorf("the page size did not stay: %+v", x.Paging)
	}
}

func TestPaginationRefusesBeforeOpeningAPool(t *testing.T) {
	disabled := paginationConfig
	disabled.Enabled = false
	unlisted := func(string) (access.Facts, error) {
		f := selectOne()
		f.Functions = [][]string{{"public", "f"}}
		return f, nil
	}
	for _, c := range []struct {
		name    string
		request app.ExecuteRequest
		config  app.PaginationConfig
		inspect app.Inspector
		code    string
		message string
	}{
		{
			"mode",
			app.ExecuteRequest{SQL: "SELECT x", Pagination: "cursor"},
			paginationConfig, accept, "INVALID_QUERY_OPTIONS",
			"Query pagination must be 'none', 'offset', or 'keyset'.",
		},
		{
			"page size without mode",
			app.ExecuteRequest{SQL: "SELECT x", PageSize: ptr(10)},
			paginationConfig, accept, "INVALID_QUERY_OPTIONS",
			"Query pagination requires a mode when page_size is provided.",
		},
		{"disabled", app.ExecuteRequest{SQL: "SELECT x", Pagination: "offset"}, disabled, accept, "INVALID_QUERY_OPTIONS", "Query pagination is disabled."},
		{
			"page size zero",
			app.ExecuteRequest{SQL: "SELECT x", Pagination: "offset", PageSize: ptr(0)},
			paginationConfig, accept,
			"INVALID_QUERY_OPTIONS", "page_size must be a positive integer.",
		},
		{
			"page size too large",
			app.ExecuteRequest{SQL: "SELECT x", Pagination: "offset", PageSize: ptr(1001)},
			paginationConfig, accept,
			"LIMIT_EXCEEDED", "page_size exceeds the configured limit of 1000.",
		},
		{
			"several databases",
			app.ExecuteRequest{SQL: "SELECT x", Pagination: "offset", Databases: []string{"main", "other"}},
			paginationConfig, accept,
			"INVALID_QUERY_OPTIONS", "Query pagination accepts only one database.",
		},
		{
			"max_rows",
			app.ExecuteRequest{SQL: "SELECT x", Pagination: "offset", MaxRows: ptr(1001)},
			paginationConfig, accept,
			"LIMIT_EXCEEDED", "max_rows exceeds the configured limit.",
		},
		{
			"not pageable",
			app.ExecuteRequest{SQL: "SELECT y", Pagination: "keyset"},
			paginationConfig, accept,
			"PAGINATION_NOT_SUPPORTED", "The query does not support pagination.",
		},
		{
			"unlisted function",
			app.ExecuteRequest{SQL: "SELECT x", Pagination: "keyset"},
			paginationConfig, unlisted,
			"SQL_VALIDATION_FAILED", "The SQL statement is not allowed.",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Without pools: opening one would panic.
			e := app.NewExecutor(nil, app.ExecutorConfig{Budget: budget, Pagination: c.config}, c.inspect, acceptScript, pagePaginator{}, nil, nil)
			got, err := e.Execute(t.Context(), c.request)
			if want := fault.New(c.code, c.message, false); !reflect.DeepEqual(err, want) || got != nil {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
	e := app.NewExecutor(nil, app.ExecutorConfig{Pagination: disabled}, accept, acceptScript, pagePaginator{}, nil, nil)
	_, err := e.NextPage(t.Context(), "x", nil, "")
	wantCode(t, err, "INVALID_QUERY_OPTIONS")
}

func TestFirstPageRefusesAKeyThatIsNotUnique(t *testing.T) {
	d := &pageDatabase{rows: 300, notUnique: true}
	got, err := newPageExecutor(t, d, app.ExecutorConfig{}).Execute(t.Context(), app.ExecuteRequest{SQL: "SELECT x", Pagination: "keyset"})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	wantCode(t, got[0].Err, "PAGINATION_NOT_SUPPORTED")
	if len(d.selects) != 0 {
		t.Error("the page ran")
	}
}
