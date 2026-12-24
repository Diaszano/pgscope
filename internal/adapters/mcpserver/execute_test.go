package mcpserver

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

// stubExecutor records the requests and answers with outcomes.
type stubExecutor struct {
	outcomes []app.Outcome[app.Execution]
	err      error
	requests []app.ExecuteRequest
}

func (s *stubExecutor) Execute(_ context.Context, r app.ExecuteRequest) ([]app.Outcome[app.Execution], error) {
	s.requests = append(s.requests, r)
	return s.outcomes, s.err
}

func connectExecutor(t *testing.T, e Executor, readOnly bool) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	client, err := connectTo(t, New("1.2.3", &stubLister{}, nil, e, readOnly, logger), nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, logs
}

func TestExecuteToolDefinition(t *testing.T) {
	for _, c := range []struct {
		readOnly           bool
		title, description string
		annotations        string
	}{
		{true, "Execute SQL (Read-Only)", "Execute a read-only SQL query", `{"idempotentHint":false,"readOnlyHint":true,"title":"Execute SQL (Read-Only)"}`},
		{false, "Execute SQL", "Execute any SQL query. Statements that cannot be undone (DROP, TRUNCATE, DELETE or UPDATE without WHERE) " +
			"ask the user for confirmation first when the client supports it.", `{"destructiveHint":true,"idempotentHint":false,"readOnlyHint":false,"title":"Execute SQL"}`},
	} {
		client, _ := connectExecutor(t, &stubExecutor{}, c.readOnly)
		list, err := client.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range list.Tools {
			if tool.Name != "execute_sql" {
				continue
			}
			if tool.Description != c.description {
				t.Errorf("description = %q", tool.Description)
			}
			assertJSON(t, toJSON(t, tool.Annotations), c.annotations)
			schema := toJSON(t, tool.OutputSchema)
			for _, part := range []string{`"rows":{"items":{"type":"object"},"type":["null","array"]}`, `"limit_reached":{"type":["null","string"]}`, `"required":["results"]`} {
				if !strings.Contains(schema, part) {
					t.Errorf("output schema %s has no %s", schema, part)
				}
			}
		}
	}
}

func TestExecuteAnswer(t *testing.T) {
	maxRows := "max_rows"
	stub := &stubExecutor{outcomes: []app.Outcome[app.Execution]{
		{Database: "a", Data: app.Execution{
			Page:    app.Page{Columns: []string{"z", "a"}, Rows: []json.RawMessage{[]byte(`{"z":12345678901234567890,"a":"x"}`)}, Limit: maxRows},
			Elapsed: 1500 * time.Microsecond,
		}},
		{Database: "b", Data: app.Execution{Page: app.Page{Columns: []string{}}, Command: "UPDATE 3"}},
		{Database: "c", Data: app.Execution{Page: app.Page{Columns: []string{"a"}}, Command: "SELECT 0"}},
		{Database: "e", Data: app.Execution{Page: app.Page{Columns: []string{"v"}, Limit: "max_result_bytes"}, Command: "INSERT 0 1"}},
		{Database: "d", Authorized: true, Err: fault.New("SQL_VALIDATION_FAILED", "m", false)},
	}}
	client, logs := connectExecutor(t, stub, false)
	res := callTool(t, client, "execute_sql", map[string]any{"sql": "SELECT 1", "databases": []string{"a", "b"}, "max_rows": 5, "timeout_seconds": 7})
	const want = `{"results":[` +
		`{"database":"a","ok":true,"data":{"rows":[{"z":12345678901234567890,"a":"x"}],"returned_rows":1,"truncated":true,"limit_reached":"max_rows","execution_time_ms":1}},` +
		`{"database":"b","ok":true,"data":{"rows":[],"returned_rows":0,"truncated":false,"limit_reached":null,"execution_time_ms":0,"command":"UPDATE 3"}},` +
		`{"database":"c","ok":true,"data":{"rows":[],"returned_rows":0,"truncated":false,"limit_reached":null,"execution_time_ms":0}},` +
		`{"database":"e","ok":true,"data":{"rows":[],"returned_rows":0,"truncated":true,"limit_reached":"max_result_bytes","execution_time_ms":0,"command":"INSERT 0 1"}},` +
		`{"database":"d","ok":false,"error":{"code":"SQL_VALIDATION_FAILED","message":"m","retryable":false}}]}`
	// Exact text: the keys of a row keep the order of the columns, and numbers keep their digits.
	if res.IsError || text(t, res) != want {
		t.Errorf("result = %s", toJSON(t, res))
	}
	assertJSON(t, toJSON(t, res.StructuredContent), want)
	five, seven := 5, 7
	if wantRequest := (app.ExecuteRequest{SQL: "SELECT 1", Databases: []string{"a", "b"}, MaxRows: &five, TimeoutSeconds: &seven}); !reflect.DeepEqual(stub.requests, []app.ExecuteRequest{wantRequest}) {
		t.Errorf("requests = %+v", stub.requests)
	}
	assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "execute_sql", ErrorType: "*fault.Error", Code: "SQL_VALIDATION_FAILED", Database: "d"})
}

