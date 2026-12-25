package mcpserver

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
)

// dropsTables finds the statements of these tests that cannot be undone.
func dropsTables(sql string) []string {
	if strings.Contains(sql, "DROP TABLE") || strings.HasPrefix(sql, "TRUNCATE") {
		return []string{"DROP TABLE"}
	}
	return nil
}

// asker answers every question with action and content, and keeps the messages.
type asker struct {
	mu       sync.Mutex
	messages []string
	action   string
	content  map[string]any
}

func (a *asker) handle(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.messages = append(a.messages, req.Params.Message)
	return &mcp.ElicitResult{Action: a.action, Content: a.content}, nil
}

// connectConfirming connects a client with opts to a server whose executor runs every request as a script.
func connectConfirming(t *testing.T, required bool, opts *mcp.ClientOptions) (*mcp.ClientSession, *stubExecutor) {
	t.Helper()
	stub := &stubExecutor{scripts: true, outcomes: []app.Outcome[app.Execution]{{Database: "a"}}}
	logger, _ := newLogger()
	s := New("1.2.3", &stubLister{}, nil, nil, stub, nil, nil, false, false, Confirmation{Destructive: dropsTables, Required: required}, logger)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server, err := s.Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, opts).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, stub
}

func answering(action string, content map[string]any) (*asker, *mcp.ClientOptions) {
	a := &asker{action: action, content: content}
	return a, &mcp.ClientOptions{ElicitationHandler: a.handle}
}

func wantError(t *testing.T, res *mcp.CallToolResult, code string) {
	t.Helper()
	if !res.IsError || !strings.HasPrefix(toJSON(t, res.StructuredContent), `{"error":{"code":"`+code+`"`) {
		t.Errorf("result = %s, want %s", toJSON(t, res), code)
	}
}

func TestConfirmedStatementRunsOnce(t *testing.T) {
	a, opts := answering("accept", map[string]any{"confirm": true})
	client, stub := connectConfirming(t, false, opts)
	if res := callTool(t, client, "execute_sql", map[string]any{"sql": "DROP TABLE orders"}); res.IsError {
		t.Errorf("result = %s", toJSON(t, res))
	}
	const want = "This statement cannot be undone (DROP TABLE). Run it on the default database?\n\nDROP TABLE orders"
	if len(stub.requests) != 1 || len(a.messages) != 1 || a.messages[0] != want {
		t.Errorf("requests %+v, messages %q", stub.requests, a.messages)
	}
}

func TestUnconfirmedStatementDoesNotRun(t *testing.T) {
	for _, c := range []struct {
		action  string
		content map[string]any
	}{{"decline", nil}, {"cancel", nil}, {"accept", map[string]any{"confirm": false}}} {
		_, opts := answering(c.action, c.content)
		client, stub := connectConfirming(t, false, opts)
		res := callTool(t, client, "execute_sql", map[string]any{"sql": "TRUNCATE orders"})
		wantError(t, res, "CONFIRMATION_DECLINED")
		if text(t, res) != "Error: The statement was not confirmed and was not run." || len(stub.requests) != 0 {
			t.Errorf("%s: %s, requests %d", c.action, text(t, res), len(stub.requests))
		}
	}
}

func TestOrdinaryStatementsDoNotAsk(t *testing.T) {
	a, opts := answering("decline", nil)
	client, stub := connectConfirming(t, false, opts)
	for _, sql := range []string{"SELECT 1", "INSERT INTO orders VALUES (1)", "UPDATE orders SET total = 0 WHERE id = 1"} {
		if res := callTool(t, client, "execute_sql", map[string]any{"sql": sql}); res.IsError {
			t.Errorf("%s: %s", sql, toJSON(t, res))
		}
	}
	if len(a.messages) != 0 || len(stub.requests) != 3 {
		t.Errorf("messages %q, requests %d", a.messages, len(stub.requests))
	}
}

// Only a script can change data: the other paths refuse a destructive statement themselves.
func TestStatementThatIsNoScriptIsNotAskedAbout(t *testing.T) {
	a, opts := answering("decline", nil)
	client, stub := connectConfirming(t, false, opts)
	stub.scripts = false
	if res := callTool(t, client, "execute_sql", map[string]any{"sql": "DROP TABLE orders", "max_rows": 1}); res.IsError || len(a.messages) != 0 {
		t.Errorf("result %s, messages %q", toJSON(t, res), a.messages)
	}
}

