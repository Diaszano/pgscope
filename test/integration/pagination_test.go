//go:build integration

package integration

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// page is the data of a paginated query.
type page struct {
	Rows              []json.RawMessage `json:"rows"`
	ReturnedRows      int               `json:"returned_rows"`
	Truncated         bool              `json:"truncated"`
	LimitReached      *string           `json:"limit_reached"`
	Database          *string           `json:"database"`
	TotalReturnedRows int               `json:"total_returned_rows"`
	MaxRows           int               `json:"max_rows"`
	PageSize          int               `json:"page_size"`
	Mode              string            `json:"mode"`
	HasMore           *bool             `json:"has_more"`
	NextCursor        *string           `json:"next_cursor"`
	ExpiresInSeconds  int               `json:"expires_in_seconds"`
	Consistency       string            `json:"consistency"`
}

const pagingSetup = `
CREATE TABLE items (id int PRIMARY KEY, label text NOT NULL);
INSERT INTO items SELECT id, 'v' FROM generate_series(250, 1, -1) AS id;
CREATE TABLE uuids (id uuid PRIMARY KEY);
INSERT INTO uuids SELECT ('00000000-0000-0000-0000-00000000000' || i)::uuid FROM generate_series(1, 5) AS i;
CREATE TABLE floats (k float8 PRIMARY KEY);
INSERT INTO floats VALUES ('NaN'), ('Infinity'), ('-Infinity'), (0.1), (1e300);
CREATE TABLE stamps (k timestamptz PRIMARY KEY);
INSERT INTO stamps VALUES ('2026-12-24 20:28:45.500501+00'), ('2026-12-24 20:28:45.500502+03'), ('infinity'), ('-infinity');
CREATE TABLE numbers (k numeric PRIMARY KEY);
INSERT INTO numbers VALUES (0.1), (0.10000000000000000000000001), (12345678901234567890.5);
CREATE TABLE hostile ("clé%s; DROP TABLE items; -- """ text PRIMARY KEY);
INSERT INTO hostile VALUES ('''; DROP TABLE items; -- $1 %s'), ('z'), ('');
CREATE TABLE plain (id int NOT NULL);
CREATE TABLE nullable (id int UNIQUE);
CREATE VIEW items_view AS SELECT * FROM items;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO ` + mcpRole

