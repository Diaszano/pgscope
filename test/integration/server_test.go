//go:build integration

package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	httpToken = "0123456789abcdef0123456789abcdef"
	// endLimit is the promise to the user: the process ends this soon after a signal, or after stdin
	// closes with nothing left to answer.
	endLimit = 2 * time.Second
	// discoveryLimit is the 10 s a discovery may take on a silent database, plus a margin.
	discoveryLimit = 11 * time.Second
	// readyLimit bounds every other wait.
	readyLimit = 15 * time.Second

	requestMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	refreshCall = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"list_databases","arguments":{"refresh":true},` + requestMeta + `}}`
	toolsList   = `{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{` + requestMeta + `}}`
)

// binary is the path of the pgscope executable that TestMain builds.
var binary string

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

// process is a running pgscope. exited is closed once it ends.
type process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *os.File
	stderr *syncBuffer
	exited chan struct{}
}

// startServer runs pgscope with env as its whole environment and kills it when the test ends.
func startServer(t *testing.T, env []string, args ...string) *process {
	t.Helper()
	return startServerWith(t, nil, env, args...)
}

// startServerWith is startServer with stderr going to a file, unless it is nil.
func startServerWith(t *testing.T, stderr *os.File, env []string, args ...string) *process {
	t.Helper()
	p := &process{stderr: &syncBuffer{}, exited: make(chan struct{})}
	p.cmd = exec.CommandContext(context.Background(), binary, args...) //nolint:gosec // the binary built by TestMain
	// By default the race detector sleeps one second at exit, which would be counted as shutdown time.
	p.cmd.Env = append([]string{"GORACE=atexit_sleep_ms=0"}, env...)
	p.cmd.Stderr = p.stderr
	if stderr != nil {
		p.cmd.Stderr = stderr
	}
	var err error
	if p.stdin, err = p.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	// Not StdoutPipe: Wait closes it, which could drop the last lines.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	p.stdout, p.cmd.Stdout = reader, writer
	err = p.cmd.Start()
	_ = writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.exited)
		_ = p.cmd.Wait() // the tests read the exit code from ProcessState
	}()
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		<-p.exited
		if strings.Contains(p.stderr.String(), "DATA RACE") {
			t.Errorf("data race in pgscope:\n%s", p.stderr.String())
		}
	})
	return p
}

func (p *process) signal(t *testing.T, s os.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(s); err != nil {
		t.Fatal(err)
	}
}

// expectExit waits up to limit for the process to end with the given code.
func (p *process) expectExit(t *testing.T, code int, limit time.Duration) {
	t.Helper()
	start := time.Now()
	select {
	case <-p.exited:
		t.Logf("ended after %v", time.Since(start).Round(time.Millisecond))
	case <-time.After(limit):
		t.Fatalf("still running after %v; stderr:\n%s", limit, p.stderr.String())
	}
	if got := p.cmd.ProcessState.ExitCode(); got != code {
		t.Fatalf("exit code = %d, want %d; stderr:\n%s", got, code, p.stderr.String())
	}
}

func (p *process) waitStderr(t *testing.T, text string) {
	t.Helper()
	deadline := time.Now().Add(readyLimit)
	for !strings.Contains(p.stderr.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("stderr never had %q:\n%s", text, p.stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (p *process) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(p.stdin, line+"\n"); err != nil {
		t.Fatal(err)
	}
}

// readLine returns the next line of stdout.
func (p *process) readLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	if err := p.stdout.SetReadDeadline(time.Now().Add(readyLimit)); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("reading stdout: %v; stderr:\n%s", err, p.stderr.String())
	}
	return line
}

func connectClient(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readyLimit)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func (p *process) connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	return connectClient(t, &mcp.IOTransport{Reader: p.stdout, Writer: p.stdin})
}

func callListDatabases(t *testing.T, session *mcp.ClientSession) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readyLimit)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_databases"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func structured(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	b, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func discoveryEnv(uri string, more ...string) []string {
	return append([]string{"DATABASE_AUTO_DISCOVER=true", "DATABASE_URI=" + uri}, more...)
}

// allowedEnv makes app_development the default and leaves app_testing out.
func allowedEnv(s *testServer, more ...string) []string {
	return discoveryEnv(s.mcpURI("app_development", "sslmode=disable"),
		append([]string{"DATABASE_ALLOWED_DATABASES=app_development,analytics"}, more...)...)
}

func assertAllowedDatabases(t *testing.T, session *mcp.ClientSession) {
	t.Helper()
	const want = `{"databases":[` +
		`{"catalog_stale":false,"connection_state":"not_connected","is_default":false,"name":"analytics"},` +
		`{"catalog_stale":false,"connection_state":"not_connected","is_default":true,"name":"app_development"}]}`
	if got := structured(t, callListDatabases(t, session)); got != want {
		t.Errorf("list_databases = %s, want %s", got, want)
	}
}

// freeAddr returns a loopback address nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() //nolint:errcheck // nothing was sent
	return l.Addr().String()
}

func httpArgs(addr string) []string {
	_, port, _ := net.SplitHostPort(addr)
	return []string{"--transport=streamable-http", "--streamable-http-host=127.0.0.1", "--streamable-http-port=" + port}
}

func TestStdioListsDatabases(t *testing.T) {
	p := startServer(t, allowedEnv(startPostgres(t)))
	assertAllowedDatabases(t, p.connect(t))
}

type withBearer string

func (token withBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(r)
}

func TestHTTPListsDatabases(t *testing.T) {
	addr := freeAddr(t)
	p := startServer(t, allowedEnv(startPostgres(t),
		"MCP_HTTP_AUTH_TOKEN="+httpToken, "MCP_HTTP_ALLOWED_HOSTS="+addr, "MCP_HTTP_ALLOWED_ORIGINS=https://client.example.test"), httpArgs(addr)...)
	p.waitStderr(t, "address="+addr)
	endpoint := "http://" + addr + "/mcp"
	assertAllowedDatabases(t, connectClient(t, &mcp.StreamableClientTransport{
		Endpoint: endpoint, HTTPClient: &http.Client{Transport: withBearer(httpToken), Timeout: readyLimit},
	}))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(toolsList))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Timeout: readyLimit}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status without token = %d, want 401", resp.StatusCode)
	}
	if strings.Contains(p.stderr.String(), httpToken) {
		t.Errorf("stderr holds the token:\n%s", p.stderr.String())
	}
}

func TestStartsWithDatabaseDown(t *testing.T) {
	t.Parallel()
	const password = "s3cret-password"
	for name, addr := range map[string]string{"closed port": freeAddr(t), "silent": newFakeDatabase(t).addr} {
		t.Run(name, func(t *testing.T) {
			p := startServer(t, discoveryEnv(fmt.Sprintf("postgresql://someone:%s@%s/appdb?sslmode=disable", password, addr)))
			session := p.connect(t)
			ctx, cancel := context.WithTimeout(t.Context(), readyLimit)
			defer cancel()
			tools, err := session.ListTools(ctx, nil)
			if err != nil || len(tools.Tools) != 1 {
				t.Fatalf("tools/list = %v, %v", tools, err)
			}
			start := time.Now()
			result := callListDatabases(t, session)
			if took := time.Since(start); took > discoveryLimit {
				t.Errorf("list_databases took %v", took)
			}
			if got := structured(t, result); !result.IsError || !strings.Contains(got, `"DATABASE_UNAVAILABLE"`) {
				t.Errorf("list_databases = %s", got)
			}
			if logs := p.stderr.String(); strings.Contains(logs, password) || !strings.Contains(logs, "level=WARN") {
				t.Errorf("stderr must warn without the password:\n%s", logs)
			}
		})
	}
}

func TestRefusedConnectionIsLoggedWithoutThePassword(t *testing.T) {
	t.Parallel()
	const password = "s3cret-password"
	p := startServer(t, discoveryEnv(fmt.Sprintf("postgresql://someone:%s@%s/appdb?sslmode=disable", password, freeAddr(t))))
	callListDatabases(t, p.connect(t))
	if logs := p.stderr.String(); !strings.Contains(logs, "reason=refused") || strings.Contains(logs, password) {
		t.Errorf("stderr must give the reason without the password:\n%s", logs)
	}
}

// Listing databases must not open a pool: only discovery connects, and it closes its connection.
func TestListDatabasesOpensNoPool(t *testing.T) {
	s := startPostgres(t)
	p := startServer(t, allowedEnv(s))
	session := p.connect(t)
	assertAllowedDatabases(t, session)
	assertAllowedDatabases(t, session)
	waitNoMCPConnections(t, s)
}

// Without discovery the database is not contacted, so its state does not matter.
func TestServesWithoutDiscovery(t *testing.T) {
	db := newFakeDatabase(t)
	p := startServer(t, []string{"DATABASE_URI=" + db.uri()})
	const want = `{"databases":[{"catalog_stale":false,"connection_state":"not_connected","is_default":true,"name":"appdb"}]}`
	if got := structured(t, callListDatabases(t, p.connect(t))); got != want {
		t.Errorf("list_databases = %s, want %s", got, want)
	}
	if len(db.contacted) != 0 {
		t.Error("the database was contacted")
	}
}

func TestIneligibleDefaultStopsStartup(t *testing.T) {
	s := startPostgres(t)
	p := startServer(t, discoveryEnv(s.mcpURI("postgres", "sslmode=disable"), "DATABASE_DEFAULT_DATABASE=missing_db"))
	p.expectExit(t, 2, readyLimit)
	if got := p.stderr.String(); !strings.Contains(got, "The default database is not eligible") {
		t.Errorf("stderr = %q", got)
	}
	if out, err := io.ReadAll(p.stdout); err != nil || len(out) != 0 {
		t.Errorf("stdout = %q, %v", out, err)
	}
}

// fakeDatabase accepts connections and never answers, or closes them at once while refusing is set.
type fakeDatabase struct {
	addr      string
	refusing  atomic.Bool
	contacted chan struct{} // one value per connection left waiting
}

func (d *fakeDatabase) uri() string {
	return "postgresql://someone:secret@" + d.addr + "/appdb?sslmode=disable"
}

func newFakeDatabase(t *testing.T) *fakeDatabase {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeDatabase{addr: l.Addr().String(), contacted: make(chan struct{}, 100)}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		var held []net.Conn
		for {
			conn, err := l.Accept()
			if err != nil {
				break
			}
			if d.refusing.Load() {
				_ = conn.Close()
				continue
			}
			held = append(held, conn)
			d.contacted <- struct{}{}
		}
		for _, conn := range held {
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-stopped
	})
	return d
}

func (d *fakeDatabase) waitContact(t *testing.T) {
	t.Helper()
	select {
	case <-d.contacted:
	case <-time.After(readyLimit):
		t.Fatal("the database was never contacted")
	}
}

// startServing starts a server that has already answered over stdio.
func startServing(t *testing.T, env []string) *process {
	t.Helper()
	p := startServer(t, env)
	p.send(t, toolsList)
	p.readLine(t, bufio.NewReader(p.stdout))
	return p
}

// startWithPendingCall starts a stdio server with a list_databases call waiting for the database.
func startWithPendingCall(t *testing.T) *process {
	t.Helper()
	db := newFakeDatabase(t)
	db.refusing.Store(true)
	p := startServing(t, discoveryEnv(db.uri()))
	db.refusing.Store(false)
	p.send(t, refreshCall)
	db.waitContact(t)
	return p
}

func (p *process) closeStdin(t *testing.T) {
	t.Helper()
	if err := p.stdin.Close(); err != nil {
		t.Fatal(err)
	}
}

// remaining returns the rest of stdout, which must be at its end soon.
func (p *process) remaining(t *testing.T) string {
	t.Helper()
	if err := p.stdout.SetReadDeadline(time.Now().Add(readyLimit)); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(p.stdout)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestStdinCloseEndsTheProcess(t *testing.T) {
	t.Parallel()
	t.Run("idle", func(t *testing.T) {
		p := startServing(t, []string{"DATABASE_URI=postgresql://u@h/db"})
		p.closeStdin(t)
		p.expectExit(t, 0, endLimit)
	})
	// The process first answers what it has read, so these last as long as the discovery.
	t.Run("pending call", func(t *testing.T) {
		t.Parallel()
		p := startWithPendingCall(t)
		p.closeStdin(t)
		p.expectExit(t, 0, discoveryLimit)
		if out := p.remaining(t); !strings.Contains(out, `"id":7`) || !strings.Contains(out, "DATABASE_UNAVAILABLE") {
			t.Errorf("stdout = %q", out)
		}
	})
	t.Run("startup discovery", func(t *testing.T) {
		t.Parallel()
		db := newFakeDatabase(t)
		p := startServer(t, discoveryEnv(db.uri()))
		p.send(t, toolsList)
		db.waitContact(t)
		p.closeStdin(t)
		p.expectExit(t, 0, discoveryLimit)
		if out := p.remaining(t); !strings.Contains(out, `"id":8`) {
			t.Errorf("stdout = %q", out)
		}
	})
}

func TestPipedRequestsAreAnswered(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		want string
	}{
		{"without discovery", []string{"DATABASE_URI=postgresql://u@h/appdb"}, `"appdb"`},
		{"with discovery", allowedEnv(startPostgres(t)), `"app_development"`},
		{"database down", discoveryEnv("postgresql://u:p@" + freeAddr(t) + "/appdb?sslmode=disable"), "DATABASE_UNAVAILABLE"},
	} {
		for _, n := range []int{1, 30} {
			t.Run(fmt.Sprintf("%s/%d", c.name, n), func(t *testing.T) {
				p := startServer(t, c.env)
				var input strings.Builder
				for id := range n {
					fmt.Fprintf(&input, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"list_databases","arguments":{},%s}}`+"\n", id, requestMeta)
				}
				if _, err := io.WriteString(p.stdin, input.String()); err != nil {
					t.Fatal(err)
				}
				p.closeStdin(t)
				answered := map[int]bool{}
				for line := range strings.Lines(p.remaining(t)) {
					var m struct{ ID int }
					if err := json.Unmarshal([]byte(line), &m); err != nil || !strings.Contains(line, c.want) {
						t.Errorf("line = %q, %v", line, err)
					}
					answered[m.ID] = true
				}
				if len(answered) != n {
					t.Errorf("%d answers, want %d", len(answered), n)
				}
				p.expectExit(t, 0, endLimit)
			})
		}
	}
}

