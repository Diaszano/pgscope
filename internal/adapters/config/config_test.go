package config_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/adapters/config"
)

const uri = "postgres://h/db"

func envOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func parse(t *testing.T, env map[string]string, args ...string) (config.Config, error) {
	t.Helper()
	return config.Parse(args, envOf(env), &bytes.Buffer{})
}

func mustParse(t *testing.T, env map[string]string, args ...string) config.Config {
	t.Helper()
	cfg, err := parse(t, env, args...)
	if err != nil {
		t.Fatalf("Parse(%v) = %v", args, err)
	}
	return cfg
}

func TestParseArgs(t *testing.T) {
	t.Run("access mode flag forms", func(t *testing.T) {
		for _, args := range [][]string{
			{uri, "--access-mode=restricted"},
			{"--access-mode", "restricted", uri},
			{uri, "-access-mode", "restricted"},
		} {
			cfg := mustParse(t, nil, args...)
			if cfg.AccessMode != "restricted" || cfg.DatabaseURI != uri {
				t.Errorf("%v -> %q %q", args, cfg.AccessMode, cfg.DatabaseURI)
			}
		}
	})
	t.Run("defaults", func(t *testing.T) {
		cfg := mustParse(t, nil, uri)
		if cfg.AccessMode != "unrestricted" || cfg.Transport != "stdio" || cfg.HTTPHost != "localhost" || cfg.HTTPPort != 8000 {
			t.Errorf("defaults = %q %q %q %d", cfg.AccessMode, cfg.Transport, cfg.HTTPHost, cfg.HTTPPort)
		}
	})
	t.Run("streamable http host and port", func(t *testing.T) {
		cfg := mustParse(t, nil, uri, "--transport=streamable-http", "--streamable-http-host=127.0.0.1", "--streamable-http-port=9000")
		if cfg.Transport != "streamable-http" || cfg.HTTPHost != "127.0.0.1" || cfg.HTTPPort != 9000 {
			t.Errorf("got %q %q %d", cfg.Transport, cfg.HTTPHost, cfg.HTTPPort)
		}
	})
	t.Run("version needs no uri", func(t *testing.T) {
		if cfg := mustParse(t, nil, "--version"); !cfg.ShowVersion {
			t.Error("ShowVersion not set")
		}
	})
	t.Run("env uri wins", func(t *testing.T) {
		cfg := mustParse(t, map[string]string{"DATABASE_URI": "postgres://env/db"}, uri)
		if cfg.DatabaseURI != "postgres://env/db" {
			t.Errorf("uri = %q", cfg.DatabaseURI)
		}
	})
	t.Run("blank env uri falls back to the argument", func(t *testing.T) {
		if cfg := mustParse(t, map[string]string{"DATABASE_URI": "  "}, uri); cfg.DatabaseURI != uri {
			t.Errorf("uri = %q", cfg.DatabaseURI)
		}
	})

	errs := []struct {
		name string
		args []string
		want string
	}{
		{"extra argument", []string{uri, "extra"}, "unexpected argument"},
		{"extra argument before flag", []string{uri, "--transport=stdio", "extra"}, "unexpected argument"},
		{"bad access mode", []string{uri, "--access-mode=other"}, "access-mode"},
		{"sse transport", []string{"--transport=sse", uri}, "streamable-http"},
		{"sse host", []string{"--sse-host=x", uri}, "streamable-http"},
		{"sse port", []string{"--sse-port=1", uri}, "streamable-http"},
		{"empty access mode", []string{uri, "--access-mode="}, "access-mode"},
		{"empty access mode, separate", []string{"--access-mode", "", uri}, "access-mode"},
		{"empty access mode, repeated", []string{"--access-mode=restricted", "--access-mode=", uri}, "access-mode"},
		{"empty transport", []string{uri, "--transport="}, "transport"},
		{"hex port", []string{uri, "--streamable-http-port=0x50"}, "port"},
		{"empty first positional", []string{"", uri}, "unexpected argument"},
		{"port zero", []string{uri, "--streamable-http-port=0"}, "port"},
		{"port too large", []string{uri, "--streamable-http-port=65536"}, "port"},
		{"no uri", nil, "DATABASE_URI environment variable or a database URL argument is required"},
		{"unknown flag", []string{uri, "--nope"}, "invalid command line"},
	}
	for _, tc := range errs {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parse(t, nil, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}

	t.Run("extra argument error does not echo it", func(t *testing.T) {
		_, err := parse(t, nil, uri, "postgres://u:s3cret@h/db")
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAutoDiscoverDefaultsToRestricted(t *testing.T) {
	env := map[string]string{"DATABASE_URI": uri, "DATABASE_AUTO_DISCOVER": "true"}
	if got := mustParse(t, env).AccessMode; got != "restricted" {
		t.Errorf("mode = %q", got)
	}
	if got := mustParse(t, env, "--access-mode=unrestricted").AccessMode; got != "unrestricted" {
		t.Errorf("explicit mode = %q", got)
	}
}

func TestIncludeTrace(t *testing.T) {
	if mustParse(t, map[string]string{"DATABASE_URI": uri}).IncludeTrace {
		t.Error("the trace is on by default")
	}
	for value, want := range map[string]bool{"true": true, "TRUE": true, "false": false, " ": false} {
		if got := mustParse(t, map[string]string{"DATABASE_URI": uri, "PGSCOPE_INCLUDE_TRACE": value}).IncludeTrace; got != want {
			t.Errorf("%q: %v", value, got)
		}
	}
	// The old name is not read.
	if mustParse(t, map[string]string{"DATABASE_URI": uri, "PGSCOPE_INCLUDE_LANGFUSE_TRACE": "true"}).IncludeTrace {
		t.Error("PGSCOPE_INCLUDE_LANGFUSE_TRACE turned the trace on")
	}
	if _, err := parse(t, map[string]string{"DATABASE_URI": uri, "PGSCOPE_INCLUDE_TRACE": "maybe"}); err == nil ||
		err.Error() != "PGSCOPE_INCLUDE_TRACE must be one of true/false, 1/0, yes/no" {
		t.Errorf("error %v", err)
	}
}

func TestDatabaseEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		cfg := mustParse(t, map[string]string{"DATABASE_URI": uri})
		if cfg.AutoDiscover || cfg.DefaultDatabase != "" || len(cfg.Allowed) != 0 || len(cfg.Excluded) != 0 ||
			cfg.DiscoveryTTL != 60*time.Second || cfg.MaxPools != 4 || cfg.PoolMaxSize != 2 || cfg.PoolIdle != 600*time.Second {
			t.Errorf("defaults = %+v", cfg.DiscoveryTTL)
		}
	})
	t.Run("csv and json names verbatim", func(t *testing.T) {
		cfg := mustParse(t, map[string]string{
			"DATABASE_URI":                   uri,
			"DATABASE_AUTO_DISCOVER":         "YES",
			"DATABASE_DEFAULT_DATABASE":      " App_Test ",
			"DATABASE_ALLOWED_DATABASES":     " App_Test , b ,",
			"DATABASE_EXCLUDED_DATABASES":    `["x,y", "Z"]`,
			"DATABASE_DISCOVERY_TTL_SECONDS": "5",
			"DATABASE_MAX_POOLS":             "7",
			"DATABASE_POOL_MAX_SIZE":         "3",
			"DATABASE_POOL_IDLE_SECONDS":     "9",
		})
		if !cfg.AutoDiscover || cfg.DefaultDatabase != "App_Test" {
			t.Errorf("auto=%v default=%q", cfg.AutoDiscover, cfg.DefaultDatabase)
		}
		if fmt.Sprint(cfg.Allowed) != "[App_Test b]" || fmt.Sprint([]string(cfg.Excluded)) != "[x,y Z]" {
			t.Errorf("allowed=%q excluded=%q", cfg.Allowed, cfg.Excluded)
		}
		if cfg.DiscoveryTTL != 5*time.Second || cfg.MaxPools != 7 || cfg.PoolMaxSize != 3 || cfg.PoolIdle != 9*time.Second {
			t.Errorf("limits = %v %d %d %v", cfg.DiscoveryTTL, cfg.MaxPools, cfg.PoolMaxSize, cfg.PoolIdle)
		}
	})
	t.Run("blank values count as absent", func(t *testing.T) {
		cfg := mustParse(t, map[string]string{
			"DATABASE_URI": uri, "DATABASE_AUTO_DISCOVER": " ", "DATABASE_MAX_POOLS": "", "DATABASE_ALLOWED_DATABASES": "  ",
		})
		if cfg.AutoDiscover || cfg.MaxPools != 4 || cfg.Allowed != nil {
			t.Errorf("cfg = %+v", cfg)
		}
	})

	bad := []struct{ name, key, value, want string }{
		{"bool", "DATABASE_AUTO_DISCOVER", "maybe", "DATABASE_AUTO_DISCOVER must be one of true/false, 1/0, yes/no"},
		{"ttl zero", "DATABASE_DISCOVERY_TTL_SECONDS", "0", "DATABASE_DISCOVERY_TTL_SECONDS must be >= 1"},
		{"ttl text", "DATABASE_DISCOVERY_TTL_SECONDS", "abc", "DATABASE_DISCOVERY_TTL_SECONDS must be an integer"},
		{"idle too large", "DATABASE_POOL_IDLE_SECONDS", "9223372037", "too large"},
		{"pools zero", "DATABASE_MAX_POOLS", "0", "DATABASE_MAX_POOLS must be >= 1"},
		{"pool size zero", "DATABASE_POOL_MAX_SIZE", "0", "DATABASE_POOL_MAX_SIZE must be >= 1"},
		{"idle negative", "DATABASE_POOL_IDLE_SECONDS", "-1", "DATABASE_POOL_IDLE_SECONDS must be >= 1"},
		{"non string item", "DATABASE_ALLOWED_DATABASES", `["a", 1]`, "DATABASE_ALLOWED_DATABASES must be a JSON array of strings"},
		{"bad json", "DATABASE_ALLOWED_DATABASES", "[not json", "DATABASE_ALLOWED_DATABASES is not a valid JSON array"},
		{"trailing json", "DATABASE_EXCLUDED_DATABASES", `["a"]x`, "DATABASE_EXCLUDED_DATABASES is not a valid JSON array"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parse(t, map[string]string{"DATABASE_URI": uri, tc.key: tc.value})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestQueryBudgetEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		q := mustParse(t, map[string]string{"DATABASE_URI": uri}).Query
		want := config.QueryBudget{
			DefaultMaxRows: 200, HardMaxRows: 5000, DefaultTimeout: 15 * time.Second, HardTimeout: 60 * time.Second,
			MaxResultBytes: 2097152, MaxConcurrency: 4, ConfirmDestructive: "when_supported",
		}
		if q != want {
			t.Errorf("query = %+v", q)
		}
	})
	t.Run("custom, case-insensitive", func(t *testing.T) {
		q := mustParse(t, map[string]string{
			"DATABASE_URI": uri, "DATABASE_QUERY_GUARDRAILS_ENABLED": "TRUE", "DATABASE_CONFIRM_DESTRUCTIVE": "Required",
			"DATABASE_QUERY_DEFAULT_MAX_ROWS": "10", "DATABASE_QUERY_HARD_MAX_ROWS": "20",
			"DATABASE_QUERY_DEFAULT_TIMEOUT_SECONDS": "2", "DATABASE_QUERY_HARD_TIMEOUT_SECONDS": "3",
			"DATABASE_QUERY_MAX_RESULT_BYTES": "99", "DATABASE_QUERY_MAX_CONCURRENCY": "8",
		}).Query
		if !q.Enabled || q.ConfirmDestructive != "required" || q.DefaultMaxRows != 10 || q.HardMaxRows != 20 ||
			q.DefaultTimeout != 2*time.Second || q.HardTimeout != 3*time.Second || q.MaxResultBytes != 99 || q.MaxConcurrency != 8 {
			t.Errorf("query = %+v", q)
		}
	})

	bad := []struct{ key, value, want string }{
		{"DATABASE_QUERY_DEFAULT_MAX_ROWS", "secret", "DATABASE_QUERY_DEFAULT_MAX_ROWS must be a positive integer"},
		{"DATABASE_QUERY_DEFAULT_MAX_ROWS", "", "must be a positive integer"},
		{"DATABASE_QUERY_GUARDRAILS_ENABLED", "secret", "DATABASE_QUERY_GUARDRAILS_ENABLED must be a boolean"},
		{"DATABASE_QUERY_GUARDRAILS_ENABLED", "", "must be a boolean"},
		{"DATABASE_CONFIRM_DESTRUCTIVE", "secret", "DATABASE_CONFIRM_DESTRUCTIVE must be 'when_supported' or 'required'"},
		{"DATABASE_QUERY_MAX_CONCURRENCY", "true", "must be a positive integer"},
		{"DATABASE_QUERY_MAX_RESULT_BYTES", "0", "DATABASE_QUERY_MAX_RESULT_BYTES must be between 1 and 67108864"},
		{"DATABASE_QUERY_MAX_CONCURRENCY", "-1", "must be a positive integer"},
		{"DATABASE_QUERY_MAX_CONCURRENCY", "1.2", "must be a positive integer"},
		{"DATABASE_QUERY_MAX_CONCURRENCY", "257", "must be between 1 and 256"},
		{"DATABASE_QUERY_DEFAULT_MAX_ROWS", "10000001", "must be between 1 and 10000000"},
		{"DATABASE_QUERY_HARD_MAX_ROWS", "999999999999999999999", "must be between 1 and 10000000"},
		{"DATABASE_QUERY_HARD_TIMEOUT_SECONDS", "3601", "must be between 1 and 3600"},
		{"DATABASE_QUERY_MAX_RESULT_BYTES", "67108865", "must be between 1 and 67108864"},
		{"DATABASE_QUERY_MAX_RESULT_BYTES", "٣", "must be a positive integer"},
	}
	for _, tc := range bad {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			_, err := parse(t, map[string]string{"DATABASE_URI": uri, tc.key: tc.value})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if tc.value == "secret" && strings.Contains(err.Error(), "secret") {
				t.Errorf("error echoes the value: %v", err)
			}
		})
	}

	t.Run("default cannot exceed hard", func(t *testing.T) {
		_, err := parse(t, map[string]string{"DATABASE_URI": uri, "DATABASE_QUERY_DEFAULT_MAX_ROWS": "600", "DATABASE_QUERY_HARD_MAX_ROWS": "500"})
		if err == nil || !strings.Contains(err.Error(), "DATABASE_QUERY_DEFAULT_MAX_ROWS cannot exceed DATABASE_QUERY_HARD_MAX_ROWS") {
			t.Fatalf("err = %v", err)
		}
		_, err = parse(t, map[string]string{"DATABASE_URI": uri, "DATABASE_QUERY_DEFAULT_TIMEOUT_SECONDS": "6", "DATABASE_QUERY_HARD_TIMEOUT_SECONDS": "5"})
		if err == nil || !strings.Contains(err.Error(), "DATABASE_QUERY_DEFAULT_TIMEOUT_SECONDS cannot exceed DATABASE_QUERY_HARD_TIMEOUT_SECONDS") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestPaginationEnv(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		p := mustParse(t, map[string]string{"DATABASE_URI": uri}).Pagination
		want := config.Pagination{Enabled: true, DefaultPageSize: 100, MaxPageSize: 1000, CursorTTL: 300 * time.Second, MaxActiveCursors: 100}
		if p != want {
			t.Errorf("pagination = %+v", p)
		}
	})
	t.Run("custom", func(t *testing.T) {
		p := mustParse(t, map[string]string{
			"DATABASE_URI": uri, "DATABASE_PAGINATION_ENABLED": "No", "DATABASE_PAGINATION_DEFAULT_PAGE_SIZE": "5",
			"DATABASE_PAGINATION_MAX_PAGE_SIZE": "6", "DATABASE_PAGINATION_CURSOR_TTL_SECONDS": "7", "DATABASE_PAGINATION_MAX_ACTIVE_CURSORS": "8",
		}).Pagination
		want := config.Pagination{Enabled: false, DefaultPageSize: 5, MaxPageSize: 6, CursorTTL: 7 * time.Second, MaxActiveCursors: 8}
		if p != want {
			t.Errorf("pagination = %+v", p)
		}
	})
	bad := []struct{ key, value, want string }{
		{"DATABASE_PAGINATION_ENABLED", "maybe", "DATABASE_PAGINATION_ENABLED must be a boolean"},
		{"DATABASE_PAGINATION_ENABLED", "", "DATABASE_PAGINATION_ENABLED must be a boolean"},
		{"DATABASE_PAGINATION_DEFAULT_PAGE_SIZE", "0", "DATABASE_PAGINATION_DEFAULT_PAGE_SIZE must be a positive integer"},
		{"DATABASE_PAGINATION_MAX_PAGE_SIZE", "", "DATABASE_PAGINATION_MAX_PAGE_SIZE must be a positive integer"},
		{"DATABASE_PAGINATION_CURSOR_TTL_SECONDS", "-3", "must be a positive integer"},
		{"DATABASE_PAGINATION_MAX_ACTIVE_CURSORS", "1.5", "must be a positive integer"},
		{"DATABASE_PAGINATION_MAX_ACTIVE_CURSORS", "99999999999999999999", "must be a positive integer"},
		{"DATABASE_PAGINATION_CURSOR_TTL_SECONDS", "9223372036854775807", "must be a positive integer"},
		{"DATABASE_PAGINATION_CURSOR_TTL_SECONDS", "9223372037", "too large"},
		{"DATABASE_PAGINATION_DEFAULT_PAGE_SIZE", "2000", "DATABASE_PAGINATION_DEFAULT_PAGE_SIZE cannot exceed DATABASE_PAGINATION_MAX_PAGE_SIZE"},
	}
	for _, tc := range bad {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			_, err := parse(t, map[string]string{"DATABASE_URI": uri, tc.key: tc.value})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

const token = "test-bearer-token-with-at-least-32-characters"

func TestConfigNeverLogsSecrets(t *testing.T) {
	cfg := mustParse(t, map[string]string{ //nolint:gosec // fake credentials: the test checks they never leak
		"DATABASE_URI":             "postgres://u:s3cret@h/db",
		"MCP_HTTP_AUTH_TOKEN":      token,
		"MCP_HTTP_ALLOWED_HOSTS":   "mcp.example.test",
		"MCP_HTTP_ALLOWED_ORIGINS": "https://client.example.test",
	}, "--transport=streamable-http")
	if cfg.HTTPAuth.Token != token {
		t.Fatal("token not parsed")
	}

	var logs bytes.Buffer
	for _, h := range []slog.Handler{slog.NewTextHandler(&logs, nil), slog.NewJSONHandler(&logs, nil)} {
		l := slog.New(h)
		l.Info("c", "config", cfg)
		l.Info("c", "config", &cfg)
		l.Info("a", "auth", cfg.HTTPAuth)
		l.Info("a", "auth", &cfg.HTTPAuth)
	}
	for _, v := range []any{cfg, &cfg, cfg.HTTPAuth, &cfg.HTTPAuth} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			fmt.Fprintf(&logs, verb+"\n", v)
		}
	}
	out := logs.String()
	for _, secret := range []string{"s3cret", token, "postgres://"} {
		if strings.Contains(out, secret) {
			t.Fatalf("output leaks %q:\n%s", secret, out)
		}
	}
}

