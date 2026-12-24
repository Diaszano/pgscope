package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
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
	client, err := connectTo(t, New("1.2.3", lister, logger), opts)
	return client, logs, err
}

func connectTo(t *testing.T, s *mcp.Server, opts *mcp.ClientSessionOptions) (*mcp.ClientSession, error) {
	t.Helper()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server, err := s.Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), clientSide, opts)
	if err == nil {
		t.Cleanup(func() { _ = client.Close() })
	}
	return client, err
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
	client, logs := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) {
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
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "list_databases", ErrorType: "*fault.Error", Code: "DATABASE_UNAVAILABLE"})
}

func TestUnknownErrorIsHidden(t *testing.T) {
	client, logs := mustConnect(t, &stubLister{list: func(context.Context) ([]app.DatabaseInfo, error) {
		return nil, fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", errors.New("password=s3cret")))
	}})
	res := callListDatabases(t, client, nil)
	assertInternalError(t, res)
	if strings.Contains(toJSON(t, res), "s3cret") || strings.Contains(logs.String(), "s3cret") {
		t.Errorf("the secret leaked: result %s, logs %s", toJSON(t, res), logs)
	}
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "list_databases", ErrorType: "*errors.errorString"})
}

type logRecord struct {
	Level     string `json:"level"`
	Operation string `json:"operation"`
	ErrorType string `json:"error_type"`
	Code      string `json:"code"`
	Status    int    `json:"status"`
	Reason    string `json:"reason"`
}

func onlyRecord(t *testing.T, logs *syncBuffer) logRecord {
	t.Helper()
	var record logRecord
	if err := json.Unmarshal([]byte(logs.String()), &record); err != nil {
		t.Fatalf("want exactly one log record, got %q: %v", logs, err)
	}
	return record
}

func assertLogged(t *testing.T, logs *syncBuffer, want logRecord) {
	t.Helper()
	if got := onlyRecord(t, logs); got != want {
		t.Errorf("log record = %+v, want %+v", got, want)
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
			assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "list_databases", ErrorType: c.errorType})
			if next := callListDatabases(t, client, nil); next.IsError {
				t.Error("the call after the panic failed")
			}
		})
	}
}

func TestPanicOutsideAToolBecomesAProtocolError(t *testing.T) {
	logger, logs := newLogger()
	handler := containFailures(nil, logger)(func(context.Context, string, mcp.Request) (mcp.Result, error) { panic("s3cret") })
	res, err := handler(t.Context(), "tools/list", &mcp.ListToolsRequest{})
	if res != nil || err == nil || !strings.Contains(err.Error(), "The operation failed.") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v, %v", res, err)
	}
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "tools/list", ErrorType: "string"})
}

func TestCancellationLevelDependsOnTheRequest(t *testing.T) {
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		name, level string
		ctx         context.Context
	}{
		{"client left", "DEBUG", gone},
		{"client still there", "ERROR", t.Context()},
	} {
		t.Run(c.name, func(t *testing.T) {
			logger, logs := newLogger()
			errorResult(c.ctx, fmt.Errorf("listing: %w", context.Canceled), "list_databases", logger)
			assertLogged(t, logs, logRecord{Level: c.level, Operation: "list_databases", ErrorType: "*errors.errorString"})
		})
	}
}

func TestJoinedErrorIsLoggedByItsFirstCause(t *testing.T) {
	logger, logs := newLogger()
	errorResult(t.Context(), errors.Join(fmt.Errorf("a: %w", &net.ParseError{}), errors.New("b")), "op", logger)
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "op", ErrorType: "*net.ParseError"})
}

type failingJSON struct{ V string }

func (failingJSON) MarshalJSON() ([]byte, error) { return nil, errors.New("password=s3cret") }

func throwaway[Out any](s *mcp.Server, schema any, out Out, err error) {
	mcp.AddTool(s, &mcp.Tool{Name: "throwaway", OutputSchema: schema},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, Out, error) {
			return nil, out, err
		})
}

