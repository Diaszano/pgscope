// Package config turns command line arguments and environment variables into one validated Config.
package config

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"
)

// Config is the validated server configuration. It never prints the database URI or the HTTP token.
type Config struct {
	DatabaseURI            string
	AccessMode             string // "restricted" or "unrestricted"
	Transport              string // "stdio" or "streamable-http"
	HTTPHost               string
	HTTPPort               int
	AutoDiscover           bool
	DefaultDatabase        string // only DATABASE_DEFAULT_DATABASE; main completes it with the database of the URI
	Allowed, Excluded      []string
	DiscoveryTTL, PoolIdle time.Duration
	MaxPools, PoolMaxSize  int
	Query                  QueryBudget
	Pagination             Pagination
	HTTPAuth               HTTPAuth
	IncludeTrace           bool // PGSCOPE_INCLUDE_TRACE: the trace of the index search in its answer
	DockerRemapLocalhost   bool // DATABASE_DOCKER_REMAP_LOCALHOST: main points localhost in DatabaseURI at the Docker host
	ShowVersion            bool
}

// QueryBudget holds the DATABASE_QUERY_* and DATABASE_CONFIRM_DESTRUCTIVE settings.
type QueryBudget struct {
	Enabled                        bool
	DefaultMaxRows, HardMaxRows    int
	DefaultTimeout, HardTimeout    time.Duration
	MaxResultBytes, MaxConcurrency int
	ConfirmDestructive             string // "when_supported" or "required"
}

// Pagination holds the DATABASE_PAGINATION_* settings.
type Pagination struct {
	Enabled                      bool
	DefaultPageSize, MaxPageSize int
	CursorTTL                    time.Duration
	MaxActiveCursors             int
}

// Format and MarshalJSON keep the URI and the token out of fmt and JSON, as a value and as a pointer.
// A struct that holds a Config in an unexported field must not be printed: fmt cannot call Format there.
func (Config) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "config.Config{redacted}") }

func (Config) MarshalJSON() ([]byte, error) { return []byte(`"config.Config{redacted}"`), nil }

// LogValue logs nothing but the redaction marker, like Format.
func (Config) LogValue() slog.Value { return slog.StringValue("config.Config{redacted}") }