func TestCommandLineNeverEchoesURI(t *testing.T) {
	const secret = "postgres://u:s3cret@h/db" //nolint:gosec // fake credentials: the test checks they never leak
	cases := [][]string{
		{"--access-mode", secret},
		{"--access-mode=" + secret},
		{"--transport", secret},
		{"--transport=" + secret},
		{"--streamable-http-port", secret},
		{"--streamable-http-port=" + secret},
		{"--streamable-http-host"},
		{"--streamable-http-host", secret},
		{"--version=" + secret},
		{"-" + secret},
		{"--=" + secret},
		{"--" + secret},
		{"--sse-host=" + secret},
		{"--sse-port", secret},
		{secret, secret},
		{secret, "--access-mode=" + secret},
		{"--help=" + secret},
	}
	for _, args := range cases {
		var stderr bytes.Buffer
		_, err := config.Parse(args, envOf(nil), &stderr)
		if err == nil {
			t.Errorf("%v: no error", args)
			continue
		}
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(stderr.String(), "s3cret") {
			t.Errorf("%v leaks: err=%q stderr=%q", args, err, stderr.String())
		}
	}
}

// The host is logged when the server cannot listen, so a misplaced URI must not get that far.
func TestHostRefusesAURI(t *testing.T) {
	for _, host := range []string{"postgres://u:s3cret@h/db", "u:s3cret@h", "h/db"} {
		_, err := parse(t, nil, uri, "--streamable-http-host", host)
		if err == nil || err.Error() != "invalid --streamable-http-host: must be a host name or an IP address" {
			t.Errorf("%q: error = %v", host, err)
		}
	}
}

