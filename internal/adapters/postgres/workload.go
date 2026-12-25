package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Diaszano/pgscope/internal/app"
)

// Workload reads pg_stat_statements. It implements app.WorkloadReader.
type Workload struct{}

const (
	extensionSchemaSQL = `SELECT n.nspname::text
FROM pg_catalog.pg_extension AS e
JOIN pg_catalog.pg_namespace AS n ON n.oid = e.extnamespace
WHERE e.extname = $1::text`

	// Without the preload, the view fails with SQLSTATE 55000, which reads as an outage. Only the preloaded
	// library defines its settings, and pg_settings does not show the placeholder that a SET of the name leaves.
	preloadedSQL = `SELECT 1 FROM pg_catalog.pg_settings WHERE name = 'pg_stat_statements.max'`

	currentDatabase = `
WHERE dbid = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())`

	// The fractions are numeric, which would be written as text. %s is the quoted schema of the extension.
	resourcesSQL = `WITH resource_fractions AS (
    SELECT query, calls, rows, total_exec_time, mean_exec_time, stddev_exec_time,
           shared_blks_hit, shared_blks_read, shared_blks_dirtied, wal_bytes,
           (total_exec_time / NULLIF(SUM(total_exec_time) OVER (), 0))::float8 AS total_exec_time_frac,
           ((shared_blks_hit + shared_blks_read) / NULLIF(SUM(shared_blks_hit + shared_blks_read) OVER (), 0))::float8
               AS shared_blks_accessed_frac,
           (shared_blks_read / NULLIF(SUM(shared_blks_read) OVER (), 0))::float8 AS shared_blks_read_frac,
           (shared_blks_dirtied / NULLIF(SUM(shared_blks_dirtied) OVER (), 0))::float8 AS shared_blks_dirtied_frac,
           (wal_bytes / NULLIF(SUM(wal_bytes) OVER (), 0))::float8 AS total_wal_bytes_frac
    FROM %s.pg_stat_statements` + currentDatabase + `
)
SELECT query, calls, rows, total_exec_time, mean_exec_time, stddev_exec_time, total_exec_time_frac,
       shared_blks_accessed_frac, shared_blks_read_frac, shared_blks_dirtied_frac, total_wal_bytes_frac,
       shared_blks_hit, shared_blks_read, shared_blks_dirtied, wal_bytes
FROM resource_fractions
WHERE total_exec_time_frac > 0.05 OR shared_blks_accessed_frac > 0.05 OR shared_blks_read_frac > 0.05
   OR shared_blks_dirtied_frac > 0.05 OR total_wal_bytes_frac > 0.05
ORDER BY total_exec_time DESC`

	byTimeSQL = `SELECT query, calls, total_exec_time, mean_exec_time, rows
FROM %s.pg_stat_statements` + currentDatabase + `
ORDER BY %s DESC
LIMIT $1`
)

// extensionSchema returns the quoted schema of an installed extension, or EXTENSION_NOT_INSTALLED.
func extensionSchema(ctx context.Context, s app.Session, name string) (string, error) {
	res, err := s.Query(ctx, extensionSchemaSQL, name)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", app.ErrExtensionNotInstalled(name)
	}
	schema, err := text(res.Rows[0][0])
	return pgx.Identifier{schema}.Sanitize(), err
}

// statementsSchema returns the quoted schema of pg_stat_statements, or EXTENSION_NOT_INSTALLED when it is missing
// or its library is not preloaded.
func statementsSchema(ctx context.Context, s app.Session) (string, error) {
	schema, err := extensionSchema(ctx, s, "pg_stat_statements")
	if err != nil {
		return "", err
	}
	loaded, err := s.Query(ctx, preloadedSQL)
	if err != nil {
		return "", err
	}
	if len(loaded.Rows) == 0 {
		return "", app.ErrExtensionNotInstalled("pg_stat_statements")
	}
	return schema, nil
}

func (Workload) TopQueries(ctx context.Context, s app.Session, sortBy string, limit int, b app.Bounds) (app.Page, error) {
	schema, err := statementsSchema(ctx, s)
	if err != nil {
		return app.Page{}, err
	}
	if sortBy == "resources" {
		return s.Select(ctx, fmt.Sprintf(resourcesSQL, schema), nil, b)
	}
	column := "mean_exec_time"
	if sortBy == "total_time" {
		column = "total_exec_time"
	}
	return s.Select(ctx, fmt.Sprintf(byTimeSQL, schema, column), []any{limit}, b)
}