// Parse builds the Config from args (without the program name) and the environment. stderr receives the usage text for -h.
func Parse(args []string, getenv func(string) (string, bool), stderr io.Writer) (Config, error) {
	var (
		accessMode, transport = "", "stdio"
		host                  = "localhost"
		port                  = 8000
		removed, version      bool
		bad                   error // first invalid option value; fixed text, never the value itself
	)
	reject := func(err error) {
		if bad == nil {
			bad = err
		}
	}
	fs := flag.NewFlagSet("pgscope", flag.ContinueOnError)
	// The flag package quotes offending values in its errors and the URL may carry a password,
	// so its output is discarded and its error texts are never returned.
	fs.SetOutput(io.Discard)
	fs.Func("access-mode", "SQL access mode: unrestricted or restricted (default: unrestricted, or restricted with DATABASE_AUTO_DISCOVER=true)", func(v string) error {
		if v != "restricted" && v != "unrestricted" {
			reject(errors.New("invalid --access-mode: must be restricted or unrestricted"))
		}
		accessMode = v
		return nil
	})
	fs.Func("transport", "MCP transport: stdio or streamable-http", func(v string) error {
		if v != "stdio" && v != "streamable-http" {
			reject(errors.New("invalid --transport: must be stdio or streamable-http"))
		}
		transport = v
		return nil
	})
	fs.Func("streamable-http-host", "host to bind the streamable HTTP server to (default localhost)", func(v string) error {
		// The host is logged, and a URI put here by mistake can carry a password.
		if strings.ContainsAny(v, "@/") {
			reject(errors.New("invalid --streamable-http-host: must be a host name or an IP address"))
		}
		host = v
		return nil
	})
	fs.Func("streamable-http-port", "port of the streamable HTTP server (default 8000)", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil || n < 1 {
			reject(errors.New("invalid --streamable-http-port: must be a decimal number between 1 and 65535"))
		}
		port = int(n)
		return nil
	})
	for _, name := range []string{"sse-host", "sse-port"} {
		fs.Func(name, "removed: use --transport=streamable-http", func(string) error { removed = true; return nil })
	}
	fs.BoolVar(&version, "version", false, "print the version and exit")

	var dbURL string
	var haveURL bool
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fs.SetOutput(stderr)
				fs.PrintDefaults()
				return Config{}, err
			}
			if bad != nil {
				return Config{}, bad
			}
			return Config{}, errors.New("invalid command line options: run with -h for usage")
		}
		if fs.NArg() == 0 {
			break
		}
		// Flags may follow the URL: take the first positional and parse the rest again.
		if haveURL {
			return Config{}, errors.New("unexpected argument: only one database URL is accepted")
		}
		dbURL, haveURL, args = fs.Arg(0), true, fs.Args()[1:]
	}
	if bad != nil {
		return Config{}, bad
	}
	if version {
		return Config{ShowVersion: true}, nil
	}
	if removed {
		return Config{}, errors.New("the sse transport was removed: use --transport=streamable-http")
	}

	cfg := Config{Transport: transport, HTTPHost: host, HTTPPort: port}
	if transport != "stdio" {
		auth, err := httpAuthFromEnv(getenv)
		if err != nil {
			return Config{}, err
		}
		if !isLoopback(host) && auth.Token == "" {
			return Config{}, errors.New(errNeedsAuth) //nolint:staticcheck // the message is fixed and ends with a period
		}
		cfg.HTTPAuth = auth
	}

	e := env(getenv)
	if err := cfg.parseDatabase(e, dbURL); err != nil {
		return Config{}, err
	}
	var err error
	if cfg.Query, err = parseQueryBudget(e); err != nil {
		return Config{}, err
	}
	if cfg.Pagination, err = parsePagination(e); err != nil {
		return Config{}, err
	}
	if cfg.IncludeTrace, err = e.flexBool("PGSCOPE_INCLUDE_TRACE", false); err != nil {
		return Config{}, err
	}
	switch remap, _ := getenv("DATABASE_DOCKER_REMAP_LOCALHOST"); remap {
	case "true":
		cfg.DockerRemapLocalhost = true
	case "false", "":
	default:
		return Config{}, errors.New("Invalid DATABASE_DOCKER_REMAP_LOCALHOST value; expected true or false.") //nolint:staticcheck // the message of the old Docker entrypoint
	}
	switch {
	case accessMode != "":
		cfg.AccessMode = accessMode
	case cfg.AutoDiscover:
		cfg.AccessMode = "restricted"
	default:
		cfg.AccessMode = "unrestricted"
	}
	return cfg, nil
}

type env func(string) (string, bool)

// trimmed returns the value without surrounding spaces; empty counts as absent.
func (e env) trimmed(name string) (string, bool) {
	v, _ := e(name)
	v = strings.TrimSpace(v)
	return v, v != ""
}

func (c *Config) parseDatabase(e env, dbURL string) error {
	var err error
	c.DatabaseURI = dbURL
	if v, ok := e.trimmed("DATABASE_URI"); ok {
		c.DatabaseURI = v
	}
	if c.DatabaseURI == "" {
		return errors.New("DATABASE_URI environment variable or a database URL argument is required")
	}
	if c.AutoDiscover, err = e.flexBool("DATABASE_AUTO_DISCOVER", false); err != nil {
		return err
	}
	if c.Allowed, err = e.names("DATABASE_ALLOWED_DATABASES"); err != nil {
		return err
	}
	if c.Excluded, err = e.names("DATABASE_EXCLUDED_DATABASES"); err != nil {
		return err
	}
	c.DefaultDatabase, _ = e.trimmed("DATABASE_DEFAULT_DATABASE")

	for _, l := range []struct {
		name string
		def  int
		dst  *int
		secs *time.Duration
	}{
		{"DATABASE_DISCOVERY_TTL_SECONDS", 60, nil, &c.DiscoveryTTL},
		{"DATABASE_MAX_POOLS", 4, &c.MaxPools, nil},
		{"DATABASE_POOL_MAX_SIZE", 2, &c.PoolMaxSize, nil},
		{"DATABASE_POOL_IDLE_SECONDS", 600, nil, &c.PoolIdle},
	} {
		n, err := e.atLeastOne(l.name, l.def)
		if err != nil {
			return err
		}
		if l.dst != nil {
			*l.dst = n
			continue
		}
		if *l.secs, err = seconds(l.name, n); err != nil {
			return err
		}
	}
	return nil
}