// pageAnswer returns the data of a page, from the envelope of execute_sql or the answer of fetch_query_page.
func pageAnswer(t *testing.T, result *mcp.CallToolResult) page {
	t.Helper()
	raw := structured(t, result)
	if result.IsError {
		t.Fatalf("error: %s", raw)
	}
	var a answer
	if err := json.Unmarshal([]byte(raw), &a); err == nil && len(a.Results) > 0 {
		if !a.Results[0].OK {
			t.Fatalf("error: %s", raw)
		}
		raw = string(a.Results[0].Data)
	}
	var p page
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func firstPageOf(t *testing.T, session *mcp.ClientSession, args map[string]any) page {
	t.Helper()
	return pageAnswer(t, callTool(t, session, readyLimit, "execute_sql", args))
}

func fetchPage(t *testing.T, session *mcp.ClientSession, cursor string) page {
	t.Helper()
	return pageAnswer(t, callTool(t, session, readyLimit, "fetch_query_page", map[string]any{"cursor": cursor}))
}

// allPages follows the cursors from first and returns every page.
func allPages(t *testing.T, session *mcp.ClientSession, first page) []page {
	t.Helper()
	pages := []page{first}
	for p := first; p.NextCursor != nil; pages = append(pages, p) {
		p = fetchPage(t, session, *p.NextCursor)
	}
	return pages
}

func rowsOf(pages []page) string {
	var rows []json.RawMessage
	for _, p := range pages {
		rows = append(rows, p.Rows...)
	}
	return joined(rows)
}

func idsOf(t *testing.T, pages []page) []int {
	t.Helper()
	var out []int
	for _, p := range pages {
		for _, row := range p.Rows {
			var r struct{ ID int }
			if err := json.Unmarshal(row, &r); err != nil {
				t.Fatal(err)
			}
			out = append(out, r.ID)
		}
	}
	return out
}

func idSpan(first, last int) []int {
	var out []int
	for i := first; i <= last; i++ {
		out = append(out, i)
	}
	return out
}

// wantPageError expects a call to fail as a whole with code.
func wantPageError(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any, code string) {
	t.Helper()
	result := callTool(t, session, readyLimit, tool, args)
	if raw := structured(t, result); !result.IsError || !strings.HasPrefix(raw, `{"error":{"code":"`+code+`"`) {
		t.Errorf("%s %v: %s", tool, args, raw)
	}
}

func TestPaginationReadsEveryRowOnce(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	for _, mode := range []string{"offset", "keyset"} {
		first := firstPageOf(t, session, map[string]any{"sql": "SELECT id, label FROM items ORDER BY id", "pagination": mode, "max_rows": 500})
		pages := allPages(t, session, first)
		if got := idsOf(t, pages); !slices.Equal(got, idSpan(1, 250)) {
			t.Errorf("%s: ids %v", mode, got)
		}
		for i, p := range pages {
			total := []int{100, 200, 250}[i]
			if p.Database == nil || *p.Database != db || p.TotalReturnedRows != total || p.Mode != mode || p.MaxRows != 500 || p.Consistency != "best_effort" {
				t.Errorf("%s page %d: %+v", mode, i+1, p)
			}
		}
		if last := pages[len(pages)-1]; len(pages) != 3 || *last.HasMore || last.Truncated || last.LimitReached != nil || last.ExpiresInSeconds != 0 {
			t.Errorf("%s: %d pages, last %+v", mode, len(pages), last)
		}
		if first.ExpiresInSeconds != 300 || !*first.HasMore || *first.LimitReached != "page_size" {
			t.Errorf("%s: first %+v", mode, first)
		}
		wantPageError(t, session, "fetch_query_page", map[string]any{"cursor": *first.NextCursor}, "CURSOR_INVALID")

		capped := allPages(t, session, firstPageOf(t, session, map[string]any{
			"sql": "SELECT id FROM items ORDER BY id DESC", "pagination": mode, "max_rows": 150, "page_size": 100,
		}))
		last := capped[len(capped)-1]
		want := idSpan(101, 250)
		slices.Reverse(want)
		if got := idsOf(t, capped); !slices.Equal(got, want) || len(capped) != 2 {
			t.Errorf("%s, descending: %d pages, ids %v", mode, len(capped), got)
		}
		if *last.HasMore || !last.Truncated || *last.LimitReached != "max_rows" || last.TotalReturnedRows != 150 || last.ReturnedRows != 50 {
			t.Errorf("%s, capped: %+v", mode, last)
		}
	}
}

func TestKeysetContinuesAfterAnyKeyValue(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	for _, sql := range []string{
		"SELECT id FROM uuids ORDER BY id",
		"SELECT * FROM floats ORDER BY k",
		"SELECT k FROM floats ORDER BY k DESC",
		"SELECT k FROM stamps ORDER BY k",
		"SELECT k FROM numbers ORDER BY k DESC",
		`SELECT * FROM public.hostile WHERE "clé%s; DROP TABLE items; -- """ <> '; -- $1 %s 50%' /* ; DROP TABLE hostile */ ` +
			`ORDER BY hostile."clé%s; DROP TABLE items; -- """`,
	} {
		whole := executions(t, call(t, session, readyLimit, "execute_sql", map[string]any{"sql": sql}))[0].rows()
		pages := allPages(t, session, firstPageOf(t, session, map[string]any{"sql": sql, "pagination": "keyset", "page_size": 1}))
		if got := rowsOf(pages); got != whole || slices.ContainsFunc(pages, func(p page) bool { return len(p.Rows) != 1 }) {
			t.Errorf("%s: %d pages %s, want %s", sql, len(pages), got, whole)
		}
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM items"); n != 250 {
		t.Errorf("items has %d rows", n)
	}
}

func TestPaginationRefusesWhatItCannotOrderTotally(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	// The catalog proves the key in the session of the first page: its refusal is the one of the database.
	for _, sql := range []string{
		"SELECT id FROM plain ORDER BY id",
		"SELECT id FROM nullable ORDER BY id",
		"SELECT id FROM items_view ORDER BY id",
		"SELECT id FROM missing ORDER BY id",
	} {
		assertSummary(t, call(t, session, readyLimit, "execute_sql", map[string]any{"sql": sql, "pagination": "keyset"}), db+"=PAGINATION_NOT_SUPPORTED")
	}
	for _, sql := range []string{
		"SELECT id FROM items ORDER BY label",
		"SELECT id FROM items ORDER BY id LIMIT 5",
		"DELETE FROM items",
	} {
		wantPageError(t, session, "execute_sql", map[string]any{"sql": sql, "pagination": "keyset"}, "PAGINATION_NOT_SUPPORTED")
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM items"); n != 250 {
		t.Errorf("items has %d rows", n)
	}
	for _, c := range []struct {
		args map[string]any
		code string
	}{
		{map[string]any{"pagination": "cursor"}, "INVALID_QUERY_OPTIONS"},
		{map[string]any{"page_size": 10}, "INVALID_QUERY_OPTIONS"},
		{map[string]any{"pagination": "offset", "page_size": 0}, "INVALID_QUERY_OPTIONS"},
		{map[string]any{"pagination": "offset", "page_size": 1001}, "LIMIT_EXCEEDED"},
		{map[string]any{"pagination": "offset", "databases": []string{db, "app_testing"}}, "INVALID_QUERY_OPTIONS"},
	} {
		c.args["sql"] = "SELECT id FROM items ORDER BY id"
		wantPageError(t, session, "execute_sql", c.args, c.code)
	}
	wantPageError(t, session, "fetch_query_page", map[string]any{"cursor": "not-a-cursor"}, "CURSOR_INVALID")

	disabled := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_PAGINATION_ENABLED=false"}).connect(t)
	wantPageError(t, disabled, "execute_sql", map[string]any{"sql": "SELECT id FROM items ORDER BY id", "pagination": "offset"}, "INVALID_QUERY_OPTIONS")
	wantPageError(t, disabled, "fetch_query_page", map[string]any{"cursor": "x"}, "INVALID_QUERY_OPTIONS")
}

// TestPaginationKeepsTheRestrictedPolicy runs in unrestricted mode: paginated queries pass the restricted policy anyway,
// and the comparison of keyset pages never reaches an operator of public.
func TestPaginationKeepsTheRestrictedPolicy(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, probeObjects+`;
CREATE TABLE public.keyed (id integer PRIMARY KEY);
INSERT INTO public.keyed SELECT generate_series(1, 5);
CREATE FUNCTION public.probe_greater(integer, integer) RETURNS boolean LANGUAGE plpgsql AS
	$$ BEGIN PERFORM pg_catalog.pg_advisory_lock(6413403, 5); RETURN $1 OPERATOR(pg_catalog.>) $2; END $$;
CREATE OPERATOR public.> (FUNCTION = public.probe_greater, LEFTARG = integer, RIGHTARG = integer);
SELECT pg_advisory_unlock_all();
GRANT SELECT ON public.keyed TO `+mcpRole)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}, "--access-mode=unrestricted").connect(t)
	observer := adminConn(t, s, db)
	pages := allPages(t, session, firstPageOf(t, session, map[string]any{"sql": "SELECT id FROM keyed ORDER BY id", "pagination": "keyset", "page_size": 2}))
	if got := idsOf(t, pages); !slices.Equal(got, idSpan(1, 5)) || probeLocks(t, observer) != 0 {
		t.Errorf("ids %v, locks %d", got, probeLocks(t, observer))
	}
	for _, sql := range []string{
		"SELECT id FROM keyed WHERE id > 1 ORDER BY id",
		"SELECT id FROM probe WHERE name = 'a' ORDER BY id",
		"SELECT id FROM td WHERE d IS NOT NULL ORDER BY id",
	} {
		result := callTool(t, session, readyLimit, "execute_sql", map[string]any{"sql": sql, "pagination": "offset"})
		if raw := structured(t, result); !strings.Contains(raw, `"SQL_VALIDATION_FAILED"`) && !strings.Contains(raw, `"PAGINATION_NOT_SUPPORTED"`) {
			t.Errorf("%s: %s", sql, raw)
		}
	}
	if n := probeLocks(t, observer); n != 0 {
		t.Errorf("untrusted code ran: %d locks", n)
	}
}

