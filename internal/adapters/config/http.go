package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// HTTPAuth is the bearer-token policy of the HTTP transport. An empty Token means no authentication.
type HTTPAuth struct {
	Token   string
	Hosts   []string
	Origins []string
}

// Format keeps the token out of every fmt verb, as a value and as a pointer.
func (HTTPAuth) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "config.HTTPAuth{redacted}") }

func (HTTPAuth) MarshalJSON() ([]byte, error) { return []byte(`"config.HTTPAuth{redacted}"`), nil }

// LogValue keeps the token out of slog.
func (a HTTPAuth) LogValue() slog.Value {
	return slog.GroupValue(slog.Bool("token_set", a.Token != ""), slog.Any("hosts", a.Hosts), slog.Any("origins", a.Origins))
}

const (
	errInvalidAuth = "Invalid HTTP authentication configuration."
	errNeedsAuth   = "Authenticated HTTP configuration is required for non-loopback binds."
)

var (
	authorityChars = regexp.MustCompile(`^[A-Za-z0-9.\[\]:-]+$`)
	hostLabel      = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)
)

// httpAuthFromEnv reads the three MCP_HTTP_* variables: any one of them defined requires all three.
func httpAuthFromEnv(getenv func(string) (string, bool)) (HTTPAuth, error) {
	token, hasToken := getenv("MCP_HTTP_AUTH_TOKEN")
	hosts, hasHosts := getenv("MCP_HTTP_ALLOWED_HOSTS")
	origins, hasOrigins := getenv("MCP_HTTP_ALLOWED_ORIGINS")
	if !hasToken && !hasHosts && !hasOrigins {
		return HTTPAuth{}, nil
	}
	a := HTTPAuth{Token: token}
	if hasHosts {
		a.Hosts = splitTrim(hosts)
	}
	if hasOrigins {
		a.Origins = splitTrim(origins)
	}
	if !hasToken || !a.valid() {
		return HTTPAuth{}, errors.New(errInvalidAuth) //nolint:staticcheck // the message is fixed and ends with a period
	}
	return a, nil
}

func splitTrim(s string) []string {
	parts := strings.Split(s, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}

func (a HTTPAuth) valid() bool {
	if len(a.Token) < 32 || len(a.Hosts) == 0 || len(a.Origins) == 0 {
		return false
	}
	for i := 0; i < len(a.Token); i++ {
		if a.Token[i] < 33 || a.Token[i] > 126 {
			return false
		}
	}
	for _, h := range a.Hosts {
		if !validAuthority(h) {
			return false
		}
	}
	for _, o := range a.Origins {
		if !strings.HasPrefix(o, "https://") || !validAuthority(o[len("https://"):]) {
			return false
		}
	}
	return true
}

// validAuthority accepts host[:port]: a DNS name or a bracketed IPv6 address, nothing else.
func validAuthority(v string) bool {
	if !authorityChars.MatchString(v) {
		return false
	}
	u, err := url.Parse("https://" + v)
	if err != nil || u.Hostname() == "" {
		return false
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.Is6()
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