func TestHelpPrintsUsage(t *testing.T) {
	// -h still prints usage and returns flag.ErrHelp.
	var stderr bytes.Buffer
	if _, err := config.Parse([]string{"-h"}, envOf(nil), &stderr); !errors.Is(err, flag.ErrHelp) || !strings.Contains(stderr.String(), "access-mode") {
		t.Errorf("err=%v stderr=%q", err, stderr.String())
	}
}

func TestJSONIsRedacted(t *testing.T) {
	cfg := mustParse(t, map[string]string{"DATABASE_URI": "postgres://u:s3cret@h/db"}) //nolint:gosec // fake credentials
	cfg.HTTPAuth.Token = token
	for _, v := range []any{cfg, &cfg, cfg.HTTPAuth, &cfg.HTTPAuth, struct{ C config.Config }{cfg}} {
		b, err := json.Marshal(v)
		if err != nil || strings.Contains(string(b), "s3cret") || strings.Contains(string(b), token) {
			t.Errorf("json = %s, err = %v", b, err)
		}
	}
}

func TestPortIsDecimal(t *testing.T) {
	if got := mustParse(t, nil, uri, "--streamable-http-port=010").HTTPPort; got != 10 {
		t.Errorf("port = %d, want 10", got)
	}
}

// secretURI is what a user pastes into the wrong variable.
const secretURI = "postgres://u:s3cret@h/db" //nolint:gosec // fake credentials: the test checks they never leak

