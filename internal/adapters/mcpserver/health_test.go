package mcpserver

import (
	"context"
	"slices"
	"testing"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/health"
)

// stubHealth records the arguments of the calls and returns outcomes, or err.
type stubHealth struct {
	outcomes []app.Outcome[health.Report]
	err      error
	specs    []string
	names    [][]string
	cost     int
}

func (s *stubHealth) Analyze(_ context.Context, databases []string, spec string, cost func(health.Report) int) ([]app.Outcome[health.Report], error) {
	s.specs, s.names = append(s.specs, spec), append(s.names, databases)
	if len(s.outcomes) > 0 && s.outcomes[0].Err == nil {
		s.cost = cost(s.outcomes[0].Data)
	}
	return s.outcomes, s.err
}

func TestHealthToolDescribesEveryType(t *testing.T) {
	all, err := health.Types("all")
	if err != nil {
		t.Fatal(err)
	}
	var described []string
	for _, h := range healthTypes {
		described = append(described, h.name)
	}
	want := append(all, "all")
	slices.Sort(want)
	slices.Sort(described)
	if !slices.Equal(described, want) {
		t.Errorf("described %v, want %v", described, want)
	}
}

func TestHealthToolAnswersWithTheReport(t *testing.T) {
	stub := &stubHealth{outcomes: []app.Outcome[health.Report]{
		{Database: "a", Data: health.Report{Database: "a", Status: health.Warning, Findings: []health.Finding{{
			Check: "locks.blocking", HealthType: "locks", Scope: "database", Status: health.Warning, Summary: "s",
			Metrics: map[string]any{"count": nil}, Items: []map[string]any{{"waiting_pid": int64(1)}}, Truncated: true,
		}}}},
		{Database: "b", Authorized: true, Err: app.ErrDatabaseUnavailable()},
	}}
	logger, logs := newLogger()
	client, err := connectTo(t, New("1.2.3", &stubLister{}, nil, stub, nil, nil, nil, true, false, Confirmation{}, logger), nil)
	if err != nil {
		t.Fatal(err)
	}
	res := callTool(t, client, "analyze_db_health", map[string]any{"databases": []string{"a", "b"}})
	assertAnswer(t, res, false, `{"results":[`+
		`{"database":"a","ok":true,"data":{"database":"a","status":"warning","findings":[{"check":"locks.blocking","health_type":"locks",`+
		`"scope":"database","status":"warning","summary":"s","metrics":{"count":null},"items":[{"waiting_pid":1}],"truncated":true}]}},`+
		`{"database":"b","ok":false,"error":{"code":"DATABASE_UNAVAILABLE","message":"The database is temporarily unavailable.","retryable":true}}]}`)
	if !slices.Equal(stub.specs, []string{"all"}) || !slices.Equal(stub.names[0], []string{"a", "b"}) || stub.cost == 0 {
		t.Errorf("specs %v, names %v, cost %d", stub.specs, stub.names, stub.cost)
	}
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "analyze_db_health", ErrorType: "*fault.Error", Code: "DATABASE_UNAVAILABLE", Database: "b"})

	callTool(t, client, "analyze_db_health", map[string]any{"health_type": "index, buffer"})
	// Only an omitted health_type means all: an empty one reaches the check of the types, which refuses it.
	callTool(t, client, "analyze_db_health", map[string]any{"health_type": ""})
	if !slices.Equal(stub.specs, []string{"all", "index, buffer", ""}) || stub.names[1] != nil {
		t.Errorf("specs %q, names %v", stub.specs, stub.names)
	}
}

func TestHealthToolInvalidTypeIsAClientMistake(t *testing.T) {
	_, err := health.Types("s3cret")
	logger, logs := newLogger()
	client, cerr := connectTo(t, New("1.2.3", &stubLister{}, nil, &stubHealth{err: err}, nil, nil, nil, true, false, Confirmation{}, logger), nil)
	if cerr != nil {
		t.Fatal(cerr)
	}
	res := callTool(t, client, "analyze_db_health", map[string]any{"health_type": "s3cret"})
	if !res.IsError || toJSON(t, res.StructuredContent) == "" {
		t.Fatalf("result = %s", toJSON(t, res))
	}
	assertJSON(t, toJSON(t, res.StructuredContent), `{"error":{"code":"INVALID_HEALTH_TYPE","message":"Invalid health types provided. Valid values are: `+
		`all, bloat, buffer, checkpoint, connection, constraint, database, index, locks, replication, sequence, transactions, vacuum. `+
		`Please try again with a comma-separated list of valid health types.","retryable":false}}`)
	assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "analyze_db_health", ErrorType: "*fault.Error", Code: "INVALID_HEALTH_TYPE"})
}
