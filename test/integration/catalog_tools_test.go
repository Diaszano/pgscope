//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// onBothTransports runs fn as a subtest with a new server and client for stdio and for HTTP.
func onBothTransports(t *testing.T, env []string, fn func(*testing.T, *process, *mcp.ClientSession)) {
	t.Helper()
	t.Run("stdio", func(t *testing.T) {
		p := startServer(t, env)
		fn(t, p, p.connect(t))
	})
	t.Run("http", func(t *testing.T) {
		addr := freeAddr(t)
		p := startServer(t, env, httpArgs(addr)...)
		p.waitStderr(t, "address="+addr)
		fn(t, p, connectClient(t, &mcp.StreamableClientTransport{Endpoint: "http://" + addr + "/mcp"}))
	})
}

// answer is the envelope of a tool, with the data left as JSON.
type answer struct {
	IsError bool
	Results []struct {
		Database *string
		OK       bool
		Data     json.RawMessage
		Error    struct{ Code, Message string }
	}
}

// summary is one "database=ok" or "database=CODE" per result.
func (a answer) summary() []string {
	var out []string
	for _, r := range a.Results {
		name, state := "null", r.Error.Code
		if r.Database != nil {
			name = *r.Database
		}
		if r.OK {
			state = "ok"
		}
		out = append(out, name+"="+state)
	}
	return out
}

func callTool(t *testing.T, session *mcp.ClientSession, limit time.Duration, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func call(t *testing.T, session *mcp.ClientSession, limit time.Duration, tool string, args map[string]any) answer {
	t.Helper()
	result := callTool(t, session, limit, tool, args)
	raw := structured(t, result)
	t.Logf("%s: %.600s", tool, raw)
	a := answer{IsError: result.IsError}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func assertSummary(t *testing.T, a answer, want ...string) {
	t.Helper()
	if got := a.summary(); !slices.Equal(got, want) {
		t.Errorf("results = %v, want %v", got, want)
	}
}

func discoverAll(s *testServer, more ...string) []string {
	return discoveryEnv(s.mcpURI("app_development", "sslmode=disable"), more...)
}

func connectionState(t *testing.T, session *mcp.ClientSession, name string) string {
	t.Helper()
	var list struct {
		Databases []struct {
			Name  string `json:"name"`
			State string `json:"connection_state"`
		}
	}
	if err := json.Unmarshal([]byte(structured(t, callListDatabases(t, session))), &list); err != nil {
		t.Fatal(err)
	}
	for _, d := range list.Databases {
		if d.Name == name {
			return d.State
		}
	}
	return "missing"
}

func TestToolListsSchemasOfTwoDatabasesInOrder(t *testing.T) {
	s := startPostgres(t)
	only := newDatabase(t, s, "CREATE SCHEMA only_here; GRANT USAGE ON SCHEMA only_here TO "+mcpRole)
	onBothTransports(t, discoverAll(s), func(t *testing.T, _ *process, session *mcp.ClientSession) {
		if got := connectionState(t, session, "analytics"); got != "not_connected" {
			t.Errorf("state before the call = %s", got)
		}
		for _, names := range [][]string{{only, "analytics"}, {"analytics", only}} {
			a := call(t, session, readyLimit, "list_schemas", map[string]any{"databases": names})
			assertSummary(t, a, names[0]+"=ok", names[1]+"=ok")
			for i, r := range a.Results {
				if got := strings.Contains(string(r.Data), `"only_here"`); got != (names[i] == only) {
					t.Errorf("%s: %s", names[i], r.Data)
				}
			}
		}
		for _, name := range []string{only, "analytics"} {
			if got := connectionState(t, session, name); got != "connected" {
				t.Errorf("state of %s after the calls = %s", name, got)
			}
		}
	})
}

func TestToolsDescribeObjects(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, catalogSetup)
	onBothTransports(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable")}, func(t *testing.T, _ *process, session *mcp.ClientSession) {
		for _, c := range []struct {
			tool, want string
			args       map[string]any
		}{
			{"list_objects", `[{"name":"seq","data_type":"integer","schema":"public"}]`, map[string]any{"schema_name": "public", "object_type": "sequence"}},
			{"list_objects", `[]`, map[string]any{"schema_name": "missing"}},
			{"get_object_details", `{"basic":{"schema":"public","name":"u","type":"table"},"columns":[{"column":"x","data_type":"integer","is_nullable":"YES","default":null}],` +
				`"constraints":[{"name":"same","type":"CHECK","columns":["x"]}],"indexes":[]}`, map[string]any{"schema_name": "public", "object_name": "u"}},
			{
				"get_object_details", `{"schema":"public","name":"seq","data_type":"integer","start_value":"5","increment":"3"}`,
				map[string]any{"schema_name": "public", "object_name": "seq", "object_type": "sequence"},
			},
			{
				"get_object_details", `{"name":"plpgsql","version":"1.0","relocatable":false}`,
				map[string]any{"schema_name": "ignored", "object_name": "plpgsql", "object_type": "extension"},
			},
		} {
			a := call(t, session, readyLimit, c.tool, c.args)
			assertSummary(t, a, db+"=ok")
			if got, want := canonical(t, a.Results[0].Data), canonical(t, []byte(c.want)); got != want {
				t.Errorf("%s = %s, want %s", c.tool, got, want)
			}
		}
		a := call(t, session, readyLimit, "get_object_details", map[string]any{"schema_name": "public", "object_name": "missing"})
		if assertSummary(t, a, db+"=OBJECT_NOT_FOUND"); !a.IsError {
			t.Error("isError is false")
		}
	})
}

