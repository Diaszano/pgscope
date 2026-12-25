package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Diaszano/pgscope/internal/app"
)

const (
	acquireTimeout = 30 * time.Second
	connectTimeout = 10 * time.Second
	pingTimeout    = 5 * time.Second
	cleanupTimeout = time.Second

	// Only to get the defaults of pgxpool: newPool replaces the connection settings. It names every setting that
	// is checked, so that a bad PG* variable that the URI overrides does not matter.
	placeholder = "host=/ port=5432 user=x password=x connect_timeout=0 sslmode=disable sslcertmode=allow target_session_attrs=any " +
		"min_protocol_version=3.0 max_protocol_version=3.0 channel_binding=disable require_auth=none"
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
	cfg, err := pgxpool.ParseConfig(placeholder)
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
	// A server that goes silent must not hold a connection for longer than a caller waits for one.
	if t := cfg.ConnConfig.ConnectTimeout; t == 0 || t > connectTimeout {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	cfg.PingTimeout = pingTimeout
	cfg.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		registerJSON(conn.TypeMap())
		return nil
	}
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
	return &pool{conns: conns, database: database, logger: c.logger}, nil
}

// registerJSON keeps the digits of JSON numbers, which a float64 would lose or refuse.
func registerJSON(types *pgtype.Map) {
	unmarshal := func(data []byte, v any) error {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		return decoder.Decode(v)
	}
	for _, t := range []struct {
		name       string
		oid, array uint32
		codec      pgtype.Codec
	}{
		{"json", pgtype.JSONOID, pgtype.JSONArrayOID, &pgtype.JSONCodec{Marshal: json.Marshal, Unmarshal: unmarshal}},
		{"jsonb", pgtype.JSONBOID, pgtype.JSONBArrayOID, &pgtype.JSONBCodec{Marshal: json.Marshal, Unmarshal: unmarshal}},
	} {
		element := &pgtype.Type{Name: t.name, OID: t.oid, Codec: t.codec}
		types.RegisterType(element)
		types.RegisterType(&pgtype.Type{Name: "_" + t.name, OID: t.array, Codec: &pgtype.ArrayCodec{ElementType: element}})
	}
}

type pool struct {
	conns    *pgxpool.Pool
	database string
	logger   *slog.Logger
	inUse    atomic.Int32  // connections lent to sessions; pgxpool also counts the ones it checks or closes
	lent     atomic.Uint64 // connections lent in total
}

// Close waits for the connections in use.
func (p *pool) Close() { p.conns.Close() }

// WithSession implements app.Pool. The time limit starts when the connection is ready.
func (p *pool) WithSession(ctx context.Context, o app.SessionOptions, fn func(context.Context, app.Session) error) error {
	conn, release, err := p.lend(ctx)
	if err != nil {
		return err
	}
	defer release()

	begin := "BEGIN; SET LOCAL standard_conforming_strings = on"
	if o.ReadOnly {
		begin = "BEGIN READ ONLY; SET LOCAL standard_conforming_strings = on; SET LOCAL search_path = pg_catalog, public, pg_temp"
	}
	// Select reads values from their text, whose format these settings of the role would change.
	begin += "; SET LOCAL DateStyle = ISO; SET LOCAL bytea_output = hex; SET LOCAL extra_float_digits = 1"
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, o.Timeout, app.ErrQueryTimeout())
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

// lend acquires a connection and counts it as lent until release, which drops a connection that is closed or
// still in a transaction.
func (p *pool) lend(ctx context.Context) (*pgxpool.Conn, func(), error) {
	conn, err := p.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	p.inUse.Add(1)
	p.lent.Add(1)
	return conn, func() {
		conn.Release()
		p.inUse.Add(-1)
	}, nil
}

func (p *pool) acquire(ctx context.Context) (*pgxpool.Conn, error) {
	wait, cancel := context.WithTimeout(ctx, acquireTimeout)
	defer cancel()
	// Read now: when the wait ends, a pool saturated by sessions may have none in use for an instant.
	lentBefore, full := p.lent.Load(), p.inUse.Load() >= p.conns.Config().MaxConns
	conn, err := p.conns.Acquire(wait)
	switch {
	case err == nil:
		return conn, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case wait.Err() != nil && (full || p.lent.Load() != lentBefore): // a silent server lends nothing
		return nil, app.ErrPoolCapacity()
	}
	logFailure(p.logger, err, "operation", "acquire", "database", p.database)
	return nil, app.ErrDatabaseUnavailable()
}

type session struct{ conn *pgxpool.Conn }

// Savepoint implements app.Session. When the rollback to the savepoint fails, its error wins: the transaction
// cannot go on.
func (s session) Savepoint(ctx context.Context, fn func() error) error {
	if _, err := s.conn.Exec(ctx, "SAVEPOINT pgscope"); err != nil {
		return publicError(ctx, err)
	}
	if err := fn(); err != nil {
		if _, failed := s.conn.Exec(ctx, "ROLLBACK TO SAVEPOINT pgscope"); failed != nil {
			return publicError(ctx, failed)
		}
		return err
	}
	if _, err := s.conn.Exec(ctx, "RELEASE SAVEPOINT pgscope"); err != nil {
		return publicError(ctx, err)
	}
	return nil
}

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
		if err != nil && ctx.Err() == nil && !s.conn.Conn().IsClosed() {
			return app.Result{}, errUnreadable
		}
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