func TestNoVariableValueIsEverEchoed(t *testing.T) {
	var vars []string
	seen := map[string]bool{}
	for _, f := range []string{"config.go", "http.go"} {
		src, err := os.ReadFile(f) //nolint:gosec // fixed file names of this package
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`"((?:DATABASE|MCP_HTTP|PGSCOPE)_[A-Z_]+)"`).FindAllStringSubmatch(string(src), -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				vars = append(vars, m[1])
			}
		}
	}
	if len(vars) < 20 {
		t.Fatalf("found only %v", vars)
	}
	for _, name := range vars {
		for _, discover := range []string{"", "true"} {
			for _, extra := range [][]string{nil, {"--transport=streamable-http"}} {
				env := map[string]string{"DATABASE_URI": uri, name: secretURI}
				if discover != "" && name != "DATABASE_AUTO_DISCOVER" {
					env["DATABASE_AUTO_DISCOVER"] = discover
				}
				var stderr bytes.Buffer
				_, err := config.Parse(append([]string{}, extra...), envOf(env), &stderr)
				if err != nil && strings.Contains(err.Error(), "s3cret") || strings.Contains(stderr.String(), "s3cret") {
					t.Errorf("%s (discover=%q, %v): err=%v stderr=%q", name, discover, extra, err, stderr.String())
				}
			}
		}
	}
}