func TestCatalogAnswersFitTheResponseLimit(t *testing.T) {
	s := startPostgres(t)
	db := newDatabase(t, s, `CREATE SCHEMA wide;
DO $$ BEGIN FOR i IN 1..500 LOOP EXECUTE format('CREATE TABLE wide.%I (id int)', 'table_' || lpad(i::text, 44, '0')); END LOOP; END $$;
GRANT USAGE ON SCHEMA wide TO `+mcpRole+`;
GRANT SELECT ON ALL TABLES IN SCHEMA wide TO `+mcpRole)
	const limit = 20_000
	session := startServer(t, []string{"DATABASE_URI=" + s.mcpURI(db, "sslmode=disable"), "DATABASE_QUERY_MAX_RESULT_BYTES=" + strconv.Itoa(limit)}).connect(t)
	result := callTool(t, session, readyLimit, "list_objects", map[string]any{"schema_name": "wide"})
	raw := structured(t, result)
	var got struct {
		Results []struct {
			Data      []json.RawMessage
			Truncated bool
		}
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if size := len(raw) + len(result.Content[0].(*mcp.TextContent).Text); size > limit || result.IsError ||
		len(got.Results) != 1 || !got.Results[0].Truncated || len(got.Results[0].Data) == 0 {
		t.Errorf("%d bytes: %.300s", size, raw)
	}
	_, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "pgscope://" + db + "/wide/table"})
	if err == nil || !strings.Contains(err.Error(), "The query result exceeds the response size limit.") {
		t.Errorf("resource: %v", err)
	}
}