func TestPageFitsTheResponseLimit(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, `
CREATE TABLE big (id int PRIMARY KEY, payload text NOT NULL);
INSERT INTO big SELECT id, repeat('é', 3000) FROM generate_series(1, 20) AS id;
GRANT SELECT ON big TO `+mcpRole)
	const limit = 40_000
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_QUERY_MAX_RESULT_BYTES=" + strconv.Itoa(limit)}).connect(t)
	for _, mode := range []string{"offset", "keyset"} {
		args := map[string]any{"sql": "SELECT id, payload FROM big ORDER BY id", "pagination": mode, "page_size": 10}
		result := callTool(t, session, readyLimit, "execute_sql", args)
		size := len(structured(t, result))
		for _, c := range result.Content {
			size += len(c.(*mcp.TextContent).Text)
		}
		first := pageAnswer(t, result)
		if size > limit || first.ReturnedRows == 0 || first.ReturnedRows >= 10 || first.HasMore != nil || *first.LimitReached != "max_result_bytes" {
			t.Errorf("%s: %d bytes, %+v", mode, size, first)
		}
		pages := allPages(t, session, first)
		if got := idsOf(t, pages); !slices.Equal(got, idSpan(1, 20)) {
			t.Errorf("%s: ids %v", mode, got)
		}
	}
}