func TestRefusedLinesDoNotEndTheSession(t *testing.T) {
	for _, c := range []struct{ name, line string }{
		{"garbage", "garbage"},
		{"too long", strings.Repeat("x", 17<<20)},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := startServer(t, []string{"DATABASE_URI=postgresql://u@h/db"})
			stdout := bufio.NewReader(p.stdout)
			for _, line := range []string{toolsList, c.line + "\n" + refreshCall} {
				p.send(t, line)
				if answer := p.readLine(t, stdout); !strings.Contains(answer, `"result"`) {
					t.Errorf("answer = %s", answer)
				}
			}
			p.closeStdin(t)
			p.expectExit(t, 0, endLimit)
			if logs := p.stderr.String(); strings.Count(logs, "level=WARN") != 1 || strings.Contains(logs, "garbage") {
				t.Errorf("stderr must have one warning without the line:\n%.500s", logs)
			}
		})
	}
}

func TestStderrClosedDoesNotEndTheProcess(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	defer func() { _ = writer.Close() }()
	p := startServerWith(t, writer, []string{"DATABASE_URI=postgresql://u@h/db"})
	p.send(t, "garbage") // makes it log
	p.send(t, toolsList)
	if answer := p.readLine(t, bufio.NewReader(p.stdout)); !strings.Contains(answer, `"result"`) {
		t.Errorf("answer = %s", answer)
	}
	p.signal(t, syscall.SIGTERM)
	p.expectExit(t, 143, endLimit)
}