// canonical rewrites a JSON text with sorted keys.
func canonical(t *testing.T, raw []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestToolAnswersForMoreDatabasesThanPools(t *testing.T) {
	onBothTransports(t, discoverAll(startPostgres(t), "DATABASE_MAX_POOLS=1"), func(t *testing.T, _ *process, session *mcp.ClientSession) {
		a := call(t, session, readyLimit, "list_schemas", map[string]any{"databases": []string{"app_testing", "analytics", "app_development"}})
		assertSummary(t, a, "app_testing=ok", "analytics=ok", "app_development=ok")
	})
}

func TestToolReportsOnlyTheUnavailableDatabase(t *testing.T) {
	s := startPostgres(t)
	admin := adminConn(t, s, "postgres")
	onBothTransports(t, discoverAll(s), func(t *testing.T, _ *process, session *mcp.ClientSession) {
		closed := newDatabase(t, s, "")
		result := callTool(t, session, readyLimit, "list_databases", map[string]any{"refresh": true}) // discovers the new database
		if !strings.Contains(structured(t, result), closed) {
			t.Fatalf("%s was not discovered: %s", closed, structured(t, result))
		}
		execute(t, admin, "ALTER DATABASE "+closed+" ALLOW_CONNECTIONS false")
		a := call(t, session, readyLimit, "list_schemas", map[string]any{"databases": []string{closed, "analytics"}})
		assertSummary(t, a, closed+"=DATABASE_UNAVAILABLE", "analytics=ok")
		if a.IsError {
			t.Error("isError is true")
		}
	})
}

func TestToolRefusesOtherDatabasesWithoutDiscovery(t *testing.T) {
	s := startPostgres(t)
	onBothTransports(t, []string{"DATABASE_URI=" + s.mcpURI("analytics", "sslmode=disable")}, func(t *testing.T, p *process, session *mcp.ClientSession) {
		a := call(t, session, readyLimit, "list_schemas", map[string]any{"databases": []string{"app_testing", "analytics"}})
		assertSummary(t, a, "app_testing=DATABASE_NOT_ALLOWED", "analytics=ok")
		if strings.Contains(p.stderr.String(), "app_testing") || strings.Contains(a.Results[0].Error.Message, "app_testing") {
			t.Errorf("the refused name is in the message or in the log:\n%s", p.stderr.String())
		}
		a = call(t, session, readyLimit, "list_schemas", map[string]any{"database": "app_testing"})
		if assertSummary(t, a, "app_testing=DATABASE_NOT_ALLOWED"); !a.IsError {
			t.Error("isError is false")
		}
	})
}

// lockExtensions makes every read of pg_extension in a database wait until the returned release runs.
// New connections still open, because autovacuum is off: see createPostgres.
func lockExtensions(t *testing.T, s *testServer, dbname string) (release func()) {
	t.Helper()
	conn, err := s.admin(t.Context(), dbname)
	if err != nil {
		t.Fatal(err)
	}
	release = func() { _ = conn.Close(context.Background()) } // closing ends the transaction
	t.Cleanup(release)
	execute(t, conn, "BEGIN; LOCK TABLE pg_catalog.pg_extension IN ACCESS EXCLUSIVE MODE")
	return release
}

func TestToolTimesOutOnlyInTheSlowDatabase(t *testing.T) {
	t.Parallel() // about 30 s, almost all of it waiting
	s := startPostgres(t)
	slow, good := newDatabase(t, s, ""), newDatabase(t, s, "")
	lockExtensions(t, s, slow)
	onBothTransports(t, discoverAll(s), func(t *testing.T, p *process, session *mcp.ClientSession) {
		t.Parallel()
		start := time.Now()
		a := call(t, session, 45*time.Second, "list_objects", map[string]any{
			"databases": []string{slow, good}, "schema_name": "public", "object_type": "extension",
		})
		assertSummary(t, a, slow+"=QUERY_TIMEOUT", good+"=ok")
		if took := time.Since(start); took < 29*time.Second || took > 35*time.Second {
			t.Errorf("took %v, want about 30 s", took)
		}
		if logs := p.stderr.String(); !strings.Contains(logs, "database="+slow) || strings.Contains(logs, "database="+good) {
			t.Errorf("stderr must name only the slow database:\n%s", logs)
		}
	})
}

func TestSignalDuringACallLeavesNoConnection(t *testing.T) {
	s := startPostgres(t)
	a, b := newDatabase(t, s, ""), newDatabase(t, s, "")
	lockExtensions(t, s, a)
	lockExtensions(t, s, b)
	admin := adminConn(t, s, "postgres")
	waitConnections := func(t *testing.T, condition string, want int) {
		t.Helper()
		deadline := time.Now().Add(readyLimit)
		for {
			var n int
			query := fmt.Sprintf("SELECT count(*) FROM pg_stat_activity WHERE usename = '%s' AND datname IN ('%s', '%s')%s", mcpRole, a, b, condition)
			if err := admin.QueryRow(t.Context(), query).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d connections%s, want %d", n, condition, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	onBothTransports(t, discoverAll(s), func(t *testing.T, p *process, session *mcp.ClientSession) {
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			// The answer does not matter: the process may end before it is sent.
			_, _ = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_objects", Arguments: map[string]any{
				"databases": []string{a, b}, "schema_name": "public", "object_type": "extension",
			}})
		}()
		waitConnections(t, " AND wait_event_type = 'Lock'", 2)
		p.signal(t, syscall.SIGTERM)
		p.expectExit(t, 143, endLimit)
		waitConnections(t, "", 0) // the locks are still held, so the queries were cancelled
		<-returned
	})
}
