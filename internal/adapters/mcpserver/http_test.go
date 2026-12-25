package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
)

const (
	testToken = "0123456789abcdef0123456789abcdef"

	callBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_databases","arguments":{},"_meta":{` +
		`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	legacyCallBody       = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_databases","arguments":{}}}`
	legacyInitializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
		`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old","version":"0"}}}`
)

func withToken() HTTPOptions {
	return HTTPOptions{Token: testToken, Hosts: []string{"mcp.example.test"}, Origins: []string{"https://client.example.test"}}
}

func startHTTP(t *testing.T, lister DatabaseLister, o HTTPOptions) (*httptest.Server, *syncBuffer) {
	t.Helper()
	logger, logs := newLogger()
	server := httptest.NewServer(Handler(New("1.2.3", lister, nil, nil, nil, nil, nil, true, false, Confirmation{}, logger), o, logger))
	t.Cleanup(server.Close)
	return server, logs
}

type request struct {
	method, path, body string // default to a valid POST /mcp of tools/call
	host               string
	header             map[string]string // an empty value removes the default header
}

func (r request) build(t *testing.T, ctx context.Context, server *httptest.Server) *http.Request {
	t.Helper()
	orDefault := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	req, err := http.NewRequestWithContext(ctx, orDefault(r.method, http.MethodPost),
		server.URL+orDefault(r.path, "/mcp"), strings.NewReader(orDefault(r.body, callBody)))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"Content-Type":         "application/json",
		"Accept":               "application/json, text/event-stream",
		"Mcp-Protocol-Version": "2026-07-28",
		"Mcp-Method":           "tools/call",
		"Mcp-Name":             "list_databases",
	} {
		req.Header.Set(k, v)
	}
	for k, v := range r.header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	req.Host = r.host
	return req
}

func (r request) send(t *testing.T, server *httptest.Server) (int, string) {
	t.Helper()
	resp, err := server.Client().Do(r.build(t, t.Context(), server))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestHTTPWithToken(t *testing.T) {
	const host, origin = "mcp.example.test", "https://client.example.test"
	const bearer, wrong = "Bearer " + testToken, "Bearer fedcba9876543210fedcba9876543210"
	auth := func(authorization, origin string) map[string]string {
		return map[string]string{"Authorization": authorization, "Origin": origin}
	}
	for _, c := range []struct {
		name string
		req  request
		want int
	}{
		{"no token", request{host: host}, 401},
		{"wrong token", request{host: host, header: auth(wrong, "")}, 401},
		{"token prefix", request{host: host, header: auth(bearer[:len(bearer)-1], "")}, 401},
		{"wrong token and host", request{host: "evil.example", header: auth(wrong, "")}, 401},
		{"no token on an unknown path", request{path: "/other", host: host}, 401},
		{"no token on GET", request{method: http.MethodGet, host: host}, 401},
		{"host not listed", request{host: "evil.example", header: auth(bearer, "")}, 421},
		{"host with another port", request{host: host + ":8443", header: auth(bearer, "")}, 421},
		{"loopback host not listed", request{host: "127.0.0.1", header: auth(bearer, "")}, 421},
		{"host and origin not listed", request{host: "evil.example", header: auth(bearer, "https://evil.example")}, 421},
		{"host not listed on an unknown path", request{path: "/other", host: "evil.example", header: auth(bearer, "")}, 421},
		{"origin not listed", request{host: host, header: auth(bearer, "https://evil.example")}, 403},
		{"origin with another scheme", request{host: host, header: auth(bearer, "http://client.example.test")}, 403},
		{"host in another case", request{host: "MCP.Example.Test", header: auth(bearer, "")}, 200},
		{"origin in another case", request{host: host, header: auth(bearer, "HTTPS://Client.Example.Test")}, 200},
		{"null origin", request{host: host, header: auth(bearer, "null")}, 403},
		{"loopback origin not listed", request{host: host, header: auth(bearer, "http://localhost:3000")}, 403},
		{"origin not listed on GET", request{method: http.MethodGet, host: host, header: auth(bearer, "https://evil.example")}, 403},
		{"GET", request{method: http.MethodGet, host: host, header: auth(bearer, "")}, 405},
		{"DELETE", request{method: http.MethodDelete, host: host, header: auth(bearer, "")}, 405},
		{"unknown path", request{path: "/other", host: host, header: auth(bearer, "")}, 404},
		{"body over 4 MiB", request{host: host, header: auth(bearer, ""), body: strings.Repeat(" ", 4<<20) + callBody}, 413},
		{"no origin", request{host: host, header: auth(bearer, "")}, 200},
		{"listed origin", request{host: host, header: auth(bearer, origin)}, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			lister := &stubLister{}
			server, logs := startHTTP(t, lister, withToken())
			status, body := c.req.send(t, server)
			if status != c.want {
				t.Errorf("status = %d, want %d: %s", status, c.want, body)
			}
			if called := len(lister.recorded()) == 1; called != (c.want == 200) {
				t.Errorf("List calls = %d", len(lister.recorded()))
			}
			if strings.Contains(body, "evil") || strings.Contains(logs.String(), "evil") {
				t.Errorf("the request is echoed: body %q, logs %q", body, logs)
			}
			if strings.Contains(body+logs.String(), testToken[:16]) {
				t.Errorf("the token leaked: body %q, logs %q", body, logs)
			}
		})
	}
}