// With a full stderr the first log line never ends, so nothing in the process can move on.
func TestSIGTERMEndsAProcessBlockedOnStderr(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	if err := writer.SetWriteDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(make([]byte, 4<<20)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the pipe is not full: %v", err)
	}
	p := startServerWith(t, writer, []string{"DATABASE_URI=postgresql://u@h/db"})
	time.Sleep(time.Second) // nothing it could say would reach the test
	p.signal(t, syscall.SIGTERM)
	p.expectExit(t, 143, endLimit)
}

func TestStdoutClosedEndsTheProcess(t *testing.T) {
	p := startServing(t, []string{"DATABASE_URI=postgresql://u@h/db"})
	if err := p.stdout.Close(); err != nil {
		t.Fatal(err)
	}
	p.send(t, toolsList)
	p.expectExit(t, 1, endLimit)
	if got := p.stderr.String(); !strings.Contains(got, "stdout cannot be written") {
		t.Errorf("stderr = %q", got)
	}
}

// startHTTP starts a server without discovery that is ready to serve HTTP.
func startHTTP(t *testing.T) (*process, string) {
	t.Helper()
	addr := freeAddr(t)
	p := startServer(t, []string{"DATABASE_URI=postgresql://u@h/db"}, httpArgs(addr)...)
	p.waitStderr(t, "address="+addr)
	return p, addr
}