func TestLogValueIsRedacted(t *testing.T) {
	cfg := mustParse(t, map[string]string{"DATABASE_URI": uri, "DATABASE_DEFAULT_DATABASE": "app"})
	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("c", "config", cfg, "auth", cfg.HTTPAuth)
	if strings.Contains(logs.String(), "app") || strings.Contains(logs.String(), "stdio") {
		t.Errorf("slog lists fields: %s", logs.String())
	}
}

func TestDockerRemapLocalhost(t *testing.T) {
	if mustParse(t, map[string]string{"DATABASE_URI": uri}).DockerRemapLocalhost {
		t.Error("the remap is on by default")
	}
	// Like the old entrypoint: exactly true or false, and empty is the default.
	for value, want := range map[string]bool{"true": true, "false": false, "": false} {
		env := map[string]string{"DATABASE_URI": uri, "DATABASE_DOCKER_REMAP_LOCALHOST": value}
		if got := mustParse(t, env).DockerRemapLocalhost; got != want {
			t.Errorf("%q: %v", value, got)
		}
	}
	for _, value := range []string{"TRUE", "1", "yes", " ", "maybe"} {
		_, err := parse(t, map[string]string{"DATABASE_URI": uri, "DATABASE_DOCKER_REMAP_LOCALHOST": value})
		if err == nil || err.Error() != "Invalid DATABASE_DOCKER_REMAP_LOCALHOST value; expected true or false." {
			t.Errorf("%q: error %v", value, err)
		}
	}
}

