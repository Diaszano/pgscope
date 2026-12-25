//go:build integration

package integration

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// statsSetup is the table of the Python test; the extension is created by the caller.
const statsSetup = `CREATE TABLE test_items (id serial PRIMARY KEY, name text NOT NULL, value integer NOT NULL);
INSERT INTO test_items (name, value) SELECT 'Item ' || i, (random() * 1000)::integer FROM generate_series(1, 1000) AS i;`

// runWorkload runs the queries of the Python test as the administrator, without the LIMIT that made the cross join fast, so that pg_stat_statements records them.
func runWorkload(t *testing.T, s *testServer, db string) {
	t.Helper()
	conn := adminConn(t, s, db)
	for range 10 {
		execute(t, conn, "SELECT COUNT(*) FROM test_items")
		execute(t, conn, "SELECT COUNT(*) FROM test_items t1 CROSS JOIN test_items t2 WHERE t1.value > t2.value")
	}
	for range 5 {
		execute(t, conn, "SELECT name, value FROM test_items WHERE value > 500 ORDER BY value DESC")
	}
}

// topQueries calls get_top_queries and returns its text, whose keys keep their order, and its results.
func topQueries(t *testing.T, session *mcp.ClientSession, args map[string]any) (raw string, results []topQueriesResult) {
	t.Helper()
	result := callTool(t, session, readyLimit, "get_top_queries", args)
	raw = result.Content[0].(*mcp.TextContent).Text
	var out struct{ Results []topQueriesResult }
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return raw, out.Results
}

const notInstalled = "The pg_stat_statements extension is not installed in this database. Install it with CREATE EXTENSION pg_stat_statements; " +
	"the server also needs shared_preload_libraries = 'pg_stat_statements'."

type topQueriesResult struct {
	OK   bool
	Data struct {
		Queries []map[string]any
	}
	Truncated bool
	Error     struct{ Code, Message string }
}

func TestTopQueriesOfEachOrdering(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, "CREATE EXTENSION pg_stat_statements; "+statsSetup)
	runWorkload(t, s, db)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}).connect(t)
	const crossJoin = "CROSS JOIN"
	for _, c := range []struct {
		args    map[string]any
		columns string
		count   int // 0 means any
	}{
		{map[string]any{"sort_by": "total_time"}, "query calls total_exec_time mean_exec_time rows", 0},
		{map[string]any{"sort_by": "mean_time", "limit": 1}, "query calls total_exec_time mean_exec_time rows", 1},
		{map[string]any{}, "query calls rows total_exec_time mean_exec_time stddev_exec_time total_exec_time_frac shared_blks_accessed_frac " +
			"shared_blks_read_frac shared_blks_dirtied_frac total_wal_bytes_frac shared_blks_hit shared_blks_read shared_blks_dirtied wal_bytes", 0},
	} {
		raw, got := topQueries(t, session, c.args)
		if len(got) != 1 || !got[0].OK || len(got[0].Data.Queries) == 0 || (c.count > 0 && len(got[0].Data.Queries) != c.count) {
			t.Errorf("%v: %.600s", c.args, raw)
			continue
		}
		// The cross join is by far the slowest, by total, by mean and by resources.
		first := got[0].Data.Queries[0]
		if q, _ := first["query"].(string); !strings.Contains(q, crossJoin) {
			t.Errorf("%v: first is %v", c.args, first)
		}
		if _, ok := first["total_exec_time"].(float64); !ok {
			t.Errorf("%v: total_exec_time = %#v", c.args, first["total_exec_time"])
		}
		if frac, ok := first["total_exec_time_frac"]; ok {
			if _, ok := frac.(float64); !ok {
				t.Errorf("%v: total_exec_time_frac = %#v", c.args, frac)
			}
		}
		// The keys keep the order of the columns.
		var keys []string
		dec := json.NewDecoder(strings.NewReader(raw[strings.Index(raw, `"queries":[`)+len(`"queries":[`):]))
		if _, err := dec.Token(); err != nil {
			t.Fatal(err)
		}
		for dec.More() {
			tok, _ := dec.Token()
			keys = append(keys, tok.(string))
			var v any
			if err := dec.Decode(&v); err != nil {
				t.Fatal(err)
			}
		}
		if strings.Join(keys, " ") != c.columns {
			t.Errorf("%v: columns %v", c.args, keys)
		}
	}
}

