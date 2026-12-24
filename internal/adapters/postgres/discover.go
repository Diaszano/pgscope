package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// closeTimeout keeps a dead server from holding Discover after the answer is in.
const closeTimeout = 2 * time.Second

const discoverySQL = `SELECT datname
FROM pg_catalog.pg_database
WHERE datallowconn
  AND NOT datistemplate
  AND has_database_privilege(oid, 'CONNECT')
ORDER BY datname`

// Discovery lists the databases the role can connect to.
type Discovery struct {
	cfg *pgx.ConnConfig
}

// NewDiscovery returns a Discovery that connects with a copy of c.
func NewDiscovery(c *pgx.ConnConfig) *Discovery { return &Discovery{cfg: c.Copy()} }

// Discover runs the catalog query on one temporary connection that it always
// closes. Errors are returned as they come: the caller decides what to expose.
func (d *Discovery) Discover(ctx context.Context) ([]string, error) {
	cfg := d.cfg.Copy()
	// An unnamed statement works behind poolers that do not keep prepared ones.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(ctx, closeTimeout)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	rows, err := conn.Query(ctx, discoverySQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
