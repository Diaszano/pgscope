package postgres

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/fault"
)

const driverText = "password=s3cret"

func withDriverText(err error) error { return fmt.Errorf("%s: %w", driverText, err) }

func serverError(code string) error {
	return withDriverText(&pgconn.PgError{Code: code, Message: driverText, Detail: driverText})
}

func TestPublicError(t *testing.T) {
	timeout := fault.Error{Code: "QUERY_TIMEOUT", Message: "The query exceeded its time limit.", Retryable: true}
	unavailable := fault.Error{Code: "DATABASE_UNAVAILABLE", Message: "The database is temporarily unavailable.", Retryable: true}
	rejected := func(state string) fault.Error {
		return fault.Error{Code: "SQL_ERROR", Message: "The database rejected the statement (SQLSTATE " + state + ").", Retryable: false}
	}
	cases := map[string]struct {
		err  error
		want fault.Error
	}{
		"statement timeout":     {serverError("57014"), timeout},
		"network":               {withDriverText(&net.OpError{Op: "read", Err: syscall.ECONNRESET}), unavailable},
		"unknown driver error":  {errors.New(driverText), unavailable},
		"connection":            {serverError("08006"), unavailable},
		"authorization":         {serverError("28P01"), unavailable},
		"serialization":         {serverError("40001"), unavailable},
		"too many connections":  {serverError("53300"), unavailable},
		"lock not available":    {serverError("55P03"), unavailable},
		"shutdown":              {serverError("57P01"), unavailable},
		"input/output":          {serverError("58030"), unavailable},
		"protocol violation":    {serverError("08P01"), rejected("08P01")},
		"undefined table":       {serverError("42P01"), rejected("42P01")},
		"read only":             {serverError("25006"), rejected("25006")},
		"external routine":      {serverError("38000"), rejected("38000")},
		"error in a routine":    {serverError("39000"), rejected("39000")},
		"error in a function":   {serverError("2F003"), rejected("2F003")},
		"foreign data wrapper":  {serverError("HV000"), rejected("HV000")},
		"raised by a procedure": {serverError("P0001"), rejected("P0001")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, ok := publicError(t.Context(), c.err).(*fault.Error) //nolint:errorlint // it must not wrap the driver error
			if !ok || *got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestPublicErrorOfAnEndedContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	for _, ctx := range []context.Context{cancelled, expired} {
		// The server may answer 57014 to the cancellation: the caller still gets its own error.
		if got := publicError(ctx, serverError("57014")); got != ctx.Err() { //nolint:errorlint // must be unchanged
			t.Errorf("got %v, want %v", got, ctx.Err())
		}
	}
	session, cancel := context.WithTimeoutCause(t.Context(), 0, app.ErrQueryTimeout())
	defer cancel()
	if got, ok := publicError(session, errors.New(driverText)).(*fault.Error); !ok || got.Code != "QUERY_TIMEOUT" { //nolint:errorlint // it must not wrap the driver error
		t.Errorf("the deadline of the session gave %v", got)
	}
}

func TestLogFailure(t *testing.T) {
	cases := map[string]struct {
		err           error
		reason, state string
	}{
		"deadline":          {err: withDriverText(context.DeadlineExceeded), reason: "timeout"},
		"network timeout":   {err: withDriverText(&net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded}), reason: "timeout"},
		"dns":               {err: withDriverText(&net.DNSError{Err: driverText, Name: "h", IsNotFound: true}), reason: "dns"},
		"refused":           {err: withDriverText(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}), reason: "refused"},
		"tls certificate":   {err: withDriverText(fmt.Errorf("tls: failed to verify certificate: %w", x509.UnknownAuthorityError{})), reason: "tls"},
		"tls refused":       {err: withDriverText(errors.New("tls error: server refused TLS connection")), reason: "tls"},
		"wrong password":    {err: serverError("28P01"), reason: "auth", state: "28P01"},
		"after a fallback":  {err: errors.Join(withDriverText(errors.New("tls error: server refused TLS connection")), serverError("28P01")), reason: "auth", state: "28P01"},
		"unknown database":  {err: serverError("3D000"), reason: "server", state: "3D000"},
		"network":           {err: withDriverText(&net.OpError{Op: "read", Err: syscall.ECONNRESET}), reason: "network"},
		"closed connection": {err: withDriverText(io.ErrUnexpectedEOF), reason: "network"},
		"other":             {err: errors.New(driverText), reason: "other"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			logFailure(slog.New(slog.NewTextHandler(&out, nil)), c.err, "operation", "open_pool", "database", "app")
			line := out.String()
			for _, want := range []string{"level=WARN", "operation=open_pool", "database=app", "reason=" + c.reason + " ", "sqlstate=" + c.state} {
				if !strings.Contains(line, want) {
					t.Errorf("no %q in %q", want, line)
				}
			}
			if strings.Contains(line, "s3cret") {
				t.Errorf("leak in %q", line)
			}
		})
	}
}

// silentServer is a DialFunc that never answers.
func silentServer(ctx context.Context, _, _ string) (net.Conn, error) {
	<-ctx.Done()
	return nil, withDriverText(ctx.Err())
}

// answeringServer is a DialFunc for a server that knows only transactions.
func answeringServer(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close() //nolint:errcheck // test cleanup
		backend := pgproto3.NewBackend(server, server)
		if _, err := backend.ReceiveStartupMessage(); err != nil {
			return
		}
		backend.Send(&pgproto3.AuthenticationOk{})
		status := byte('I')
		for {
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: status})
			if backend.Flush() != nil {
				return
			}
			message, err := backend.Receive()
			query, ok := message.(*pgproto3.Query)
			if err != nil || !ok {
				return
			}
			status = 'I'
			if strings.HasPrefix(query.String, "BEGIN") {
				status = 'T'
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("OK")})
		}
	}()
	return client, nil
}

