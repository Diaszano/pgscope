package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/database"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const internalErrorJSON = `{"error":{"code":"INTERNAL_ERROR","message":"The operation failed.","retryable":false}}`

// stubLister records the refresh flag of every call. A nil list returns one database.
type stubLister struct {
	list func(ctx context.Context) ([]app.DatabaseInfo, error)

	mu    sync.Mutex
	calls []bool
}

func (s *stubLister) List(ctx context.Context, refresh bool) ([]app.DatabaseInfo, error) {
	s.mu.Lock()
	s.calls = append(s.calls, refresh)
	s.mu.Unlock()
	if s.list != nil {
		return s.list(ctx)
	}
	name := "app"
	return []app.DatabaseInfo{{Name: &name, IsDefault: true, ConnectionState: database.NotConnected}}, nil
}

func (s *stubLister) recorded() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// syncBuffer is a log sink that server goroutines and the test can share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newLogger() (*slog.Logger, *syncBuffer) {
	logs := &syncBuffer{}
	return slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})), logs
}

func connect(t *testing.T, lister DatabaseLister, opts *mcp.ClientSessionOptions) (*mcp.ClientSession, *syncBuffer, error) {
	t.Helper()
	logger, logs := newLogger()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server, err := New("1.2.3", lister, logger).Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), clientSide, opts)
	if err == nil {
		t.Cleanup(func() { _ = client.Close() })
	}
	return client, logs, err
}

func mustConnect(t *testing.T, lister DatabaseLister) (*mcp.ClientSession, *syncBuffer) {
	t.Helper()
	client, logs, err := connect(t, lister, nil)
	if err != nil {
		t.Fatal(err)
	}
	return client, logs
}

func callListDatabases(t *testing.T, client *mcp.ClientSession, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_databases", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertJSON(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("invalid JSON %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func text(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("got %d content blocks, want 1", len(res.Content))
	}
	c, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return c.Text
}

func assertInternalError(t *testing.T, res *mcp.CallToolResult) {
	t.Helper()
	if !res.IsError {
		t.Error("isError is false")
	}
	if got := text(t, res); got != "Error: The operation failed." {
		t.Errorf("text = %q", got)
	}
	assertJSON(t, toJSON(t, res.StructuredContent), internalErrorJSON)
}

func TestListDatabasesTool(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{})
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 {
		t.Fatalf("got %d tools, want 1", len(list.Tools))
	}
	tool := list.Tools[0]
	const description = "List the databases this server can use, with the default, connection state and whether the catalog is stale. " +
		"Never opens connections. Pass refresh=true to re-query the catalog."
	if tool.Name != "list_databases" || tool.Description != description {
		t.Errorf("name = %q, description = %q", tool.Name, tool.Description)
	}
	if tool.Annotations == nil || tool.Annotations.Title != "List Databases" || !tool.Annotations.ReadOnlyHint {
		t.Errorf("annotations = %+v", tool.Annotations)
	}

	res := callListDatabases(t, client, nil)
	const want = `{"databases":[{"name":"app","is_default":true,"connection_state":"not_connected","catalog_stale":false}]}`
	if res.IsError {
		t.Error("isError is true")
	}
	assertJSON(t, toJSON(t, res.StructuredContent), want)
	assertJSON(t, text(t, res), want)
}

func TestUnnamedDatabaseIsNull(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) {
		return []app.DatabaseInfo{{IsDefault: true, ConnectionState: database.NotConnected, CatalogStale: true}}, nil
	}})
	res := callListDatabases(t, client, nil)
	assertJSON(t, toJSON(t, res.StructuredContent),
		`{"databases":[{"name":null,"is_default":true,"connection_state":"not_connected","catalog_stale":true}]}`)
}

func TestNoDatabasesIsAnEmptyList(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) { return nil, nil }})
	assertJSON(t, toJSON(t, callListDatabases(t, client, nil).StructuredContent), `{"databases":[]}`)
}

func TestRefreshReachesTheCatalog(t *testing.T) {
	lister := &stubLister{}
	client, _ := mustConnect(t, lister)
	callListDatabases(t, client, map[string]any{"refresh": true})
	callListDatabases(t, client, nil)
	if got := lister.recorded(); !slices.Equal(got, []bool{true, false}) {
		t.Errorf("refresh values = %v, want [true false]", got)
	}
}