// The tools here use the SDK directly, so the boundary must hold without the help of addTool.
func TestFailuresAroundAHandlerAreContained(t *testing.T) {
	type float struct{ V float64 }
	for _, c := range []struct {
		name string
		add  func(*mcp.Server)
		args map[string]any
	}{
		{"output fails its schema", func(s *mcp.Server) {
			schema := json.RawMessage(`{"type":"object","properties":{"v":{"type":"integer"}}}`)
			throwaway(s, schema, map[string]any{"v": "password=s3cret"}, nil)
		}, nil},
		{"output fails to marshal", func(s *mcp.Server) { throwaway(s, nil, failingJSON{}, nil) }, nil},
		{"NaN", func(s *mcp.Server) { throwaway(s, nil, float{math.NaN()}, nil) }, nil},
		{"plain error", func(s *mcp.Server) { throwaway(s, nil, float{}, errors.New("password=s3cret")) }, nil},
		{"invalid argument of a tool registered without addTool", func(s *mcp.Server) { throwaway(s, nil, float{}, nil) }, map[string]any{"x": "s3cret"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			logger, logs := newLogger()
			s := New("1.2.3", &stubLister{}, logger)
			c.add(s)
			client, err := connectTo(t, s, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "throwaway", Arguments: c.args})
			if err != nil {
				t.Fatalf("protocol error instead of a tool error: %v", err)
			}
			assertInternalError(t, res)
			if strings.Contains(toJSON(t, res)+logs.String(), "s3cret") {
				t.Errorf("the secret leaked: result %s, logs %s", toJSON(t, res), logs)
			}
			if got := onlyRecord(t, logs); got.Level != "ERROR" || got.Operation != "throwaway" || got.ErrorType == "" {
				t.Errorf("log record = %+v", got)
			}
		})
	}
}

func TestReturnedFaultKeepsItsCode(t *testing.T) {
	logger, logs := newLogger()
	s := New("1.2.3", &stubLister{}, logger)
	throwaway(s, nil, struct{}{}, error(fault.New("QUERY_TIMEOUT", "m", true)))
	client, err := connectTo(t, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "throwaway"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || text(t, res) != "Error: m" {
		t.Errorf("result = %s", toJSON(t, res))
	}
	assertJSON(t, toJSON(t, res.StructuredContent), `{"error":{"code":"QUERY_TIMEOUT","message":"m","retryable":true}}`)
	assertLogged(t, logs, logRecord{Level: "ERROR", Operation: "throwaway", ErrorType: "*fault.Error", Code: "QUERY_TIMEOUT"})
}

func TestInvalidArgument(t *testing.T) {
	lister := &stubLister{}
	client, logs := mustConnect(t, lister)
	res := callListDatabases(t, client, map[string]any{"refresh": "s3cret"})
	message, ok := strings.CutPrefix(text(t, res), "Error: ")
	if !res.IsError || !ok || !strings.Contains(message, "refresh") || !strings.Contains(message, "boolean") {
		t.Errorf("result does not explain the mistake: %s", toJSON(t, res))
	}
	assertJSON(t, toJSON(t, res.StructuredContent),
		`{"error":{"code":"INVALID_ARGUMENT","message":`+toJSON(t, message)+`,"retryable":false}}`)
	if strings.Contains(logs.String(), "s3cret") {
		t.Errorf("the argument was logged: %s", logs)
	}
	assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "list_databases", ErrorType: "*fault.Error", Code: "INVALID_ARGUMENT"})
	if n := len(lister.recorded()); n != 0 {
		t.Errorf("List was called %d times", n)
	}
}

func TestCapabilities(t *testing.T) {
	client, _ := mustConnect(t, &stubLister{})
	assertJSON(t, toJSON(t, client.InitializeResult().Capabilities), `{"tools":{}}`)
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