func TestHTTPToolCallBody(t *testing.T) {
	server, _ := startHTTP(t, &stubLister{}, HTTPOptions{})
	status, body := request{}.send(t, server)
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}
	var resp struct {
		Result struct {
			Content           []struct{ Type, Text string }
			StructuredContent json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	assertJSON(t, string(resp.Result.StructuredContent),
		`{"databases":[{"name":"app","is_default":true,"connection_state":"not_connected","catalog_stale":false}]}`)
	if c := resp.Result.Content; len(c) != 1 || c[0].Type != "text" || c[0].Text != string(resp.Result.StructuredContent) {
		t.Errorf("content = %+v, want the structured content as text", c)
	}
}

func TestHTTPRejectsOldProtocol(t *testing.T) {
	for _, c := range []struct {
		name string
		req  request
	}{
		{"initialize", request{body: legacyInitializeBody, header: map[string]string{"Mcp-Protocol-Version": ""}}},
		{"call with the version header", request{body: legacyCallBody, header: map[string]string{"Mcp-Protocol-Version": "2025-11-25"}}},
		{"call without the version header", request{body: legacyCallBody, header: map[string]string{"Mcp-Protocol-Version": ""}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lister := &stubLister{}
			server, _ := startHTTP(t, lister, HTTPOptions{})
			_, body := c.req.send(t, server)
			if !strings.Contains(body, "2026-07-28") || strings.Contains(body, `"result"`) {
				t.Errorf("body = %s", body)
			}
			if n := len(lister.recorded()); n != 0 {
				t.Errorf("List was called %d times", n)
			}
		})
	}
}

func TestHTTPWithoutToken(t *testing.T) {
	for _, c := range []struct {
		origin, host string
		want         int
	}{
		{"", "", 200},
		{"http://localhost:3000", "", 200},
		{"http://127.0.0.1:3000", "", 200},
		{"http://[::1]:3000", "", 200},
		{"https://evil.example", "", 403},
		{"http://localhost.evil.example", "", 403},
		{"http://localhost@evil.example", "", 403},
		{"null", "", 403},
		{"ftp://localhost", "", 403},
		{"HTTP://LocalHost:3000", "", 200},
		{"", "evil.example", 403},
		{"", "localhost.evil.example", 403},
		{"", "192.0.2.1:8000", 403},
		{"", "LocalHost:9999", 200},
		{"", "[::1]", 200},
	} {
		t.Run(c.origin+" "+c.host, func(t *testing.T) {
			lister := &stubLister{}
			server, _ := startHTTP(t, lister, HTTPOptions{})
			status, body := request{host: c.host, header: map[string]string{"Origin": c.origin}}.send(t, server)
			if status != c.want {
				t.Errorf("status = %d, want %d: %s", status, c.want, body)
			}
			if called := len(lister.recorded()) == 1; called != (c.want == 200) {
				t.Errorf("List calls = %d", len(lister.recorded()))
			}
		})
	}
}

func TestHTTPRefusals(t *testing.T) {
	const bearer = "Bearer " + testToken
	for _, c := range []struct {
		name    string
		options HTTPOptions
		host    string
		origins []string
		path    string
		status  int
		reason  string
	}{
		{"host with token", withToken(), "evil.example", nil, "/mcp", 421, "Host not allowed"},
		{"origin with token", withToken(), "mcp.example.test", []string{"https://evil.example"}, "/mcp", 403, "Origin not allowed"},
		{"second origin", withToken(), "mcp.example.test", []string{"https://client.example.test", "https://evil.example"}, "/mcp", 403, "Origin not allowed"},
		{"host without token", HTTPOptions{}, "evil.example", nil, "/mcp", 403, "Host not allowed"},
		{"host without token on an unknown path", HTTPOptions{}, "evil.example", nil, "/other", 403, "Host not allowed"},
		{"origin without token", HTTPOptions{}, "", []string{"https://evil.example"}, "/mcp", 403, "Origin not allowed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			lister := &stubLister{}
			server, logs := startHTTP(t, lister, c.options)
			req := request{path: c.path, host: c.host, header: map[string]string{"Authorization": bearer}}.build(t, t.Context(), server)
			for _, origin := range c.origins {
				req.Header.Add("Origin", origin)
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.status || string(body) != c.reason+"\n" {
				t.Errorf("got %d %q, want %d %q", resp.StatusCode, body, c.status, c.reason)
			}
			assertLogged(t, logs, logRecord{Level: "WARN", Status: c.status, Reason: c.reason})
			if len(lister.recorded()) != 0 {
				t.Error("List was called")
			}
		})
	}
}

// Nothing can be subscribed to, so the stream must end by itself instead of holding a connection.
func TestHTTPListenEndsAtOnce(t *testing.T) {
	server, _ := startHTTP(t, &stubLister{}, HTTPOptions{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	resp, err := server.Client().Do(request{
		body: `{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{"notifications":{"toolsListChanged":true},"_meta":{` +
			`"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`,
		header: map[string]string{"Mcp-Method": "subscriptions/listen", "Mcp-Name": ""},
	}.build(t, ctx, server))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the stream stayed open: %v, body %s", err, body)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"result"`) {
		t.Errorf("got %d %s", resp.StatusCode, body)
	}
}

func TestHTTPClientDisconnectCancelsList(t *testing.T) {
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server, logs := startHTTP(t, &stubLister{list: func(ctx context.Context) ([]app.DatabaseInfo, error) {
		close(started)
		select {
		case <-ctx.Done():
			close(cancelled)
		case <-release:
		}
		return nil, ctx.Err()
	}}, HTTPOptions{})
	// Runs before the server closes, which would otherwise wait forever for a List that was not cancelled.
	t.Cleanup(func() { close(release) })
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	go func() {
		<-started
		disconnect()
	}()
	resp, err := server.Client().Do(request{}.build(t, ctx, server))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("the request was not interrupted")
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the context of List was not cancelled")
	}
	server.Close() // waits for the handler, so its log records are complete
	assertLogged(t, logs, logRecord{Level: "DEBUG", Operation: "list_databases", ErrorType: "*errors.errorString"})
}

func TestHTTPTokenIsThePrincipalOfCursors(t *testing.T) {
	logger, _ := newLogger()
	stub := &stubExecutor{page: paged("a", new(false), "")}
	server := httptest.NewServer(Handler(New("1.2.3", &stubLister{}, nil, nil, stub, nil, nil, true, false, Confirmation{}, logger), withToken(), logger))
	t.Cleanup(server.Close)
	body := strings.Replace(strings.Replace(callBody, "list_databases", "fetch_query_page", 1), `"arguments":{}`, `"arguments":{"cursor":"c"}`, 1)
	status, got := request{body: body, host: "mcp.example.test", header: map[string]string{
		"Authorization": "Bearer " + testToken, "Origin": "https://client.example.test", "Mcp-Name": "fetch_query_page",
	}}.send(t, server)
	if status != http.StatusOK || len(stub.pages) != 1 || stub.pages[0].principal != "configured-http-client" {
		t.Errorf("%d %s: %+v", status, got, stub.pages)
	}
}
