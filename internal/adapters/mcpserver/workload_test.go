package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// stubWorkload records the arguments of each call and answers with outcomes.
type stubWorkload struct {
	outcomes []app.Outcome[app.Page]
	err      error
	calls    []string
}

func (s *stubWorkload) TopQueries(_ context.Context, databases []string, sortBy string, limit int) ([]app.Outcome[app.Page], error) {
	s.calls = append(s.calls, fmt.Sprint(databases, " ", sortBy, " ", limit))
	return s.outcomes, s.err
}

func connectWorkload(t *testing.T, w Workload) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	client, err := connectTo(t, New("1.2.3", &stubLister{}, nil, nil, nil, w, nil, true, false, Confirmation{}, logger), nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, logs
}

func TestTopQueriesAnswer(t *testing.T) {
	stub := &stubWorkload{outcomes: []app.Outcome[app.Page]{
		{Database: "a", Data: app.Page{Columns: []string{"query", "calls"}, Rows: []json.RawMessage{[]byte(`{"query":"SELECT 1","calls":12345678901234567890}`)}}},
		{Database: "b", Data: app.Page{Columns: []string{"query"}, Rows: []json.RawMessage{[]byte(`{"query":"x"}`)}, Limit: "max_result_bytes"}},
		{Database: "c", Data: app.Page{Columns: []string{"query"}}},
		{Database: "d", Authorized: true, Err: app.ErrExtensionNotInstalled("pg_stat_statements")},
	}}
	client, logs := connectWorkload(t, stub)
	res := callTool(t, client, "get_top_queries", map[string]any{"databases": []string{"a", "b"}, "sort_by": "total_time", "limit": 3})
	const want = `{"results":[` +
		`{"database":"a","ok":true,"data":{"queries":[{"query":"SELECT 1","calls":12345678901234567890}]}},` +
		`{"database":"b","ok":true,"data":{"queries":[{"query":"x"}]},"truncated":true},` +
		`{"database":"c","ok":true,"data":{"queries":[]}},` +
		`{"database":"d","ok":false,"error":{"code":"EXTENSION_NOT_INSTALLED","message":"The pg_stat_statements extension is not installed in this database. ` +
		`Install it with CREATE EXTENSION pg_stat_statements; the server also needs shared_preload_libraries = 'pg_stat_statements'.","retryable":false}}]}`
	// Exact text: the keys of a row keep the order of the columns, and numbers keep their digits.
	if res.IsError || text(t, res) != want {
		t.Errorf("result = %s", toJSON(t, res))
	}
	if len(stub.calls) != 1 || stub.calls[0] != "[a b] total_time 3" {
		t.Errorf("calls = %v", stub.calls)
	}
	// A missing extension is expected, as other refusals are: nothing is wrong with the server.
	if l := logs.String(); !strings.Contains(l, `"level":"DEBUG"`) || !strings.Contains(l, `"code":"EXTENSION_NOT_INSTALLED"`) || strings.Contains(l, `"level":"ERROR"`) {
		t.Errorf("logs = %s", l)
	}
}

func TestTopQueriesDefaultsAndErrors(t *testing.T) {
	stub := &stubWorkload{outcomes: []app.Outcome[app.Page]{{Data: app.Page{Columns: []string{"query"}}}}}
	client, _ := connectWorkload(t, stub)
	if res := callTool(t, client, "get_top_queries", nil); res.IsError {
		t.Errorf("result = %s", toJSON(t, res))
	}
	if len(stub.calls) != 1 || stub.calls[0] != "[] resources 10" {
		t.Errorf("calls = %v", stub.calls)
	}
	// Only an omitted sort_by gets the default: an empty one reaches the check, which refuses it.
	if res := callTool(t, client, "get_top_queries", map[string]any{"sort_by": ""}); res.IsError || stub.calls[1] != "[]  10" {
		t.Errorf("result = %s, calls = %v", toJSON(t, res), stub.calls)
	}
	stub.err = fault.New("INVALID_ARGUMENT", "limit must be at least 1.", false)
	res := callTool(t, client, "get_top_queries", map[string]any{"limit": 0})
	if !res.IsError || !strings.Contains(toJSON(t, res.StructuredContent), `"code":"INVALID_ARGUMENT"`) || stub.calls[2] != "[] resources 0" {
		t.Errorf("result = %s, calls = %v", toJSON(t, res), stub.calls)
	}
}