// testPool runs f with a pool of one connection, in a bubble that fails if a goroutine is left over.
func testPool(t *testing.T, dial pgconn.DialFunc, f func(t *testing.T, p *pool, log *strings.Builder)) {
	t.Helper()
	cfg, err := ParseURI("host=/nowhere user=u password=s3cret dbname=app")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DialFunc = dial
	synctest.Test(t, func(t *testing.T) {
		var log strings.Builder
		p, err := NewConnector(cfg, PoolOptions{MaxConns: 1, Idle: time.Minute}, slog.New(slog.NewTextHandler(&log, nil))).newPool(t.Context(), "app")
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		f(t, p, &log)
	})
}

func wantFault(t *testing.T, err error, want *fault.Error) {
	t.Helper()
	if got, ok := err.(*fault.Error); !ok || *got != *want { //nolint:errorlint // it must not wrap the driver error
		t.Errorf("got %v, want %v", err, want)
	}
}

func unexpectedSession(t *testing.T) func(context.Context, app.Session) error {
	return func(context.Context, app.Session) error {
		t.Error("the session ran without a connection")
		return nil
	}
}

func TestSilentServerIsUnavailable(t *testing.T) {
	testPool(t, silentServer, func(t *testing.T, p *pool, log *strings.Builder) {
		start := time.Now()
		wantFault(t, p.WithSession(t.Context(), app.SessionOptions{}, unexpectedSession(t)), app.ErrDatabaseUnavailable())
		if d := time.Since(start); d != 10*time.Second {
			t.Errorf("took %v", d)
		}
		for _, want := range []string{"level=WARN", "operation=acquire", "database=app", "reason=timeout", `sqlstate=""`} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("no %q in %q", want, log)
			}
		}
		if strings.Contains(log.String(), "s3cret") {
			t.Errorf("leak in %q", log)
		}
	})
}

// Some callers only wait for the attempts of the others, and no connection is ever in use.
func TestSilentServerIsUnavailableForTheCallersInLine(t *testing.T) {
	testPool(t, silentServer, func(t *testing.T, p *pool, _ *strings.Builder) {
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				wantFault(t, p.WithSession(t.Context(), app.SessionOptions{}, unexpectedSession(t)), app.ErrDatabaseUnavailable())
			})
		}
		wg.Wait()
	})
}

func TestCallerThatGivesUpIsNotLogged(t *testing.T) {
	testPool(t, silentServer, func(t *testing.T, p *pool, log *strings.Builder) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := p.WithSession(ctx, app.SessionOptions{}, unexpectedSession(t)); err != context.DeadlineExceeded { //nolint:errorlint // must be unchanged
			t.Errorf("got %v, want the error of the caller's context", err)
		}
		if log.Len() > 0 {
			t.Errorf("log = %q", log)
		}
	})
}

func TestWaitForAConnectionInUseHasALimit(t *testing.T) {
	testPool(t, answeringServer, func(t *testing.T, p *pool, log *strings.Builder) {
		err := p.WithSession(t.Context(), app.SessionOptions{}, func(ctx context.Context, _ app.Session) error {
			start := time.Now()
			err := p.WithSession(ctx, app.SessionOptions{Timeout: time.Second}, unexpectedSession(t))
			wantFault(t, err, fault.New("POOL_CAPACITY_EXCEEDED", "The database connection pool is at capacity.", true))
			if d := time.Since(start); d != 30*time.Second {
				t.Errorf("took %v", d)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
		if log.Len() > 0 {
			t.Errorf("log = %q", log)
		}
		ran := false
		if err := p.WithSession(t.Context(), app.SessionOptions{}, func(context.Context, app.Session) error { ran = true; return nil }); err != nil || !ran {
			t.Errorf("the connection did not come back: %v", err)
		}
	})
}

func TestPoolDoesNotDependOnTheEnvironment(t *testing.T) {
	cfg, err := ParseURI("postgresql://u:s3cret@h:5432/app?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"PGPORT", "PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLCERTMODE", "PGSSLNEGOTIATION", "PGSSLROOTCERT", "PGSSLCERT",
		"PGTARGETSESSIONATTRS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION", "PGCHANNELBINDING", "PGREQUIREAUTH",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "bad")
			p, err := NewConnector(cfg, PoolOptions{MaxConns: 1, Idle: time.Minute}, slog.New(slog.DiscardHandler)).newPool(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			p.Close()
		})
	}
}

func TestOpenGivesUpWithItsContext(t *testing.T) {
	cfg, err := pgx.ParseConfig("host=/nowhere user=u password=s3cret dbname=app")
	if err != nil {
		t.Fatal(err)
	}
	cfg.DialFunc = silentServer
	synctest.Test(t, func(t *testing.T) { // which also fails if a goroutine of the pool is left over
		var out strings.Builder
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		pool, err := NewConnector(cfg, PoolOptions{MaxConns: 1, Idle: time.Minute}, slog.New(slog.NewTextHandler(&out, nil))).Open(ctx, "")
		if pool != nil || err != context.DeadlineExceeded { //nolint:errorlint // must be unchanged
			t.Errorf("got %v, %v", pool, err)
		}
		if line := out.String(); !strings.Contains(line, "reason=timeout") || strings.Contains(line, "s3cret") {
			t.Errorf("log = %q", line)
		}
	})
}