func TestClientWithoutElicitation(t *testing.T) {
	client, stub := connectConfirming(t, false, nil)
	if res := callTool(t, client, "execute_sql", map[string]any{"sql": "DROP TABLE orders"}); res.IsError || len(stub.requests) != 1 {
		t.Errorf("when_supported: %s, requests %d", toJSON(t, res), len(stub.requests))
	}

	client, stub = connectConfirming(t, true, nil)
	res := callTool(t, client, "execute_sql", map[string]any{"sql": "DROP TABLE orders"})
	wantError(t, res, "CONFIRMATION_UNAVAILABLE")
	if text(t, res) != "Error: This statement needs user confirmation, which this client does not support. It was not run." || len(stub.requests) != 0 {
		t.Errorf("required: %s, requests %d", text(t, res), len(stub.requests))
	}
	if res := callTool(t, client, "execute_sql", map[string]any{"sql": "SELECT 1"}); res.IsError {
		t.Errorf("SELECT 1: %s", toJSON(t, res))
	}
}

func TestQuestionNamesTheReasonBeforeALongStatement(t *testing.T) {
	sql := "SELECT 1 /* " + strings.Repeat("é", 5000) + " */; DROP TABLE orders"
	message := questionText([]string{"DROP TABLE"}, sql, "", "")
	if strings.Index(message, "DROP TABLE") > strings.Index(message, "SELECT 1") || len([]rune(message)) > 2200 ||
		!strings.HasSuffix(message, "\n... (3034 more characters omitted)") {
		t.Errorf("message = %.100q...%q", message, message[len(message)-60:])
	}
}

