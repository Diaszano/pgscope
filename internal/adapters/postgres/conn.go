// Package postgres is the PostgreSQL adapter: it reads the connection URI and
// talks to the server.
package postgres

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// libpqOption is a libpq connection keyword that pgx does not implement and
// would otherwise send to the server as a startup parameter, together with the
// environment variable libpq reads for it (pgx ignores those silently).
// Values in accept are harmless and dropped; with dropAny every value is
// dropped; any other value is refused.
type libpqOption struct {
	key, env string
	dropAny  bool
	accept   []string
}

// options is the single source for keywords and variables, so they cannot drift.
func options() []libpqOption {
	return []libpqOption{
		// Transport tuning: dropping keeps the same target and security.
		{key: "keepalives", dropAny: true},
		{key: "keepalives_idle", dropAny: true},
		{key: "keepalives_interval", dropAny: true},
		{key: "keepalives_count", dropAny: true},
		{key: "tcp_user_timeout", dropAny: true},
		{key: "sslcompression", dropAny: true},
		{key: "load_balance_hosts", dropAny: true},
		{key: "fallback_application_name", dropAny: true},
		{key: "gsslib", dropAny: true},
		{key: "gssdelegation", dropAny: true},
		// pgx never uses GSS encryption, so only the values that do not demand it are harmless.
		{key: "gssencmode", env: "PGGSSENCMODE", accept: []string{"disable", "prefer"}},
		// TLSv1.2 is both libpq's default and Go's.
		{key: "ssl_min_protocol_version", env: "PGSSLMINPROTOCOLVERSION", accept: []string{"TLSv1.2"}},
		// Ignoring any of these would weaken TLS or authentication, or change the target.
		{key: "ssl_max_protocol_version", env: "PGSSLMAXPROTOCOLVERSION"},
		{key: "sslcrl", env: "PGSSLCRL"},
		{key: "sslcrldir", env: "PGSSLCRLDIR"},
		{key: "sslkeylogfile"},
		{key: "requirepeer", env: "PGREQUIREPEER"},
		{key: "hostaddr", env: "PGHOSTADDR"},
		{key: "requiressl", env: "PGREQUIRESSL"},
		{key: "scram_client_key"},
		{key: "scram_server_key"},
		{key: "oauth_issuer"},
		{key: "oauth_client_id"},
		{key: "oauth_client_secret"},
		{key: "oauth_scope"},
	}
}

func (o libpqOption) accepts(value string) bool {
	if o.dropAny {
		return true
	}
	for _, a := range o.accept {
		if value == a {
			return true
		}
	}
	return false
}

func unsupported(name string) error {
	return fmt.Errorf("connection option %s is not supported", name)
}

// settingName is the shape of a PostgreSQL server setting name. Anything else
// in RuntimeParams means pgx read something that is not a keyword/value pair
// (for example a malformed URI) as a parameter name.
var settingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*(\.[A-Za-z_][A-Za-z0-9_$]*)*$`)

// passwordKeyword matches the password of a keyword/value connection string.
var passwordKeyword = regexp.MustCompile(`password\s*=`)

// credentialsMisplaced spots a URI whose userinfo pgx split in the wrong
// place (an unescaped @ or / in the password, a doubled or mangled scheme, the
// whole URI used as a value), which would send the password to a host, user,
// database or setting. A literal @ must be written %40.
func credentialsMisplaced(uri string, cfg *pgx.ConnConfig) bool {
	hosts := []string{cfg.Host}
	for _, f := range cfg.Fallbacks {
		hosts = append(hosts, f.Host)
	}
	for _, h := range hosts {
		if strings.Contains(h, "://") || strings.Contains(h, "@") {
			return true
		}
	}
	if strings.Contains(cfg.User, "://") || strings.Contains(cfg.Database, "://") || passwordKeyword.MatchString(cfg.Database) {
		return true
	}
	for _, v := range cfg.RuntimeParams {
		if strings.Contains(v, "://") && strings.Contains(v, "@") {
			return true
		}
	}
	for _, scheme := range []string{"postgres://", "postgresql://"} {
		if rest, ok := strings.CutPrefix(uri, scheme); ok {
			rest, _, _ = strings.Cut(rest, "?")
			if _, path, found := strings.Cut(rest, "/"); found && strings.Contains(path, "@") {
				return true
			}
		}
	}
	return false
}

// ParseURI turns DATABASE_URI, in URL or keyword/value form, into a pgx
// configuration. Any failure to parse returns the same fixed message: pgx and
// libpq errors can quote the password.
func ParseURI(uri string) (*pgx.ConnConfig, error) {
	invalid := errors.New("DATABASE_URI is not a valid PostgreSQL connection URI")
	// pgx would fall back to defaults for an empty string.
	if strings.TrimSpace(uri) == "" {
		return nil, invalid
	}
	cfg, err := pgx.ParseConfig(uri)
	if err != nil {
		return nil, invalid
	}
	for key := range cfg.RuntimeParams {
		if !settingName.MatchString(key) {
			return nil, invalid
		}
	}
	if credentialsMisplaced(uri, cfg) {
		return nil, invalid
	}
	for _, o := range options() {
		if value, ok := cfg.RuntimeParams[o.key]; ok {
			if !o.accepts(value) {
				return nil, unsupported(o.key)
			}
			delete(cfg.RuntimeParams, o.key)
		}
		if value := os.Getenv(o.env); o.env != "" && value != "" && !o.accepts(value) {
			return nil, unsupported(o.env)
		}
	}
	// Go strings are UTF-8: any other client encoding would damage non-ASCII names.
	cfg.RuntimeParams["client_encoding"] = "UTF8"
	return cfg, nil
}

// DatabaseName returns the database the connection names, from the URI or
// PGDATABASE, or "" when neither names one.
func DatabaseName(c *pgx.ConnConfig) string { return c.Database }
