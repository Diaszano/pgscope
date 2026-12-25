package mcpserver

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/indexing"
)

// stubIndexes records each request, reports progress when the client asked for it, and answers with outcomes.
type stubIndexes struct {
	outcomes []app.Outcome[app.IndexAnalysis]
	requests []app.IndexRequest
	costs    []int
}

func (s *stubIndexes) Indexes(_ context.Context, r app.IndexRequest, cost func(app.IndexAnalysis) int) ([]app.Outcome[app.IndexAnalysis], error) {
	s.requests = append(s.requests, r)
	for _, o := range s.outcomes {
		s.costs = append(s.costs, cost(o.Data))
	}
	if r.Progress != nil {
		r.Progress(1.5, 30, "Generating index candidates")
	}
	return s.outcomes, nil
}

func connectIndexes(t *testing.T, x Indexes, includeTrace bool, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	logger, _ := newLogger()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server, err := New("1.2.3", &stubLister{}, nil, nil, nil, nil, x, true, includeTrace, Confirmation{}, logger).Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, opts).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestIndexesAnswer(t *testing.T) {
	rec := func(table string, columns []string, longText bool, alone, after indexing.Benefit, size int64) app.IndexRecommendation {
		return app.IndexRecommendation{
			Recommendation: indexing.Recommendation{
				Candidate: indexing.Candidate{Index: indexing.Index{Table: table, Columns: columns, Using: "btree"}, LongText: longText},
				Size:      size, Alone: alone, AfterPrevious: after,
			},
			Definition: "CREATE INDEX ON " + table + " USING btree (" + strings.Join(columns, ", ") + ")",
		}
	}
	stub := &stubIndexes{outcomes: []app.Outcome[app.IndexAnalysis]{
		{Database: "a", Data: app.IndexAnalysis{
			Recommendations: []app.IndexRecommendation{
				rec("orders", []string{"customer_id"}, false, indexing.Benefit{Base: 100.04, New: 10.06, Multiple: 9.944}, indexing.Benefit{Base: 100.04, New: 10.06, Multiple: 9.944}, 8192),
				rec("orders", []string{"note"}, true, indexing.Benefit{Base: 100.04, New: 0, Multiple: 1e6}, indexing.Benefit{Base: 10.06, New: 0, Multiple: 1e6}, 100),
			},
			Impact:  []app.QueryImpact{{SQL: "SELECT 1", Base: 100.04, New: 0, Multiple: 1e6, Before: "→ Seq Scan", After: "→ Index Scan", Diff: "PLAN CHANGES:"}},
			Skipped: []app.Skipped{{Query: "UPDATE t SET a = 1", Reason: "Only SELECT queries can be analyzed."}},
			Trace:   []string{"Base: cost 100.04"},
		}},
		{Database: "b", Data: app.IndexAnalysis{Truncated: true}},
		{Database: "c", Authorized: true, Err: app.ErrStatisticsMissing()},
	}}
	client := connectIndexes(t, stub, true, nil)
	res := callTool(t, client, "analyze_query_indexes", map[string]any{"queries": []string{"SELECT 1"}, "databases": []string{"a", "b", "c"}})
	want := `{"results":[{"database":"a","ok":true,"data":{` +
		`"summary":{"total_recommendations":2,"base_cost":100,"new_cost":0,"total_size_bytes":8292,"improvement_multiple":1000000},` +
		`"recommendations":[{"index_apply_order":1,"index_target_table":"orders","index_target_columns":["customer_id"],` +
		`"benefit_of_this_index_only":{"improvement_multiple":9.9,"base_cost":100,"new_cost":10.1},` +
		`"benefit_after_previous_indexes":{"improvement_multiple":9.9,"base_cost":100,"new_cost":10.1},` +
		`"index_estimated_size_bytes":8192,"index_definition":"CREATE INDEX ON orders USING btree (customer_id)"},` +
		`{"index_apply_order":2,"index_target_table":"orders","index_target_columns":["note"],` +
		`"benefit_of_this_index_only":{"improvement_multiple":1000000,"base_cost":100,"new_cost":0},` +
		`"benefit_after_previous_indexes":{"improvement_multiple":1000000,"base_cost":10.1,"new_cost":0},` +
		`"index_estimated_size_bytes":100,"index_definition":"CREATE INDEX ON orders USING btree (note)",` +
		`"warning":"` + longTextWarning + `"}],` +
		`"query_impact":[{"query":"SELECT 1","base_cost":100,"new_cost":0,"improvement_multiple":1000000,` +
		`"before_explain_plan":"→ Seq Scan","after_explain_plan":"→ Index Scan","explain_plan_diff":"PLAN CHANGES:"}],` +
		`"skipped_queries":[{"query":"UPDATE t SET a = 1","reason":"Only SELECT queries can be analyzed."}],"_trace":["Base: cost 100.04"]}},` +
		`{"database":"b","ok":true,"data":{"recommendations":[],"skipped_queries":[]},"truncated":true},` +
		`{"database":"c","ok":false,"error":{"code":"STATISTICS_MISSING","message":"` + app.ErrStatisticsMissing().Message + `","retryable":false}}]}`
	assertAnswer(t, res, false, want)
	if len(stub.requests) != 1 || !stub.requests[0].Trace || stub.requests[0].BudgetMB != 10000 || stub.requests[0].Progress != nil ||
		strings.Join(stub.requests[0].Queries, ";") != "SELECT 1" {
		t.Errorf("requests %+v", stub.requests)
	}
	// The cost is the one of the data as it is answered.
	if want := len(toJSON(t, toIndexes(stub.outcomes[0].Data))); stub.costs[0] < want {
		t.Errorf("cost %d below the size %d", stub.costs[0], want)
	}
}

