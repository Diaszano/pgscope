// Package postgres is the PostgreSQL adapter: it reads the connection URI and
// talks to the server.
package postgres

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ParseURI turns DATABASE_URI, in URL or keyword/value form, into a pgx
// configuration. Any failure returns the same fixed message: pgx and libpq
// errors can quote the password.
func ParseURI(uri string) (*pgx.ConnConfig, error) {
	invalid := errors.New("DATABASE_URI is not a valid PostgreSQL connection URI")
	// libpq keywords that pgx has no concept of and would send to the server as
	// startup parameters, which the server rejects. They only tune the transport,
	// so dropping them keeps the same target and the same security.
	dropped := []string{
		"gssencmode", "gsslib", "gssdelegation",
		"keepalives", "keepalives_idle", "keepalives_interval", "keepalives_count", "tcp_user_timeout",
		"sslcompression", "load_balance_hosts", "fallback_application_name",
	}

	// libpq keywords that pgx does not implement and that, if ignored, would
	// weaken TLS or authentication or change the target host.
	refused := []string{
		"sslcrl", "sslcrldir", "requirepeer", "hostaddr", "requiressl",
		"ssl_min_protocol_version", "ssl_max_protocol_version",
		"oauth_issuer", "oauth_client_id", "oauth_client_secret", "oauth_scope",
	}

	// pgx would fall back to defaults for an empty string.
	if strings.TrimSpace(uri) == "" {
		return nil, invalid
	}
	cfg, err := pgx.ParseConfig(uri)
	if err != nil {
		return nil, invalid
	}
	for _, key := range refused {
		if _, ok := cfg.RuntimeParams[key]; ok {
			return nil, fmt.Errorf("connection option %s is not supported: ignoring it would weaken the connection", key)
		}
	}
	for _, key := range dropped {
		delete(cfg.RuntimeParams, key)
	}
	return cfg, nil
}

// DatabaseName returns the database named by the URI, or "" when it names none.
func DatabaseName(c *pgx.ConnConfig) string { return c.Database }