func TestExecuteErrorsOfTheClientAreLoggedAtDebug(t *testing.T) {
	for _, code := range []string{"SQL_VALIDATION_FAILED", "INVALID_QUERY_OPTIONS", "LIMIT_EXCEEDED"} {
		client, logs := connectExecutor(t, &stubExecutor{err: fault.New(code, "m", false)}, true)
		res := callTool(t, client, "execute_sql", map[string]any{"sql": "x"})
		if !res.IsError || text(t, res) != "Error: m" {
			t.Errorf("result = %s", toJSON(t, res))
		}
		assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "execute_sql", ErrorType: "*fault.Error", Code: code})
	}
}

func TestExecuteAllDatabasesFailed(t *testing.T) {
	client, _ := connectExecutor(t, &stubExecutor{outcomes: []app.Outcome[app.Execution]{{Database: "a", Err: app.ErrQueryTimeout()}}}, true)
	res := callTool(t, client, "execute_sql", map[string]any{"sql": "x"})
	assertAnswer(t, res, true, `{"results":[{"database":"a","ok":false,"error":{"code":"QUERY_TIMEOUT","message":"The query exceeded its time limit.","retryable":true}}]}`)
}

func TestInvalidExecuteArgumentsNeverReachTheExecutor(t *testing.T) {
	for _, c := range []struct {
		name    string
		args    map[string]any
		message string
	}{
		{"sql too long", map[string]any{"sql": strings.Repeat("x", 1<<20+1)}, "sql must have at most 1 MiB."},
		{"both targets", map[string]any{"sql": "x", "database": "a", "databases": []string{"b"}}, "Use either database or databases, not both."},
		{"missing sql", map[string]any{}, "The arguments do not match the input schema of this tool."},
		{"max_rows not an integer", map[string]any{"sql": "x", "max_rows": 1.5}, "The arguments do not match the input schema of this tool."},
		{"timeout_seconds a string", map[string]any{"sql": "x", "timeout_seconds": "s3cret"}, "The arguments do not match the input schema of this tool."},
	} {
		t.Run(c.name, func(t *testing.T) {
			stub := &stubExecutor{}
			client, logs := connectExecutor(t, stub, true)
			res := callTool(t, client, "execute_sql", c.args)
			if !res.IsError || text(t, res) != "Error: "+c.message || len(stub.requests) != 0 {
				t.Errorf("result = %.200s, requests %d", toJSON(t, res), len(stub.requests))
			}
			assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "execute_sql", ErrorType: "*fault.Error", Code: "INVALID_ARGUMENT"})
		})
	}
	stub := &stubExecutor{outcomes: []app.Outcome[app.Execution]{{Database: "a"}}}
	client, _ := connectExecutor(t, stub, true)
	if res := callTool(t, client, "execute_sql", map[string]any{"sql": strings.Repeat("x", 1<<20)}); res.IsError || len(stub.requests) != 1 {
		t.Errorf("1 MiB of SQL was refused: %.200s", toJSON(t, res))
	}
}
