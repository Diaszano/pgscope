package postgres

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const (
	acquireTimeout = 30 * time.Second
	cleanupTimeout = time.Second
)

// PoolOptions configures the pool of each database.
type PoolOptions struct {
	MaxConns int32
	Idle     time.Duration
}

// Connector opens pools with the connection settings of the URI.
type Connector struct {
	cfg    *pgx.ConnConfig
	opts   PoolOptions
	logger *slog.Logger
}

// NewConnector returns a Connector that connects with a copy of c.
func NewConnector(c *pgx.ConnConfig, o PoolOptions, logger *slog.Logger) *Connector {
	return &Connector{cfg: c.Copy(), opts: o, logger: logger}
}

// Open returns the pool of the database (empty means the one in the URI) once it has a working connection.
func (c *Connector) Open(ctx context.Context, database string) (app.Pool, error) {
	p, err := c.newPool(ctx, database)
	if err == nil {
		if err = p.conns.Ping(ctx); err == nil {
			return p, nil
		}
		p.Close()
	}
	if !errors.Is(ctx.Err(), context.Canceled) { // giving up is not a failure of the database
		logFailure(c.logger, err, "operation", "open_pool", "database", database)
	}
	return nil, connectError(ctx)
}

func (c *Connector) newPool(ctx context.Context, database string) (*pool, error) {
	cfg, err := pgxpool.ParseConfig("")
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig = c.cfg.Copy()
	if database != "" {
		cfg.ConnConfig.Database = database
	}
	// No prepared statements: DISCARD ALL would drop them behind the back of pgx.
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	// The parser reads strings this way. DISCARD ALL restores the value given here, not the one of the role.
	cfg.ConnConfig.RuntimeParams["standard_conforming_strings"] = "on"
	cfg.MaxConns, cfg.MinConns, cfg.MaxConnIdleTime = c.opts.MaxConns, 0, c.opts.Idle
	cfg.AfterRelease = func(conn *pgx.Conn) bool {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		_, err := conn.Exec(ctx, "DISCARD ALL")
		return err == nil
	}
	conns, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &pool{conns: conns}, nil
}

type pool struct{ conns *pgxpool.Pool }

// Close waits for the connections in use.
func (p *pool) Close() { p.conns.Close() }

// WithSession implements app.Pool. The time limit starts when the connection is ready.
func (p *pool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	conn, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release() // which drops a connection that is closed or still in a transaction

	begin := "BEGIN; SET LOCAL standard_conforming_strings = on"
	if o.ReadOnly {
		begin = "BEGIN READ ONLY; SET LOCAL standard_conforming_strings = on; SET LOCAL search_path = pg_catalog, public, pg_temp"
	}
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, o.Timeout, errQueryTimeout())
		defer cancel()
		begin += fmt.Sprintf("; SET LOCAL statement_timeout = %d", max(1, o.Timeout.Milliseconds())) // 0 would mean no limit
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		_, _ = conn.Exec(ctx, "ROLLBACK")
	}()
	if _, err := conn.Exec(ctx, begin); err != nil {
		return publicError(ctx, err)
	}
	return fn(ctx, session{conn})
}

func (p *pool) acquire(ctx context.Context) (*pgxpool.Conn, error) {
	wait, cancel := context.WithTimeout(ctx, acquireTimeout)
	defer cancel()
	conn, err := p.conns.Acquire(wait)
	switch {
	case err == nil:
		return conn, nil
	case ctx.Err() == nil && wait.Err() != nil:
		return nil, fault.New("POOL_CAPACITY_EXCEEDED", "The database connection pool is at capacity.", true)
	}
	return nil, connectError(ctx)
}

type session struct{ conn *pgxpool.Conn }

// Query never uses Exec, which would accept several statements in one text.
func (s session) Query(ctx context.Context, sql string, args ...any) (app.Result, error) {
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return app.Result{}, publicError(ctx, err)
	}
	defer rows.Close()
	var result app.Result
	for _, field := range rows.FieldDescriptions() {
		result.Columns = append(result.Columns, field.Name)
	}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return app.Result{}, publicError(ctx, err)
		}
		result.Rows = append(result.Rows, values)
	}
	if err := rows.Err(); err != nil {
		return app.Result{}, publicError(ctx, err)
	}
	return result, nil
}