// openRequest sends the headers of a request and returns once the server waits for its body.
func openRequest(t *testing.T, addr string) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: readyLimit}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(readyLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\n"+
		"Accept: application/json, text/event-stream\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n", addr); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "100 Continue") {
		t.Fatalf("answer = %q, %v", line, err)
	}
}

func TestSIGTERMEndsTheProcess(t *testing.T) {
	for _, c := range []struct {
		name  string
		start func(t *testing.T) *process
	}{
		{"stdio", func(t *testing.T) *process { return startServing(t, []string{"DATABASE_URI=postgresql://u@h/db"}) }},
		{"stdio with a pending call", startWithPendingCall},
		{"http", func(t *testing.T) *process { p, _ := startHTTP(t); return p }},
		{"http with an open request", func(t *testing.T) *process {
			p, addr := startHTTP(t)
			openRequest(t, addr)
			return p
		}},
		{"stdio startup discovery", func(t *testing.T) *process {
			db := newFakeDatabase(t)
			p := startServer(t, discoveryEnv(db.uri()))
			db.waitContact(t)
			return p
		}},
		{"http startup discovery", func(t *testing.T) *process {
			db := newFakeDatabase(t)
			p := startServer(t, discoveryEnv(db.uri()), httpArgs(freeAddr(t))...)
			db.waitContact(t)
			return p
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := c.start(t)
			p.signal(t, syscall.SIGTERM)
			p.expectExit(t, 143, endLimit)
		})
	}
}

