package mcpserver

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

func TestExplainToolOfTheUnrestrictedMode(t *testing.T) {
	client, _ := connectExecutor(t, &stubExecutor{}, false)
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "explain_query" {
			assertJSON(t, toJSON(t, tool.Annotations), `{"destructiveHint":true,"idempotentHint":false,"readOnlyHint":false,"title":"Explain Query"}`)
			if schema := toJSON(t, tool.OutputSchema); !strings.Contains(schema, `"plan":{"type":"object"}`) {
				t.Errorf("output schema %s", schema)
			}
		}
	}
}

func TestExplainAnswer(t *testing.T) {
	stub := &stubExecutor{explanations: []app.Outcome[app.Explanation]{
		{Database: "a", Data: app.Explanation{Plan: json.RawMessage(`{"Plan":{"Node Type":"Result","Total Cost":0.01}}`), Text: "→ Result"}},
		{Database: "c", Data: app.Explanation{Plan: json.RawMessage(`{}`), Truncated: true}},
		{Database: "b", Authorized: true, Err: fault.New("EXTENSION_NOT_INSTALLED", "m", false)},
	}}
	client, _ := connectExecutor(t, stub, true)
	res := callTool(t, client, "explain_query", map[string]any{
		"sql": "SELECT 1", "databases": []string{"a", "b"},
		"hypothetical_indexes": []map[string]any{{"table": "t", "columns": []string{"a", "b"}}, {"table": "u", "columns": []string{"c"}, "using": "hash"}},
	})
	// Exact text: the keys of the plan keep the order of PostgreSQL.
	const want = `{"results":[{"database":"a","ok":true,"data":{"plan":{"Plan":{"Node Type":"Result","Total Cost":0.01}},"text":"→ Result"}},` +
		`{"database":"c","ok":true,"data":{"plan":{},"text":""},"truncated":true},` +
		`{"database":"b","ok":false,"error":{"code":"EXTENSION_NOT_INSTALLED","message":"m","retryable":false}}]}`
	if res.IsError || text(t, res) != want {
		t.Errorf("result = %s", toJSON(t, res))
	}
	wantRequest := app.ExplainRequest{SQL: "SELECT 1", Databases: []string{"a", "b"}, Indexes: []app.HypotheticalIndex{
		{Table: "t", Columns: []string{"a", "b"}}, {Table: "u", Columns: []string{"c"}, Using: "hash"},
	}}
	if !reflect.DeepEqual(stub.explains, []app.ExplainRequest{wantRequest}) {
		t.Errorf("requests = %+v", stub.explains)
	}
}

func TestExplainRefusesALongStatement(t *testing.T) {
	stub := &stubExecutor{}
	client, _ := connectExecutor(t, stub, true)
	res := callTool(t, client, "explain_query", map[string]any{"sql": strings.Repeat("x", maxSQLBytes+1)})
	wantError(t, res, "INVALID_ARGUMENT")
	if len(stub.explains) != 0 {
		t.Errorf("requests = %+v", stub.explains)
	}
}

func TestExplainCapsTheHypotheticalIndexes(t *testing.T) {
	one := map[string]any{"table": "t", "columns": []string{"a"}}
	many := make([]map[string]any, maxIndexes+1)
	for i := range many {
		many[i] = one
	}
	long := []map[string]any{{"table": "t", "columns": []string{strings.Repeat("a", maxIndexBytes)}}}
	for _, indexes := range [][]map[string]any{many, long} {
		stub := &stubExecutor{}
		client, _ := connectExecutor(t, stub, true)
		res := callTool(t, client, "explain_query", map[string]any{"sql": "SELECT 1", "hypothetical_indexes": indexes})
		wantError(t, res, "INVALID_ARGUMENT")
		if len(stub.explains) != 0 {
			t.Errorf("%d indexes reached the executor", len(stub.explains[0].Indexes))
		}
	}
}

func TestExplainSaysWhenSampledValuesRun(t *testing.T) {
	a, opts := answering("decline", nil)
	client, stub := connectConfirming(t, false, opts)
	stub.confirms, stub.sampled = true, true
	callTool(t, client, "explain_query", map[string]any{"sql": "DROP TABLE orders", "analyze": true})
	const question = "This statement cannot be undone (DROP TABLE). Run it on the default database? " +
		"Each $n parameter is replaced by a sampled value before it runs.\n\nDROP TABLE orders"
	if len(a.messages) != 1 || a.messages[0] != question {
		t.Errorf("messages %q", a.messages)
	}
}

func TestExplainAsksOnlyWhenTheStatementRuns(t *testing.T) {
	for _, confirms := range []bool{true, false} {
		a, opts := answering("decline", nil)
		client, stub := connectConfirming(t, false, opts)
		stub.confirms = confirms
		stub.explanations = []app.Outcome[app.Explanation]{{Database: "a", Data: app.Explanation{Plan: json.RawMessage(`{}`)}}}
		res := callTool(t, client, "explain_query", map[string]any{"sql": "DROP TABLE orders", "analyze": true, "database": "a"})
		if confirms {
			wantError(t, res, "CONFIRMATION_DECLINED")
			const question = `This statement cannot be undone (DROP TABLE). Run it on "a"?` + "\n\nDROP TABLE orders"
			if len(stub.explains) != 0 || len(a.messages) != 1 || a.messages[0] != question {
				t.Errorf("requests %+v, messages %q", stub.explains, a.messages)
			}
			continue
		}
		if res.IsError || len(stub.explains) != 1 || len(a.messages) != 0 {
			t.Errorf("result %s, messages %q", toJSON(t, res), a.messages)
		}
	}
}