func TestTopQueriesRefusesBadArguments(t *testing.T) {
	s := startPostgres(t)
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI("app_development", "sslmode=disable")}).connect(t)
	for _, args := range []map[string]any{{"sort_by": "calls"}, {"sort_by": ""}, {"sort_by": "total_time", "limit": 0}} {
		result := callTool(t, session, readyLimit, "get_top_queries", args)
		if raw := structured(t, result); !result.IsError || !strings.Contains(raw, `"code":"INVALID_ARGUMENT"`) {
			t.Errorf("%v: %s", args, raw)
		}
	}
}

func TestTopQueriesOfTwoDatabasesOneWithoutTheExtension(t *testing.T) {
	s := startPostgres(t)
	// Outside the search_path of the role, which needs only USAGE on the schema.
	with := newDatabase(t, s, "CREATE SCHEMA stats; CREATE EXTENSION pg_stat_statements SCHEMA stats; GRANT USAGE ON SCHEMA stats TO "+
		mcpRole+"; "+statsSetup)
	without := newDatabase(t, s, statsSetup)
	runWorkload(t, s, with)
	session := startServer(t, discoverAll(s)).connect(t)
	raw, got := topQueries(t, session, map[string]any{"databases": []string{with, without}, "sort_by": "total_time"})
	if len(got) != 2 || !got[0].OK || len(got[0].Data.Queries) == 0 || got[1].OK ||
		got[1].Error.Code != "EXTENSION_NOT_INSTALLED" || got[1].Error.Message != notInstalled {
		t.Errorf("%.900s", raw)
	}
}

// Without the preload, the extension exists but its view fails: the answer must say how to fix it, not to retry.
func TestTopQueriesWithoutThePreloadedLibrary(t *testing.T) {
	s := startPlainPostgres(t)
	// A placeholder setting of the name must not pass for the loaded library.
	execute(t, adminConn(t, s, "postgres"), "CREATE EXTENSION pg_stat_statements; ALTER DATABASE postgres SET pg_stat_statements.max = 5000")
	session := startServer(t, []string{"DATABASE_URI=" + s.uri("postgres", s.adminPassword, "postgres", "sslmode=disable")}).connect(t)
	for _, sortBy := range []string{"resources", "mean_time"} {
		raw, got := topQueries(t, session, map[string]any{"sort_by": sortBy})
		if len(got) != 1 || got[0].OK || got[0].Error.Code != "EXTENSION_NOT_INSTALLED" || got[0].Error.Message != notInstalled {
			t.Errorf("%s: %.600s", sortBy, raw)
		}
	}
}

func TestTopQueriesFitTheResponseLimit(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, "CREATE EXTENSION pg_stat_statements; "+statsSetup)
	conn := adminConn(t, s, db)
	for i := range 60 { // distinct target lists, each its own entry: aliases and constants would share one
		execute(t, conn, "SELECT "+strings.Repeat("value, ", 20+i)+"id FROM test_items LIMIT 1")
	}
	const limit = 8_000
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_QUERY_MAX_RESULT_BYTES=" + strconv.Itoa(limit)}).connect(t)
	result := callTool(t, session, readyLimit, "get_top_queries", map[string]any{"sort_by": "mean_time", "limit": 100})
	raw := structured(t, result)
	var got struct{ Results []topQueriesResult }
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if size := len(raw) + len(result.Content[0].(*mcp.TextContent).Text); size > limit || result.IsError ||
		len(got.Results) != 1 || !got.Results[0].Truncated || len(got.Results[0].Data.Queries) == 0 {
		t.Errorf("%d bytes: %.300s", size, raw)
	}
}
