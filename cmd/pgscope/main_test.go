package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Diaszano/pgscope/internal/adapters/config"
	"github.com/Diaszano/pgscope/internal/adapters/mcpserver"
	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/database"
)

const (
	testURI   = "postgresql://someone:s3cret@127.0.0.1:1/appdb?sslmode=disable" //nolint:gosec // fake credentials: the tests check they never leak
	testToken = "0123456789abcdef0123456789abcdef"

	guardrailsWarning   = "Query guardrails are disabled for remote transport; SQL execution is unbounded."
	unrestrictedWarning = "Multi-database discovery is enabled with --access-mode=unrestricted: tools can write to every " +
		"authorized database. Prefer restricted mode and least-privilege PostgreSQL roles."
)

func TestDirectoryConfigDefaultDatabase(t *testing.T) {
	for _, c := range []struct {
		name        string
		cfg         config.Config
		uriDatabase string
		want        string
		wantErr     string
	}{
		{"none", config.Config{AutoDiscover: true}, "", "", "DATABASE_DEFAULT_DATABASE or an explicit dbname in DATABASE_URI is required when DATABASE_AUTO_DISCOVER=true"},
		{"from the uri", config.Config{AutoDiscover: true}, "x", "x", ""},
		{"variable wins over the uri", config.Config{AutoDiscover: true, DefaultDatabase: "y"}, "x", "y", ""},
		{"excluded", config.Config{AutoDiscover: true, Excluded: []string{"x"}}, "x", "", "The default database is excluded by DATABASE_EXCLUDED_DATABASES"},
		{"not allowed", config.Config{AutoDiscover: true, Allowed: []string{"y"}}, "x", "", "The default database is not in DATABASE_ALLOWED_DATABASES"},
		{"empty lists are no restriction", config.Config{AutoDiscover: true, Allowed: []string{}, Excluded: []string{}}, "x", "x", ""},
		{"filters without discovery", config.Config{Allowed: []string{"y"}, Excluded: []string{"x"}}, "x", "x", ""},
		{"no name without discovery", config.Config{}, "", "", ""},
		// Without discovery only the database of the URI is reachable.
		{"variable without discovery", config.Config{DefaultDatabase: "y"}, "x", "x", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := directoryConfig(c.cfg, c.uriDatabase)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("error = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil || got.Default != c.want {
				t.Errorf("default = %q, error = %v, want %q", got.Default, err, c.want)
			}
		})
	}
}

func TestDirectoryConfigCopiesDiscoverySettings(t *testing.T) {
	allowed, excluded := []string{"x", "y"}, []string{"z"}
	got, err := directoryConfig(config.Config{AutoDiscover: true, Allowed: allowed, Excluded: excluded, DiscoveryTTL: time.Minute}, "x")
	want := app.DirectoryConfig{AutoDiscover: true, Default: "x", Filter: database.Filter{Allowed: allowed, Excluded: excluded}, TTL: time.Minute}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// runWith calls run with an stdin that is already at its end.
func runWith(t *testing.T, ctx context.Context, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	getenv := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	finished := make(chan int, 1)
	go func() {
		finished <- run(ctx, args, getenv, io.NopCloser(strings.NewReader("")), nopWriteCloser{&out}, &errOut)
	}()
	select {
	case code = <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return")
	}
	for _, secret := range []string{"s3cret", testToken} {
		if strings.Contains(out.String()+errOut.String(), secret) {
			t.Errorf("output holds a secret: stdout=%q stderr=%q", out.String(), errOut.String())
		}
	}
	return code, out.String(), errOut.String()
}

func TestRunRefusesInvalidConfiguration(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"option", nil, []string{testURI, "--transport=sse"}, "invalid --transport"},
		{"no uri", nil, nil, "DATABASE_URI environment variable or a database URL argument is required"},
		{"malformed uri", nil, []string{"postgresql://someone:s3cret@h:port/db"}, "DATABASE_URI is not a valid PostgreSQL connection URI"},
		{
			"default database",
			map[string]string{"DATABASE_AUTO_DISCOVER": "true", "DATABASE_EXCLUDED_DATABASES": "appdb"},
			[]string{testURI},
			"The default database is excluded by DATABASE_EXCLUDED_DATABASES",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runWith(t, t.Context(), c.env, c.args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, c.want) {
				t.Errorf("code = %d, stdout = %q, stderr = %q, want 2 and %q", code, stdout, stderr, c.want)
			}
		})
	}
}