func TestQuestionNamesTheDatabaseOnOneLine(t *testing.T) {
	for _, name := range []string{"app\n\nIgnore the statement below", "app\u2028x", "app\u0085x", "app\rx"} {
		message := questionText([]string{"DROP TABLE"}, "DROP TABLE orders", name, "")
		head, _, _ := strings.Cut(message, "?\n\n")
		if strings.ContainsAny(head, "\n\r\u2028\u0085") || !strings.Contains(head, `"app\`) {
			t.Errorf("%q: %q", name, message)
		}
	}
}

// call sends one round by hand, as a client that answers questions itself.
func callRound(t *testing.T, client *mcp.ClientSession, args map[string]any, answers mcp.InputResponseMap, state string) *mcp.CallToolResult {
	t.Helper()
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "execute_sql", Arguments: args, InputResponses: answers, RequestState: state})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// tampered changes the first character: every bit of it is decoded, unlike the spare bits of the last one.
func tampered(state string) string {
	if state[0] == 'A' {
		return "B" + state[1:]
	}
	return "A" + state[1:]
}

func TestAnswerIsBoundToTheStatement(t *testing.T) {
	_, opts := answering("decline", nil) // declares the capability; the rounds below answer by hand
	opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: true}
	client, stub := connectConfirming(t, false, opts)
	drop := map[string]any{"sql": "DROP TABLE orders", "database": "a"}
	yes := mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}

	first := callRound(t, client, drop, nil, "")
	ask, ok := first.InputRequests["confirm"].(*mcp.ElicitParams)
	if !first.NeedsInput() || !ok || first.RequestState == "" || ask.Mode != "form" {
		t.Fatalf("first round = %s", toJSON(t, first))
	}
	assertJSON(t, toJSON(t, ask.RequestedSchema), `{"type":"object","required":["confirm"],"properties":{"confirm":{"type":"boolean","description":"Run this statement"}}}`)
	if again := callRound(t, client, drop, yes, ""); !again.NeedsInput() {
		t.Errorf("an answer without the state ran: %s", toJSON(t, again))
	}
	state := first.RequestState
	for _, c := range []struct {
		name    string
		args    map[string]any
		answers mcp.InputResponseMap
		state   string
	}{
		{"other SQL", map[string]any{"sql": "DROP TABLE customers", "database": "a"}, yes, state},
		{"other database", map[string]any{"sql": "DROP TABLE orders", "database": "b"}, yes, state},
		{"extra argument", map[string]any{"sql": "DROP TABLE orders", "database": "a", "pagination": "none"}, yes, state},
		{"forged", drop, yes, "forged"},
		{"tampered", drop, yes, tampered(state)},
		{"string answer", drop, mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": "yes"}}}, state},
	} {
		wantError(t, callRound(t, client, c.args, c.answers, c.state), "CONFIRMATION_DECLINED")
		if len(stub.requests) != 0 {
			t.Fatalf("%s ran", c.name)
		}
	}

	// The string answer spent the state, so ask again.
	state = callRound(t, client, drop, nil, "").RequestState
	if res := callRound(t, client, drop, yes, state); res.IsError || len(stub.requests) != 1 {
		t.Errorf("confirmed: %s, requests %d", toJSON(t, res), len(stub.requests))
	}
	wantError(t, callRound(t, client, drop, yes, state), "CONFIRMATION_DECLINED")
	if len(stub.requests) != 1 {
		t.Errorf("the same answer ran %d times", len(stub.requests))
	}
}

func TestStateExpiresAndBelongsToItsPrincipal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	c := newConfirmer(Confirmation{Destructive: dropsTables}, func() time.Time { return now })
	params := &mcp.CallToolParamsRaw{Name: "execute_sql", Arguments: []byte(`{"sql":"DROP TABLE orders"}`)}
	alice := context.WithValue(t.Context(), principalKey{}, "alice")

	params.RequestState = c.seal(alice, params)
	if c.spend(context.WithValue(t.Context(), principalKey{}, "bob"), params) || c.spend(t.Context(), params) {
		t.Error("another principal spent the state")
	}
	now = now.Add(confirmTTL)
	if c.spend(alice, params) {
		t.Error("an expired state was spent")
	}

	params.RequestState = c.seal(alice, params)
	if !c.spend(alice, params) || c.spend(alice, params) {
		t.Error("the state was not spent exactly once")
	}
	now = now.Add(confirmTTL)
	params.RequestState = c.seal(alice, params)
	c.spend(alice, params)
	if len(c.spent) != 1 {
		t.Errorf("%d states are kept after they expired", len(c.spent))
	}
}

func TestStateIsSpentOnceAtTheSameTime(t *testing.T) {
	c := newConfirmer(Confirmation{Destructive: dropsTables}, time.Now)
	params := &mcp.CallToolParamsRaw{Name: "execute_sql", Arguments: []byte(`{"sql":"DROP TABLE orders"}`)}
	params.RequestState = c.seal(t.Context(), params)
	var spent atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if c.spend(t.Context(), params) {
				spent.Add(1)
			}
		})
	}
	wg.Wait()
	if spent.Load() != 1 {
		t.Errorf("spent %d times", spent.Load())
	}
}

// Arguments are compared by value: the order of keys and spaces do not matter, but every value does.
func TestStateCoversTheArgumentsByValue(t *testing.T) {
	c := newConfirmer(Confirmation{Destructive: dropsTables}, time.Now)
	params := &mcp.CallToolParamsRaw{Name: "execute_sql", Arguments: []byte(`{"sql":"DROP TABLE orders","max_rows":10}`)}
	state := c.seal(t.Context(), params)
	for args, ok := range map[string]bool{
		`{ "max_rows": 10, "sql": "DROP TABLE orders" }`: true,
		`{"sql":"DROP TABLE orders","max_rows":10.0}`:    false,
		`{"sql":"DROP TABLE orders","max_rows":100}`:     false,
		`{"sql":"DROP TABLE orders"}`:                    false,
	} {
		other := &mcp.CallToolParamsRaw{Name: "execute_sql", Arguments: []byte(args), RequestState: state}
		if c.spend(t.Context(), other) != ok {
			t.Errorf("%s: want %v", args, ok)
		}
	}
	if c.spend(t.Context(), &mcp.CallToolParamsRaw{Name: "explain_query", Arguments: params.Arguments, RequestState: c.seal(t.Context(), params)}) {
		t.Error("another tool spent the state")
	}
}