func TestIndexesDefaultsAndChecks(t *testing.T) {
	stub := &stubIndexes{outcomes: []app.Outcome[app.IndexAnalysis]{{Database: "a"}}}
	client := connectIndexes(t, stub, false, nil)
	if res := callTool(t, client, "analyze_workload_indexes", map[string]any{"max_index_size_mb": 0, "method": "dta"}); res.IsError {
		t.Fatalf("result %s", toJSON(t, res))
	}
	if r := stub.requests[0]; r.Queries != nil || r.BudgetMB != 0 || r.Trace || r.Databases != nil {
		t.Errorf("request %+v", r)
	}
	tooMany := make([]string, 11)
	for i := range tooMany {
		tooMany[i] = "SELECT 1"
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"analyze_workload_indexes", map[string]any{"method": "other"}},
		{"analyze_workload_indexes", map[string]any{"database": ""}},
		{"analyze_query_indexes", map[string]any{"queries": []string{}}},
		{"analyze_query_indexes", map[string]any{"queries": tooMany}},
		{"analyze_query_indexes", map[string]any{"queries": []string{strings.Repeat("x", maxSQLBytes+1)}}},
		{"analyze_query_indexes", map[string]any{}},
	} {
		res := callTool(t, client, c.tool, c.args)
		wantError(t, res, "INVALID_ARGUMENT")
		if strings.Contains(text(t, res), "other") {
			t.Errorf("%v: the error repeats the value: %s", c.args, text(t, res))
		}
	}
	if len(stub.requests) != 1 {
		t.Errorf("%d requests reached the analysis", len(stub.requests))
	}
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if strings.HasPrefix(tool.Name, "analyze_") && strings.HasSuffix(tool.Name, "_indexes") {
			schema := toJSON(t, tool.InputSchema)
			if !strings.Contains(schema, `"method":{"default":"dta","description":"Method to use for analysis","enum":["dta"]`) ||
				!strings.Contains(schema, `"max_index_size_mb":{"default":10000,`) {
				t.Errorf("%s: input schema %s", tool.Name, schema)
			}
		}
	}
}

func TestIndexesReportProgressToTheClientThatAsked(t *testing.T) {
	var mu sync.Mutex
	var seen []mcp.ProgressNotificationParams
	opts := &mcp.ClientOptions{ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, *req.Params)
	}}
	stub := &stubIndexes{outcomes: []app.Outcome[app.IndexAnalysis]{{Database: "a"}}}
	client := connectIndexes(t, stub, false, opts)
	for _, tool := range []string{"analyze_workload_indexes", "analyze_query_indexes"} {
		params := &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"queries": []string{"SELECT 1"}}}
		if tool == "analyze_workload_indexes" {
			params.Arguments = map[string]any{}
		}
		params.SetProgressToken("token-" + tool)
		if res, err := client.CallTool(t.Context(), params); err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", tool, err, res)
		}
	}
	// Notifications are handled apart from the answers: wait for the last one.
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n == 4 {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 4 {
		t.Fatalf("notifications %+v", seen)
	}
	for i, tool := range []string{"analyze_workload_indexes", "analyze_query_indexes"} {
		first, last := seen[2*i], seen[2*i+1]
		if first.ProgressToken != "token-"+tool || first.Progress != 1.5 || first.Total != 30 || first.Message != "Generating index candidates" ||
			last.ProgressToken != "token-"+tool || last.Progress != 30 || last.Total != 30 || last.Message != "Analysis complete" {
			t.Errorf("%s: %+v, %+v", tool, first, last)
		}
	}
	// Without a token, the analysis gets no reporter.
	callTool(t, client, "analyze_workload_indexes", nil)
	if stub.requests[len(stub.requests)-1].Progress != nil {
		t.Error("a reporter without a token")
	}
}