func TestFailedPageKeepsTheCursor(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	first := firstPageOf(t, session, map[string]any{"sql": "SELECT id FROM items ORDER BY id", "pagination": "keyset", "timeout_seconds": 1})
	blocker := adminConn(t, s, db)
	execute(t, blocker, "BEGIN")
	execute(t, blocker, "LOCK TABLE items IN ACCESS EXCLUSIVE MODE")
	wantPageError(t, session, "fetch_query_page", map[string]any{"cursor": *first.NextCursor}, "QUERY_TIMEOUT")
	execute(t, blocker, "ROLLBACK")
	resumed := fetchPage(t, session, *first.NextCursor)
	if got := idsOf(t, []page{resumed}); !slices.Equal(got, idSpan(101, 200)) || resumed.TotalReturnedRows != 200 {
		t.Errorf("ids %v, %+v", got, resumed)
	}
	wantPageError(t, session, "fetch_query_page", map[string]any{"cursor": *first.NextCursor}, "CURSOR_INVALID")
}

func TestPagesSeeRowsAddedBetweenThem(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	admin := adminConn(t, s, db)
	for _, mode := range []string{"offset", "keyset"} {
		first := firstPageOf(t, session, map[string]any{"sql": "SELECT id FROM items ORDER BY id", "pagination": mode, "max_rows": 500})
		execute(t, admin, "INSERT INTO items VALUES (0, 'before'), (251, 'after')")
		got := idsOf(t, allPages(t, session, first))
		execute(t, admin, "DELETE FROM items WHERE id IN (0, 251)")
		// Each page is its own statement: both modes see the new tail, and offset repeats the row it shifted.
		want := append(idSpan(1, 100), idSpan(101, 251)...)
		if mode == "offset" {
			want = append(idSpan(1, 100), idSpan(100, 251)...)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: ids %v", mode, got)
		}
	}
}

func TestCursorExpires(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_PAGINATION_CURSOR_TTL_SECONDS=1"}).connect(t)
	first := firstPageOf(t, session, map[string]any{"sql": "SELECT id FROM items ORDER BY id", "pagination": "offset"})
	if first.ExpiresInSeconds != 1 {
		t.Errorf("%+v", first)
	}
	time.Sleep(1100 * time.Millisecond)
	wantPageError(t, session, "fetch_query_page", map[string]any{"cursor": *first.NextCursor}, "CURSOR_EXPIRED")
}

func TestEveryPageAuthorizesTheDatabase(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, pagingSetup)
	session := startServer(t, discoveryEnv(s.mcpURI("app_development", "sslmode=disable"), "DATABASE_DISCOVERY_TTL_SECONDS=1")).connect(t)
	first := firstPageOf(t, session, map[string]any{"sql": "SELECT id FROM items ORDER BY id", "pagination": "offset", "database": db})
	admin := adminConn(t, s, "postgres")
	execute(t, admin, "REVOKE CONNECT ON DATABASE "+db+" FROM PUBLIC")
	time.Sleep(1100 * time.Millisecond)
	wantPageError(t, session, "fetch_query_page", map[string]any{"cursor": *first.NextCursor}, "DATABASE_NOT_ALLOWED")
	execute(t, admin, "GRANT CONNECT ON DATABASE "+db+" TO PUBLIC")
	time.Sleep(1100 * time.Millisecond)
	if got := idsOf(t, []page{fetchPage(t, session, *first.NextCursor)}); got[0] != 101 {
		t.Errorf("ids %v", got)
	}
}
