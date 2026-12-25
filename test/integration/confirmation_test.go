//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var transports = []string{"stdio", "http"}

// confirming creates a database with public.t and connects a client with opts to a server in unrestricted
// mode over transport.
func confirming(t *testing.T, s *testServer, transport string, opts *mcp.ClientOptions, env ...string) (*mcp.ClientSession, string) {
	t.Helper()
	db := newDatabase(t, s, scriptSetup)
	env = append(env, "DATABASE_URI="+s.mcpURI(db, "sslmode=disable"))
	var ct mcp.Transport
	if transport == "stdio" {
		p := startServer(t, env)
		ct = &mcp.IOTransport{Reader: p.stdout, Writer: p.stdin}
	} else {
		addr := freeAddr(t)
		p := startServer(t, env, httpArgs(addr)...)
		p.waitStderr(t, "address="+addr)
		ct = &mcp.StreamableClientTransport{Endpoint: "http://" + addr + "/mcp"}
	}
	ctx, cancel := context.WithTimeout(t.Context(), readyLimit)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, opts).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, db
}

func answeringWith(action string) *mcp.ClientOptions {
	return &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		if action == "accept" {
			return &mcp.ElicitResult{Action: action, Content: map[string]any{"confirm": true}}, nil
		}
		return &mcp.ElicitResult{Action: action}, nil
	}}
}

// tableRows counts the rows of public.t, or returns -1 when the table is gone.
func tableRows(t *testing.T, s *testServer, db string) int {
	t.Helper()
	if countRows(t, s, db, "SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname = 'public' AND tablename = 't'") == 0 {
		return -1
	}
	return countRows(t, s, db, "SELECT count(*) FROM t")
}

func TestDeclinedStatementsLeaveTheDataAlone(t *testing.T) {
	s := startPostgres(t)
	for _, transport := range transports {
		t.Run(transport, func(t *testing.T) {
			session, db := confirming(t, s, transport, answeringWith("decline"))
			for _, sql := range []string{"DROP TABLE t", "PREPARE wipe AS DELETE FROM t; EXECUTE wipe", "SELECT 1; TRUNCATE t"} {
				wantRefused(t, session, map[string]any{"sql": sql}, "CONFIRMATION_DECLINED")
			}
			assertSummary(t, call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "DELETE FROM t WHERE id = 1"}), db+"=ok")
			if n := tableRows(t, s, db); n != 2 {
				t.Errorf("the table has %d rows", n)
			}
		})
	}
}

func TestAcceptedStatementsRun(t *testing.T) {
	s := startPostgres(t)
	for _, transport := range transports {
		t.Run(transport, func(t *testing.T) {
			session, db := confirming(t, s, transport, answeringWith("accept"))
			assertSummary(t, call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "DELETE FROM t", "database": db}), db+"=ok")
			if n := tableRows(t, s, db); n != 0 {
				t.Errorf("the table has %d rows", n)
			}
			assertSummary(t, call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "DROP TABLE t"}), db+"=ok")
			if n := tableRows(t, s, db); n != -1 {
				t.Errorf("the table has %d rows", n)
			}
		})
	}
}

func TestClientWithoutElicitation(t *testing.T) {
	s := startPostgres(t)
	session, db := confirming(t, s, "http", nil, "DATABASE_CONFIRM_DESTRUCTIVE=required")
	wantRefused(t, session, map[string]any{"sql": "TRUNCATE t"}, "CONFIRMATION_UNAVAILABLE")
	if n := tableRows(t, s, db); n != 3 {
		t.Errorf("the table has %d rows", n)
	}
	session, db = confirming(t, s, "stdio", nil)
	assertSummary(t, call(t, session, readyLimit, "execute_sql", map[string]any{"sql": "TRUNCATE t"}), db+"=ok")
	if n := tableRows(t, s, db); n != 0 {
		t.Errorf("the table has %d rows", n)
	}
}