func TestPublicErrorShape(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) {
		return nil, fmt.Errorf("listing: %w", fault.New("DATABASE_UNAVAILABLE", "m", true))
	}})
	res := callListDatabases(t, client, nil)
	if !res.IsError {
		t.Error("isError is false")
	}
	if got := text(t, res); got != "Error: m" {
		t.Errorf("text = %q", got)
	}
	assertJSON(t, toJSON(t, res.StructuredContent), `{"error":{"code":"DATABASE_UNAVAILABLE","message":"m","retryable":true}}`)
}

func TestUnknownErrorIsHidden(t *testing.T) {
	client, logs := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) {
		return nil, errors.New("password=s3cret")
	}})
	res := callListDatabases(t, client, nil)
	assertInternalError(t, res)
	if strings.Contains(toJSON(t, res), "s3cret") || strings.Contains(logs.String(), "s3cret") {
		t.Errorf("the secret leaked: result %s, logs %s", toJSON(t, res), logs)
	}
	assertLogged(t, logs, "ERROR", "list_databases", "*errors.errorString")
}

func assertLogged(t *testing.T, logs *syncBuffer, level, operation, errorType string) {
	t.Helper()
	var record struct {
		Level     string `json:"level"`
		Operation string `json:"operation"`
		ErrorType string `json:"error_type"`
	}
	if err := json.Unmarshal([]byte(logs.String()), &record); err != nil {
		t.Fatalf("want exactly one log record, got %q: %v", logs, err)
	}
	if record.Level != level || record.Operation != operation || record.ErrorType != errorType {
		t.Errorf("log record = %+v", record)
	}
}

func TestPanicBecomesAnError(t *testing.T) {
	for _, c := range []struct {
		value     any
		errorType string
	}{
		{"password=s3cret", "string"},
		{errors.New("password=s3cret"), "*errors.errorString"},
	} {
		t.Run(c.errorType, func(t *testing.T) {
			first := true
			client, logs := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) {
				if first {
					first = false
					panic(c.value)
				}
				return nil, nil
			}})
			res := callListDatabases(t, client, nil)
			assertInternalError(t, res)
			if strings.Contains(logs.String(), "s3cret") || strings.Contains(logs.String(), "goroutine") {
				t.Errorf("the panic leaked: %s", logs)
			}
			assertLogged(t, logs, "ERROR", "list_databases", c.errorType)
			if next := callListDatabases(t, client, nil); next.IsError {
				t.Error("the call after the panic failed")
			}
		})
	}
}

func TestPanicOutsideAToolBecomesAProtocolError(t *testing.T) {
	logger, logs := newLogger()
	handler := recoverPanics(logger)(func(context.Context, string, mcp.Request) (mcp.Result, error) { panic("s3cret") })
	res, err := handler(t.Context(), "tools/list", &mcp.ListToolsRequest{})
	if res != nil || err == nil || !strings.Contains(err.Error(), "The operation failed.") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v, %v", res, err)
	}
	assertLogged(t, logs, "ERROR", "tools/list", "string")
}

func TestCancellationIsNotLoggedAsAnError(t *testing.T) {
	logger, logs := newLogger()
	errorResult(fmt.Errorf("listing: %w", context.Canceled), "list_databases", logger)
	assertLogged(t, logs, "DEBUG", "list_databases", "*fmt.wrapError")
}

func TestToolListIsCacheable(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{})
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if list.TTLMs != 300000 || list.CacheScope != "public" {
		t.Errorf("ttlMs = %d, cacheScope = %q", list.TTLMs, list.CacheScope)
	}
}

func TestOldProtocolIsRejected(t *testing.T) {
	lister := &stubLister{}
	_, _, err := connect(t, lister, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err == nil {
		t.Fatal("the old protocol was accepted")
	}
	// The supported versions travel in the data of the JSON-RPC error.
	rpcErr, ok := errors.AsType[*jsonrpc.Error](err)
	if !ok || rpcErr.Code != mcp.CodeUnsupportedProtocolVersion || !strings.Contains(string(rpcErr.Data), "2026-07-28") {
		t.Errorf("error does not name the supported version: %v", err)
	}
	if calls := lister.recorded(); len(calls) != 0 {
		t.Errorf("List was called %d times", len(calls))
	}
}