// parseBool accepts the spellings of the Python version, case-insensitively.
func parseBool(raw string) (value, ok bool) {
	switch strings.ToLower(raw) {
	case "true", "1", "yes":
		return true, true
	case "false", "0", "no":
		return false, true
	}
	return false, false
}

// seconds converts n to a Duration, refusing values that overflow it.
func seconds(name string, n int) (time.Duration, error) {
	if int64(n) > math.MaxInt64/int64(time.Second) {
		return 0, fmt.Errorf("%s is too large", name)
	}
	return time.Duration(n) * time.Second, nil
}

func (e env) flexBool(name string, def bool) (bool, error) {
	raw, ok := e.trimmed(name)
	if !ok {
		return def, nil
	}
	v, known := parseBool(raw)
	if !known {
		return false, fmt.Errorf("%s must be one of true/false, 1/0, yes/no", name)
	}
	return v, nil
}

func (e env) atLeastOne(name string, def int) (int, error) {
	raw, ok := e.trimmed(name)
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	if n < 1 {
		return 0, fmt.Errorf("%s must be >= 1", name)
	}
	return n, nil
}

// names reads a JSON array of strings or a comma separated list.
func (e env) names(name string) ([]string, error) {
	raw, ok := e.trimmed(name)
	if !ok {
		return nil, nil
	}
	if strings.HasPrefix(raw, "[") {
		var items []any
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			return nil, fmt.Errorf("%s is not a valid JSON array", name)
		}
		out := make([]string, len(items))
		for i, it := range items {
			s, isString := it.(string)
			if !isString {
				return nil, fmt.Errorf("%s must be a JSON array of strings", name)
			}
			out[i] = s
		}
		return out, nil
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

// Unlike the DATABASE_* settings above, the budget and pagination variables treat an empty value as invalid.

func (e env) strictBool(name, def string) (bool, error) {
	raw, ok := e(name)
	if !ok {
		raw = def
	}
	v, known := parseBool(raw)
	if !known {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return v, nil
}

// digits returns the value of an ASCII-decimal variable, or ok=false when it is not one.
// Values too large for an int come back as math-safe max so range checks reject them.
func (e env) digits(name string, def int) (n int, ok bool) {
	raw, set := e(name)
	if !set {
		return def, true
	}
	if raw == "" {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return int(^uint(0) >> 1), true
	}
	return n, true
}

func (e env) boundedInt(name string, def, maximum int) (int, error) {
	n, ok := e.digits(name, def)
	if !ok {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	if n < 1 || n > maximum {
		return 0, fmt.Errorf("%s must be between 1 and %d", name, maximum)
	}
	return n, nil
}

func (e env) positiveInt(name string, def int) (int, error) {
	n, ok := e.digits(name, def)
	if !ok || n < 1 || n == int(^uint(0)>>1) {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}

func parseQueryBudget(e env) (QueryBudget, error) {
	var q QueryBudget
	var err error
	if q.Enabled, err = e.strictBool("DATABASE_QUERY_GUARDRAILS_ENABLED", "false"); err != nil {
		return q, err
	}
	confirm, ok := e("DATABASE_CONFIRM_DESTRUCTIVE")
	if !ok {
		confirm = "when_supported"
	}
	if confirm = strings.ToLower(confirm); confirm != "when_supported" && confirm != "required" {
		return q, errors.New("DATABASE_CONFIRM_DESTRUCTIVE must be 'when_supported' or 'required'")
	}
	q.ConfirmDestructive = confirm

	var hardTimeout, defaultTimeout int
	for _, f := range []struct {
		name         string
		def, maximum int
		dst          *int
	}{
		{"DATABASE_QUERY_HARD_MAX_ROWS", 5000, 10_000_000, &q.HardMaxRows},
		{"DATABASE_QUERY_DEFAULT_MAX_ROWS", 200, 10_000_000, &q.DefaultMaxRows},
		{"DATABASE_QUERY_HARD_TIMEOUT_SECONDS", 60, 3600, &hardTimeout},
		{"DATABASE_QUERY_DEFAULT_TIMEOUT_SECONDS", 15, 3600, &defaultTimeout},
	} {
		if *f.dst, err = e.boundedInt(f.name, f.def, f.maximum); err != nil {
			return q, err
		}
	}
	if q.DefaultMaxRows > q.HardMaxRows {
		return q, errors.New("DATABASE_QUERY_DEFAULT_MAX_ROWS cannot exceed DATABASE_QUERY_HARD_MAX_ROWS")
	}
	if defaultTimeout > hardTimeout {
		return q, errors.New("DATABASE_QUERY_DEFAULT_TIMEOUT_SECONDS cannot exceed DATABASE_QUERY_HARD_TIMEOUT_SECONDS")
	}
	q.DefaultTimeout = time.Duration(defaultTimeout) * time.Second
	q.HardTimeout = time.Duration(hardTimeout) * time.Second
	if q.MaxResultBytes, err = e.boundedInt("DATABASE_QUERY_MAX_RESULT_BYTES", 2097152, 67_108_864); err != nil {
		return q, err
	}
	q.MaxConcurrency, err = e.boundedInt("DATABASE_QUERY_MAX_CONCURRENCY", 4, 256)
	return q, err
}

func parsePagination(e env) (Pagination, error) {
	var p Pagination
	var err error
	if p.Enabled, err = e.strictBool("DATABASE_PAGINATION_ENABLED", "true"); err != nil {
		return p, err
	}
	var ttl int
	for _, f := range []struct {
		name string
		def  int
		dst  *int
	}{
		{"DATABASE_PAGINATION_DEFAULT_PAGE_SIZE", 100, &p.DefaultPageSize},
		{"DATABASE_PAGINATION_MAX_PAGE_SIZE", 1000, &p.MaxPageSize},
		{"DATABASE_PAGINATION_CURSOR_TTL_SECONDS", 300, &ttl},
		{"DATABASE_PAGINATION_MAX_ACTIVE_CURSORS", 100, &p.MaxActiveCursors},
	} {
		if *f.dst, err = e.positiveInt(f.name, f.def); err != nil {
			return p, err
		}
	}
	if p.DefaultPageSize > p.MaxPageSize {
		return p, errors.New("DATABASE_PAGINATION_DEFAULT_PAGE_SIZE cannot exceed DATABASE_PAGINATION_MAX_PAGE_SIZE")
	}
	p.CursorTTL, err = seconds("DATABASE_PAGINATION_CURSOR_TTL_SECONDS", ttl)
	return p, err
}

// RemapLocalhost returns uri with the host "localhost" (any case) replaced by host, for postgres:// and
// postgresql:// URIs only; everything else in uri, and any other uri, is returned unchanged.
// It edits the text in place, like the old Docker entrypoint, so the password keeps its encoding.
func RemapLocalhost(uri, host string) string {
	scheme, rest, ok := strings.Cut(uri, "://")
	if !ok || !strings.EqualFold(scheme, "postgres") && !strings.EqualFold(scheme, "postgresql") {
		return uri
	}
	authority := rest
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority = rest[:end]
	}
	hostStart := strings.LastIndex(authority, "@") + 1
	name, _, _ := strings.Cut(authority[hostStart:], ":")
	if !strings.EqualFold(name, "localhost") {
		return uri
	}
	offset := len(scheme) + len("://") + hostStart
	return uri[:offset] + host + uri[offset+len(name):]
}