// A client that answers by hand cannot use an answer for another call, nor the same answer twice.
func TestAnswerRunsOnlyTheCallItWasGivenFor(t *testing.T) {
	s := startPostgres(t)
	opts := answeringWith("decline")
	opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
	session, db := confirming(t, s, "http", opts)
	other := newDatabase(t, s, scriptSetup)
	round := func(args map[string]any, state string) *mcp.CallToolResult {
		t.Helper()
		yes := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "execute_sql", Arguments: args, InputResponses: yes, RequestState: state})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	truncate := map[string]any{"sql": "TRUNCATE t", "database": db}
	first, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "execute_sql", Arguments: truncate})
	if err != nil || !first.NeedsInput() {
		t.Fatalf("first round: %v, %v", first, err)
	}
	for _, args := range []map[string]any{
		{"sql": "DROP TABLE t", "database": db},
		{"sql": "TRUNCATE t", "database": other},
	} {
		if res := round(args, first.RequestState); !strings.HasPrefix(structured(t, res), `{"error":{"code":"CONFIRMATION_DECLINED"`) {
			t.Errorf("%v: %s", args, structured(t, res))
		}
	}
	if res := round(truncate, first.RequestState); res.IsError {
		t.Errorf("confirmed call: %s", structured(t, res))
	}
	execute(t, adminConn(t, s, db), "INSERT INTO t VALUES (9, 'z')")
	if res := round(truncate, first.RequestState); !strings.HasPrefix(structured(t, res), `{"error":{"code":"CONFIRMATION_DECLINED"`) {
		t.Errorf("the same answer ran twice: %s", structured(t, res))
	}
	if a, b := tableRows(t, s, db), tableRows(t, s, other); a != 1 || b != 3 {
		t.Errorf("the tables have %d and %d rows", a, b)
	}
}

// Review Focus 6: explain_query asks only when analyze runs the statement, and refuses two statements before asking.
func TestExplainAnalyzeAsksFirst(t *testing.T) {
	s := startPostgres(t)
	for _, transport := range transports {
		t.Run(transport, func(t *testing.T) {
			session, db := confirming(t, s, transport, answeringWith("decline"))
			for code, args := range map[string]map[string]any{
				"CONFIRMATION_DECLINED": {"sql": "DELETE FROM t", "analyze": true},
				"SQL_VALIDATION_FAILED": {"sql": "SELECT 1; DELETE FROM t", "analyze": true},
			} {
				if raw := structured(t, callTool(t, session, readyLimit, "explain_query", args)); !strings.HasPrefix(raw, `{"error":{"code":"`+code+`"`) {
					t.Errorf("%v: %s", args, raw)
				}
			}
			assertSummary(t, call(t, session, readyLimit, "explain_query", map[string]any{"sql": "DELETE FROM t"}), db+"=ok")
			if n := tableRows(t, s, db); n != 3 {
				t.Errorf("the table has %d rows", n)
			}
		})
	}
	session, db := confirming(t, s, "stdio", answeringWith("accept"))
	assertSummary(t, call(t, session, readyLimit, "explain_query", map[string]any{"sql": "DELETE FROM t", "analyze": true}), db+"=ok")
	if n := tableRows(t, s, db); n != 0 {
		t.Errorf("the confirmed statement left %d rows", n)
	}
}

// An EXPLAIN ANALYZE that ran, and committed, answers with what fits: an error would make the client run it again.
// The question says that sampled values replace the parameters.
func TestExplainAnalyzeThatRanNeverFails(t *testing.T) {
	s := startPostgres(t)
	var messages []string
	opts := &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		messages = append(messages, req.Params.Message)
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
	}}
	session, db := confirming(t, s, "stdio", opts, "DATABASE_QUERY_MAX_RESULT_BYTES=400")
	res := callTool(t, session, readyLimit, "explain_query", map[string]any{"sql": "UPDATE t SET name = $1", "analyze": true})
	if raw := res.Content[0].(*mcp.TextContent).Text; res.IsError || !strings.Contains(raw, `"ok":true,"data":{"plan":{},"text":""},"truncated":true`) {
		t.Errorf("result = %s", raw)
	}
	if n := countRows(t, s, db, "SELECT count(*) FROM t WHERE name = 'sample_value'"); n != 3 {
		t.Errorf("%d rows were updated", n)
	}
	if len(messages) != 1 || !strings.Contains(messages[0], "Each $n parameter is replaced by a sampled value before it runs.") {
		t.Errorf("messages %q", messages)
	}
}