func TestSIGINTEndsTheProcess(t *testing.T) {
	p, _ := startHTTP(t)
	p.signal(t, syscall.SIGINT)
	p.expectExit(t, 130, endLimit)
}

// The open request makes the first signal wait, and the exit code tells which signal ended the process.
func TestSecondSignalEndsTheProcessAtOnce(t *testing.T) {
	p, addr := startHTTP(t)
	openRequest(t, addr)
	p.signal(t, syscall.SIGTERM)
	p.waitStderr(t, "shutting down")
	p.signal(t, syscall.SIGINT)
	p.expectExit(t, 130, endLimit)
}

func TestOldClientGetsAClearError(t *testing.T) {
	p := startServer(t, []string{"DATABASE_URI=postgresql://u@h/db"})
	p.send(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"old","version":"0"}}}`)
	line := p.readLine(t, bufio.NewReader(p.stdout))
	var response struct {
		ID    int             `json:"id"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &response); err != nil {
		t.Fatal(err)
	}
	if response.ID != 1 || !strings.Contains(string(response.Error), "2026-07-28") {
		t.Errorf("response = %s", line)
	}
}

func TestStdoutHasOnlyProtocol(t *testing.T) {
	// The database is down and the access mode is unrestricted, so the server has warnings to log.
	p := startServer(t, discoveryEnv("postgresql://u:p@"+freeAddr(t)+"/appdb?sslmode=disable"), "--access-mode=unrestricted")
	p.send(t, toolsList)
	p.send(t, refreshCall)
	p.send(t, `{"jsonrpc":"2.0","id":9,"method":"unknown/method","params":{`+requestMeta+`}}`)
	stdout := bufio.NewReader(p.stdout)
	check := func(line string) {
		t.Helper()
		var message struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal([]byte(line), &message); err != nil || message.JSONRPC != "2.0" {
			t.Errorf("not a JSON-RPC message: %q", line)
		}
	}
	for range 3 {
		check(p.readLine(t, stdout))
	}
	p.closeStdin(t)
	p.expectExit(t, 0, endLimit)
	for {
		line, err := stdout.ReadString('\n')
		if line != "" {
			check(line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(p.stderr.String(), "level=WARN") {
		t.Errorf("no warning in stderr:\n%s", p.stderr.String())
	}
}
