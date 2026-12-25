package mcpserver

import (
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func getPrompt(t *testing.T, client *mcp.ClientSession, name string, args map[string]string) (string, error) {
	t.Helper()
	res, err := client.GetPrompt(t.Context(), &mcp.GetPromptParams{Name: name, Arguments: args})
	if err != nil {
		return "", err
	}
	if len(res.Messages) != 1 || res.Messages[0].Role != "user" {
		t.Fatalf("messages %s", toJSON(t, res.Messages))
	}
	return res.Messages[0].Content.(*mcp.TextContent).Text, nil
}

func TestPromptsList(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{})
	list, err := client.ListPrompts(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const database = `{"name":"database"}`
	assertJSON(t, toJSON(t, list.Prompts), `[
		{"name":"diagnose_slow_database","title":"Diagnose a Slow Database",
		 "description":"Find out why a database is slow, starting from its most expensive queries.","arguments":[`+database+`]},
		{"name":"health_review","title":"Database Health Review",
		 "description":"Review the health of a database and prioritise what to fix.","arguments":[`+database+`]},
		{"name":"tune_query","title":"Tune a Query","description":"Explain one query and propose indexes or a rewrite for it.",
		 "arguments":[{"name":"sql","required":true},`+database+`]}]`)
	if list.TTLMs != 300000 || list.CacheScope != "public" {
		t.Errorf("ttlMs = %d, cacheScope = %q", list.TTLMs, list.CacheScope)
	}
}

func TestPromptsText(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{})
	got, err := getPrompt(t, client, "health_review", nil)
	const health = "Review the health of this PostgreSQL database.\n\n1. Call `analyze_db_health` with health_type `all`.\n"
	if err != nil || !strings.HasPrefix(got, health) || !strings.HasSuffix(got, "Do not run anything that changes the database.") {
		t.Errorf("%q, %v", got, err)
	}
	// An empty name counts as none, as in the Python version.
	if again, err := getPrompt(t, client, "health_review", map[string]string{"database": ""}); err != nil || again != got {
		t.Errorf("%q, %v", again, err)
	}
	got, err = getPrompt(t, client, "diagnose_slow_database", map[string]string{"database": "app\"\n"})
	if err != nil || !strings.HasPrefix(got, "Find out why this PostgreSQL database is slow.") ||
		!strings.HasSuffix(got, "Do not run anything that changes the database.\n\nPass database=\"app\\\"\\n\" to every tool call.") {
		t.Errorf("%q, %v", got, err)
	}
	got, err = getPrompt(t, client, "tune_query", map[string]string{"sql": "SELECT 1", "database": "app"})
	if err != nil || !strings.HasPrefix(got, "Tune this PostgreSQL query:\n\nSELECT 1\n\n1. Call `explain_query` on it") ||
		!strings.HasSuffix(got, "Do not create anything in the database.\n\nPass database=\"app\" to every tool call.") {
		t.Errorf("%q, %v", got, err)
	}
}

func TestPromptsErrors(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{})
	for _, c := range []struct {
		name string
		args map[string]string
	}{{"tune_query", nil}, {"tune_query", map[string]string{"database": "app"}}, {"other", nil}} {
		_, err := getPrompt(t, client, c.name, c.args)
		if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); !ok || rpcErr.Code != jsonrpc.CodeInvalidParams {
			t.Errorf("%s %v: %v", c.name, c.args, err)
		}
	}
}

func TestPromptDatabaseCompletes(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{list: threeDatabases})
	res, err := client.Complete(t.Context(), &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: "tune_query"},
		Argument: mcp.CompleteParamsArgument{Name: "database", Value: "an"},
	})
	if err != nil || strings.Join(res.Completion.Values, ",") != "Analytics" {
		t.Errorf("%+v, %v", res, err)
	}
}