func TestRemapLocalhost(t *testing.T) {
	const host = "host.docker.internal"
	for _, c := range []struct{ in, want string }{
		{"postgres://u:p@localhost:5433/db?sslmode=disable&x=y", "postgres://u:p@host.docker.internal:5433/db?sslmode=disable&x=y"},
		{"postgres://LocalHost/db", "postgres://host.docker.internal/db"},
		{"postgresql://localhost", "postgresql://host.docker.internal"},
		{"POSTGRES://localhost/db", "POSTGRES://host.docker.internal/db"},
		{"postgres://u@localhost/db", "postgres://u@host.docker.internal/db"},
		{"postgres://u:p%40localhost@localhost/db", "postgres://u:p%40localhost@host.docker.internal/db"},
		{"postgres://u:a@localhost@localhost:1/db", "postgres://u:a@localhost@host.docker.internal:1/db"},
		{"postgres://localhost?host=localhost", "postgres://host.docker.internal?host=localhost"},
		{"postgres://u:localhost@h/db", "postgres://u:localhost@h/db"},
		{"postgres://localhost.example/db", "postgres://localhost.example/db"},
		{"postgres://127.0.0.1/db", "postgres://127.0.0.1/db"},
		{"postgres://[::1]/db", "postgres://[::1]/db"},
		{"mysql://localhost/db", "mysql://localhost/db"},
		{"host=localhost dbname=db", "host=localhost dbname=db"},
		{"localhost", "localhost"},
		{"", ""},
	} {
		if got := config.RemapLocalhost(c.in, host); got != c.want {
			t.Errorf("RemapLocalhost(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
