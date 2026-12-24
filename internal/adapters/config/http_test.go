package config_test

import (
	"strings"
	"testing"
)

const (
	invalidAuth = "Invalid HTTP authentication configuration."
	needsAuth   = "Authenticated HTTP configuration is required for non-loopback binds."
)

func authEnv() map[string]string {
	return map[string]string{
		"DATABASE_URI":             uri,
		"MCP_HTTP_AUTH_TOKEN":      token,
		"MCP_HTTP_ALLOWED_HOSTS":   "mcp.example.test",
		"MCP_HTTP_ALLOWED_ORIGINS": "https://client.example.test",
	}
}

func TestHTTPAuthParsed(t *testing.T) {
	env := authEnv()
	env["MCP_HTTP_ALLOWED_HOSTS"] = "a.test, [::1]:8443 ,b.test:9"
	env["MCP_HTTP_ALLOWED_ORIGINS"] = "https://c.test,https://d.test:444"
	cfg := mustParse(t, env, "--transport=streamable-http", "--streamable-http-host=0.0.0.0")
	a := cfg.HTTPAuth
	if a.Token != token || strings.Join(a.Hosts, "|") != "a.test|[::1]:8443|b.test:9" || strings.Join(a.Origins, "|") != "https://c.test|https://d.test:444" {
		t.Errorf("auth = %v %v", a.Hosts, a.Origins)
	}
}

func TestNonLoopbackRequiresAuth(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "::", "192.0.2.1", "example.test", "127.0.0.1.example.test", "", "localhost."} {
		_, err := parse(t, map[string]string{"DATABASE_URI": uri}, "--transport=streamable-http", "--streamable-http-host="+host)
		if err == nil || err.Error() != needsAuth {
			t.Errorf("host %q: err = %v", host, err)
		}
	}
}

func TestLoopbackAllowedWithoutAuth(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1", "127.1.2.3", "::1"} {
		cfg := mustParse(t, map[string]string{"DATABASE_URI": uri}, "--transport=streamable-http", "--streamable-http-host="+host)
		if cfg.HTTPAuth.Token != "" {
			t.Errorf("host %q: token set", host)
		}
	}
}

func TestNonLoopbackWithAuth(t *testing.T) {
	mustParse(t, authEnv(), "--transport=streamable-http", "--streamable-http-host=0.0.0.0")
	mustParse(t, authEnv(), "--transport=streamable-http", "--streamable-http-host=127.0.0.1")
}

func TestStdioIgnoresHTTPEnv(t *testing.T) {
	cfg := mustParse(t, map[string]string{"DATABASE_URI": uri, "MCP_HTTP_AUTH_TOKEN": "invalid"})
	if cfg.HTTPAuth.Token != "" {
		t.Error("stdio kept the HTTP auth")
	}
}

func TestInvalidAuthConfigIsSanitized(t *testing.T) {
	cases := []struct{ key, value string }{
		{"MCP_HTTP_AUTH_TOKEN", ""},
		{"MCP_HTTP_AUTH_TOKEN", "short-secret"},
		{"MCP_HTTP_AUTH_TOKEN", " " + strings.Repeat("secret", 8)},
		{"MCP_HTTP_AUTH_TOKEN", strings.Repeat("secret", 8) + "\n"},
		{"MCP_HTTP_AUTH_TOKEN", strings.Repeat("é", 40)},
		{"MCP_HTTP_ALLOWED_HOSTS", "*"},
		{"MCP_HTTP_ALLOWED_HOSTS", "example.test:*"},
		{"MCP_HTTP_ALLOWED_HOSTS", "https://example.test"},
		{"MCP_HTTP_ALLOWED_HOSTS", "user:password@example.test"},
		{"MCP_HTTP_ALLOWED_HOSTS", "example.test:99999"},
		{"MCP_HTTP_ALLOWED_HOSTS", "example.test:0"},
		{"MCP_HTTP_ALLOWED_HOSTS", "example.test,"},
		{"MCP_HTTP_ALLOWED_HOSTS", ""},
		{"MCP_HTTP_ALLOWED_HOSTS", "-bad.test"},
		{"MCP_HTTP_ALLOWED_HOSTS", "[example]"},
		{"MCP_HTTP_ALLOWED_HOSTS", "[127.0.0.1]"},
		{"MCP_HTTP_ALLOWED_ORIGINS", "http://example.test"},
		{"MCP_HTTP_ALLOWED_ORIGINS", "https://example.test/path"},
		{"MCP_HTTP_ALLOWED_ORIGINS", "https://example.test?secret=value"},
		{"MCP_HTTP_ALLOWED_ORIGINS", "https://user:password@example.test"},
		{"MCP_HTTP_ALLOWED_ORIGINS", "https://*.example.test"},
		{"MCP_HTTP_ALLOWED_ORIGINS", "null"},
		{"MCP_HTTP_ALLOWED_ORIGINS", ""},
	}
	for _, tc := range cases {
		env := authEnv()
		env[tc.key] = tc.value
		_, err := parse(t, env, "--transport=streamable-http")
		if err == nil || err.Error() != invalidAuth {
			t.Errorf("%s=%q: err = %v", tc.key, tc.value, err)
		}
	}
}

func TestPartialAuthConfigRejected(t *testing.T) {
	for _, key := range []string{"MCP_HTTP_AUTH_TOKEN", "MCP_HTTP_ALLOWED_HOSTS", "MCP_HTTP_ALLOWED_ORIGINS"} {
		env := authEnv()
		delete(env, key)
		_, err := parse(t, env, "--transport=streamable-http")
		if err == nil || err.Error() != invalidAuth {
			t.Errorf("without %s: err = %v", key, err)
		}
	}
}