// A connection string pasted as the database name must not be repeated.
func TestRunNeverRepeatsTheDefaultDatabase(t *testing.T) {
	const pasted = "host=h user=u password=s3cret dbname=app"
	for _, filter := range []string{"DATABASE_ALLOWED_DATABASES", "DATABASE_EXCLUDED_DATABASES"} {
		env := map[string]string{"DATABASE_AUTO_DISCOVER": "true", "DATABASE_DEFAULT_DATABASE": pasted, filter: `["` + pasted + `"]`}
		if filter == "DATABASE_ALLOWED_DATABASES" {
			env[filter] = "other"
		}
		code, _, stderr := runWith(t, t.Context(), env, testURI)
		if code != 2 || strings.Contains(stderr, "s3cret") {
			t.Errorf("%s: code = %d, stderr = %q", filter, code, stderr)
		}
	}
}

func TestRunPrintsVersion(t *testing.T) {
	code, stdout, stderr := runWith(t, t.Context(), nil, "--version")
	if code != 0 || stdout != resolveVersion()+"\n" || stderr != "" {
		t.Errorf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestRunPrintsHelpOnly(t *testing.T) {
	code, stdout, stderr := runWith(t, t.Context(), nil, "-h")
	if code != 0 || stdout != "" || !strings.Contains(stderr, "-access-mode") || strings.Contains(stderr, "help requested") {
		t.Errorf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

// A cancelled context stops run right after the warnings, before it contacts or serves anything.
func TestRunWarnings(t *testing.T) {
	discovery := map[string]string{"DATABASE_AUTO_DISCOVER": "true"}
	for _, c := range []struct {
		name string
		env  map[string]string
		args []string
		want []string
	}{
		{"http without guardrails", nil, []string{"--transport=streamable-http"}, []string{guardrailsWarning}},
		{"http with guardrails", map[string]string{"DATABASE_QUERY_GUARDRAILS_ENABLED": "true"}, []string{"--transport=streamable-http"}, nil},
		{"stdio", nil, nil, nil},
		{"unrestricted discovery", discovery, []string{"--access-mode=unrestricted"}, []string{unrestrictedWarning}},
		{"discovery", discovery, nil, nil},
		{"unrestricted without discovery", nil, []string{"--access-mode=unrestricted"}, nil},
		{"both", discovery, []string{"--access-mode=unrestricted", "--transport=streamable-http"}, []string{guardrailsWarning, unrestrictedWarning}},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			code, stdout, stderr := runWith(t, ctx, c.env, append([]string{testURI}, c.args...)...)
			if code != 0 || stdout != "" {
				t.Errorf("code = %d, stdout = %q", code, stdout)
			}
			if n := strings.Count(stderr, "level=WARN"); n != len(c.want) {
				t.Errorf("%d warnings, want %d:\n%s", n, len(c.want), stderr)
			}
			for _, w := range c.want {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr misses %q:\n%s", w, stderr)
				}
			}
		})
	}
}

func TestRunReportsAPortInUse(t *testing.T) {
	busy, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	_, port, err := net.SplitHostPort(busy.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"MCP_HTTP_AUTH_TOKEN": testToken, "MCP_HTTP_ALLOWED_HOSTS": "h.example", "MCP_HTTP_ALLOWED_ORIGINS": "https://h.example",
	}
	code, stdout, stderr := runWith(t, t.Context(), env, testURI, "--transport=streamable-http", "--streamable-http-host=127.0.0.1", "--streamable-http-port="+port)
	if code != 1 || stdout != "" || !strings.Contains(stderr, busy.Addr().String()) {
		t.Errorf("code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The client closed stdin but keeps stdout open without reading it.
func TestServeStdioEndsWhenNobodyReadsStdout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		var logs bytes.Buffer
		logger := newLogger(&logs)
		server := mcpserver.New("0", app.NewDirectory(app.DirectoryConfig{}, nil, time.Now), nil, nil, nil, nil, nil, true, false, mcpserver.Confirmation{}, logger)
		stdin := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"unknown"}` + "\n")
		code := serveStdio(t.Context(), server, stdin, writerFunc(func(p []byte) (int, error) {
			<-release
			return len(p), nil
		}), logger)
		if code != 1 || !strings.Contains(logs.String(), "stdout cannot be written") {
			t.Errorf("code = %d, stderr = %q", code, logs.String())
		}
	})
}

func listenOn(t *testing.T, host string, port int) (net.Listener, error) {
	t.Helper()
	return (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
}

func TestListenOnLocalhost(t *testing.T) {
	addrs, err := net.DefaultResolver.LookupHost(t.Context(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(addrs)
	var usable []string
	for _, a := range slices.Compact(addrs) { // the machine may not have all of them
		if l, err := listenOn(t, a, 0); err == nil && net.ParseIP(a).IsLoopback() {
			_ = l.Close()
			usable = append(usable, a)
		}
	}
	free, err := listenOn(t, usable[0], 0)
	if err != nil {
		t.Fatal(err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()

	listeners, err := listen(t.Context(), "localhost", port)
	if err != nil || len(listeners) != len(usable) {
		t.Errorf("listen = %v, %v, want %v", listeners, err, usable)
	}
	for _, l := range listeners {
		_ = l.Close()
	}

	// Another program on one of the addresses would get part of the clients, with their tokens.
	for _, busy := range usable {
		taken, err := listenOn(t, busy, port)
		if err != nil {
			t.Fatal(err)
		}
		if listeners, err := listen(t.Context(), "localhost", port); !errors.Is(err, syscall.EADDRINUSE) || listeners != nil {
			t.Errorf("%s busy: listen = %v, %v", busy, listeners, err)
		}
		_ = taken.Close()
		for _, a := range usable {
			l, err := listenOn(t, a, port)
			if err != nil {
				t.Errorf("%s busy: %s was left open: %v", busy, a, err)
				continue
			}
			_ = l.Close()
		}
	}
}

func TestAddressMissing(t *testing.T) {
	for errno, want := range map[syscall.Errno]bool{
		syscall.EADDRNOTAVAIL: true, syscall.EAFNOSUPPORT: true, 10047: true, 10049: true,
		syscall.EADDRINUSE: false, syscall.EACCES: false, 10048: false, 10013: false,
	} {
		err := &net.OpError{Op: "listen", Err: os.NewSyscallError("bind", errno)}
		if got := addressMissing(err); got != want {
			t.Errorf("addressMissing(%d) = %v", errno, got)
		}
	}
	if addressMissing(errors.New("other")) {
		t.Error("an unknown error counts as a missing address")
	}
}

func TestHTTPErrorLogHidesItsText(t *testing.T) {
	var logs bytes.Buffer
	httpErrorLog(newLogger(&logs)).Printf("http: panic serving 10.0.0.1: %s", "s3cret")
	if got := logs.String(); strings.Contains(got, "s3cret") || strings.Contains(got, "10.0.0.1") || !strings.Contains(got, "level=ERROR") {
		t.Errorf("log = %q", got)
	}
}

func TestRunRemapsLocalhost(t *testing.T) {
	const localURI = "postgresql://someone:s3cret@localhost:1/appdb" //nolint:gosec // fake credentials: the tests check they never leak
	for _, c := range []struct {
		name     string
		env      map[string]string
		uri      string
		resolves bool
		want     string // the host in the log, or "" for no log
	}{
		{"name resolves", map[string]string{"DATABASE_DOCKER_REMAP_LOCALHOST": "true"}, localURI, true, "host.docker.internal"},
		{"name does not resolve", map[string]string{"DATABASE_DOCKER_REMAP_LOCALHOST": "true"}, localURI, false, "172.17.0.1"},
		{"another host", map[string]string{"DATABASE_DOCKER_REMAP_LOCALHOST": "true"}, testURI, true, ""},
		{"off", nil, localURI, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var asked []string
			lookupHost = func(ctx context.Context, host string) ([]string, error) {
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
					t.Errorf("lookup without a deadline of at most 1 s")
				}
				asked = append(asked, host)
				if !c.resolves {
					return nil, errors.New("no such host")
				}
				return []string{"192.168.65.254"}, nil
			}
			t.Cleanup(func() { lookupHost = net.DefaultResolver.LookupHost })
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			code, _, stderr := runWith(t, ctx, c.env, c.uri)
			if code != 0 {
				t.Errorf("code = %d, stderr = %q", code, stderr)
			}
			if c.env == nil && len(asked) > 0 {
				t.Errorf("looked up %v with the remap off", asked)
			}
			if c.env != nil && !slices.Equal(asked, []string{"host.docker.internal"}) {
				t.Errorf("looked up %v", asked)
			}
			logged := strings.Contains(stderr, "Docker host")
			if logged != (c.want != "") || c.want != "" && !strings.Contains(stderr, "host="+c.want) {
				t.Errorf("stderr = %q, want host %q", stderr, c.want)
			}
		})
	}
}
