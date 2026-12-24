//go:build integration

package integration

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/app"
	"github.com/Diaszano/pgscope/internal/domain/access"
)

func openPool(t *testing.T, s *testServer, dbname string) app.Pool {
	t.Helper()
	pool, err := newConnector(t, s.mcpURI(dbname, "sslmode=disable"), 1, slog.New(slog.DiscardHandler)).Open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// run executes each statement in the same session and returns the result of the last one.
func run(ctx context.Context, p app.Pool, o app.SessionOptions, statements ...string) (result app.Result, err error) {
	err = p.WithSession(ctx, o, func(ctx context.Context, s app.Session) error {
		for _, sql := range statements {
			if result, err = s.Query(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	})
	return result, err
}

func wantValue(t *testing.T, p app.Pool, o app.SessionOptions, sql string, want any) {
	t.Helper()
	got, err := run(t.Context(), p, o, sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if len(got.Rows) != 1 || len(got.Rows[0]) != 1 || got.Rows[0][0] != want {
		t.Errorf("%s = %v, want %v", sql, got.Rows, want)
	}
}

func TestReadOnlySessionCannotWrite(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, "CREATE TABLE public.marker (id integer); GRANT SELECT, INSERT ON public.marker TO "+mcpRole))
	const insert, count = "INSERT INTO public.marker VALUES (2)", "SELECT count(*) FROM public.marker"
	_, err := run(t.Context(), pool, app.SessionOptions{ReadOnly: true}, insert)
	wantCode(t, err, "SQL_ERROR")
	if err == nil || !strings.Contains(err.Error(), "SQLSTATE 25006") {
		t.Errorf("got %v", err)
	}
	wantValue(t, pool, app.SessionOptions{ReadOnly: true}, count, int64(0))

	// The role itself may write, and without ReadOnly only the rollback undoes it.
	got, err := run(t.Context(), pool, app.SessionOptions{}, insert, count)
	if err != nil || got.Rows[0][0] != int64(1) {
		t.Errorf("got %v, %v", got, err)
	}
	wantValue(t, pool, app.SessionOptions{}, count, int64(0))
}

func TestSessionSettings(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	execute(t, adminConn(t, s, "postgres"), "ALTER ROLE "+mcpRole+" IN DATABASE "+dbname+" SET standard_conforming_strings = off")
	pool := openPool(t, s, dbname)
	read := app.SessionOptions{ReadOnly: true, Timeout: 1500 * time.Millisecond}
	for _, o := range []app.SessionOptions{{}, read} {
		wantValue(t, pool, o, "SHOW standard_conforming_strings", "on")
	}
	wantValue(t, pool, read, "SHOW search_path", "pg_catalog, public, pg_temp")
	wantValue(t, pool, read, "SHOW statement_timeout", "1500ms")
	wantValue(t, pool, app.SessionOptions{}, "SHOW search_path", `"$user", public`)
	wantValue(t, pool, app.SessionOptions{}, "SHOW statement_timeout", "0")
}

func TestConnectionIsCleanedBetweenSessions(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	const pid = "SELECT pg_backend_pid()"
	before, err := run(t.Context(), pool, app.SessionOptions{}, pid)
	if err != nil {
		t.Fatal(err)
	}
	// COMMIT ends the transaction of the session, so the rollback no longer undoes what comes after it.
	if _, err := run(t.Context(), pool, app.SessionOptions{},
		"COMMIT", "SET search_path = pg_catalog", "SET standard_conforming_strings = off", "SELECT pg_advisory_lock(1)"); err != nil {
		t.Fatal(err)
	}
	wantValue(t, pool, app.SessionOptions{}, pid, before.Rows[0][0])
	wantValue(t, pool, app.SessionOptions{}, "SHOW search_path", `"$user", public`)
	wantValue(t, pool, app.SessionOptions{}, "SHOW standard_conforming_strings", "on")
	wantValue(t, pool, app.SessionOptions{}, "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()", int64(0))
}

func TestSessionReturnsItsConnectionAfterAPanic(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Errorf("recovered %v", r)
			}
		}()
		_ = pool.WithSession(t.Context(), app.SessionOptions{}, func(context.Context, app.Session) error { panic("boom") })
	}()
	wantValue(t, pool, app.SessionOptions{Timeout: 5 * time.Second}, "SELECT 1", int32(1))
}

// waitNoSleepingQuery waits for the server to notice that nobody wants the answer of pg_sleep.
func waitNoSleepingQuery(t *testing.T, s *testServer, dbname string) {
	t.Helper()
	admin := adminConn(t, s, "postgres")
	deadline := time.Now().Add(2 * time.Second)
	for {
		var n int
		if err := admin.QueryRow(t.Context(),
			"SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND wait_event = 'PgSleep'", dbname).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the query still runs on the server")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCancelledQueryStopsOnTheServer(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	pool := openPool(t, s, dbname)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var cancelled time.Time
	time.AfterFunc(300*time.Millisecond, func() { cancelled = time.Now(); cancel() })
	_, err := run(ctx, pool, app.SessionOptions{ReadOnly: true, Timeout: 30 * time.Second}, "SELECT pg_sleep(30)")
	if err != context.Canceled { //nolint:errorlint // must be unchanged
		t.Fatalf("got %v", err)
	}
	if d := time.Since(cancelled); d > 2*time.Second {
		t.Errorf("returned %v after the cancellation", d)
	}
	waitNoSleepingQuery(t, s, dbname)
	wantValue(t, pool, app.SessionOptions{Timeout: 5 * time.Second}, "SELECT 1", int32(1))
}

func TestSessionTimeout(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	pool := openPool(t, s, dbname)
	for _, statements := range [][]string{
		{"SELECT pg_sleep(30)"},
		{"SELECT pg_sleep(0.15)", "SELECT pg_sleep(0.15)"}, // the limit is for the session, not for each statement
	} {
		start := time.Now()
		_, err := run(t.Context(), pool, app.SessionOptions{Timeout: 200 * time.Millisecond}, statements...)
		wantCode(t, err, "QUERY_TIMEOUT")
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("took %v", d)
		}
	}
	waitNoSleepingQuery(t, s, dbname)
	wantValue(t, pool, app.SessionOptions{}, "SELECT 1", int32(1))
}

func TestSessionRefusesTwoStatementsInOneText(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, ""))
	_, err := run(t.Context(), pool, app.SessionOptions{}, "SELECT 1; SELECT 2")
	wantCode(t, err, "SQL_ERROR")
}

func TestOpenReportsTheReasonOnlyInTheLog(t *testing.T) {
	s := startPostgres(t)
	for name, c := range map[string]struct{ uri, reason string }{
		"password": {s.uri(mcpRole, "s3cret", "app_testing", "sslmode=disable"), "reason=auth sqlstate=28P01"},
		"database": {s.mcpURI("missing", "sslmode=disable"), "reason=server sqlstate=3D000"},
		"tls":      {s.mcpURI("app_testing", "sslmode=require"), `reason=tls sqlstate=""`},
		"port":     {"postgresql://u:s3cret@127.0.0.1:1/app_testing?sslmode=disable", `reason=refused sqlstate=""`},
		"host":     {"postgresql://u:s3cret@pgscope.invalid/app_testing?sslmode=disable", `reason=dns sqlstate=""`},
	} {
		t.Run(name, func(t *testing.T) {
			var log strings.Builder
			pool, err := newConnector(t, c.uri, 1, slog.New(slog.NewTextHandler(&log, nil))).Open(t.Context(), "")
			if pool != nil {
				t.Fatal("a pool was returned")
			}
			wantCode(t, err, "DATABASE_UNAVAILABLE")
			line := log.String()
			if !strings.Contains(line, c.reason) || !strings.Contains(line, "database=") || strings.Count(line, "\n") != 1 {
				t.Errorf("log = %q, want %s", line, c.reason)
			}
			for _, secret := range []string{"s3cret", s.mcpPassword, "postgresql://"} {
				if strings.Contains(line+err.Error(), secret) {
					t.Errorf("leak in %q or %v", line, err)
				}
			}
		})
	}
	waitNoMCPConnections(t, s)
}

func TestOpenUsesTheRequestedDatabase(t *testing.T) {
	s := startPostgres(t)
	connector := newConnector(t, s.mcpURI("app_testing", "sslmode=disable"), 1, slog.New(slog.DiscardHandler))
	for requested, want := range map[string]string{"": "app_testing", "analytics": "analytics"} {
		pool, err := connector.Open(t.Context(), requested)
		if err != nil {
			t.Fatal(err)
		}
		wantValue(t, pool, app.SessionOptions{}, "SELECT current_database()::text", want)
		pool.Close()
	}
}

func TestUntrustedWithoutThePublicSchema(t *testing.T) {
	s := startPostgres(t)
	pool := openPool(t, s, newDatabase(t, s, "DROP SCHEMA public"))
	err := pool.WithSession(t.Context(), app.SessionOptions{ReadOnly: true}, func(ctx context.Context, s app.Session) error {
		names := access.Names{Functions: []string{"lower"}, Operators: []string{"="}, Types: []string{"text"}, RowFields: []string{"f"}, ValueFields: []string{"g"}}
		untrusted, err := s.Untrusted(ctx, names, access.AllowedFunctions(), access.AllowedExtensions())
		if untrusted {
			t.Error("built-in names are untrusted")
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func TestClosedPoolsLeaveNoConnection(t *testing.T) {
	s := startPostgres(t)
	pools := newPools(t, s, newDatabase(t, s, ""))
	err := pools.WithSession(t.Context(), "", app.SessionOptions{}, func(ctx context.Context, s app.Session) error {
		_, err := s.Query(ctx, "SELECT 1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	pools.Close(t.Context())
	waitNoMCPConnections(t, s)
}

func TestAcquireReportsTheReasonOnlyInTheLog(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	var log strings.Builder
	pool, err := newConnector(t, s.mcpURI(dbname, "sslmode=disable"), 1, slog.New(slog.NewTextHandler(&log, nil))).Open(t.Context(), dbname)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	admin := adminConn(t, s, "postgres")
	execute(t, admin, "ALTER DATABASE "+dbname+" ALLOW_CONNECTIONS false")
	execute(t, admin, "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE datname = '"+dbname+"' AND usename = '"+mcpRole+"'")
	// The first call may still get the connection that the server closed.
	_, err = run(t.Context(), pool, app.SessionOptions{}, "SELECT 1")
	wantCode(t, err, "DATABASE_UNAVAILABLE")
	log.Reset()
	_, err = run(t.Context(), pool, app.SessionOptions{}, "SELECT 1")
	wantCode(t, err, "DATABASE_UNAVAILABLE")
	if want := "operation=acquire database=" + dbname + " reason=server sqlstate=55000\n"; !strings.HasSuffix(log.String(), want) || strings.Contains(log.String(), s.mcpPassword) {
		t.Errorf("log = %q, want %q", log.String(), want)
	}
	execute(t, admin, "ALTER DATABASE "+dbname+" ALLOW_CONNECTIONS true")
	wantValue(t, pool, app.SessionOptions{}, "SELECT 1", int32(1))
}

// proxy forwards TCP to the server, and holds every byte while it is silent.
type proxy struct {
	addr string
	mu   sync.RWMutex // write-locked while silent
}

func newProxy(t *testing.T, s *testServer) *proxy {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &proxy{addr: listener.Addr().String()}
	forward := func(to, from net.Conn) {
		defer to.Close()   //nolint:errcheck // test cleanup
		defer from.Close() //nolint:errcheck // test cleanup
		buf := make([]byte, 4096)
		for {
			n, err := from.Read(buf)
			p.mu.RLock()
			_, writeErr := to.Write(buf[:n])
			p.mu.RUnlock()
			if err != nil || writeErr != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", net.JoinHostPort(s.host, s.port))
			if err != nil {
				_ = client.Close()
				continue
			}
			go forward(server, client)
			go forward(client, server)
		}
	}()
	return p
}

func TestSilentServerIsUnavailableAndRecovers(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	t.Parallel() // about 20 s, almost all of it waiting
	p := newProxy(t, s)
	uri := "postgresql://" + mcpRole + ":" + s.mcpPassword + "@" + p.addr + "/" + dbname + "?sslmode=disable&connect_timeout=1"
	pool, err := newConnector(t, uri, 1, slog.New(slog.DiscardHandler)).Open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	time.Sleep(1100 * time.Millisecond) // pgxpool checks a connection only after one idle second
	p.mu.Lock()
	start := time.Now()
	_, err = run(t.Context(), pool, app.SessionOptions{}, "SELECT 1")
	took := time.Since(start)
	p.mu.Unlock()
	wantCode(t, err, "DATABASE_UNAVAILABLE")
	if took > 28*time.Second {
		t.Errorf("took %v", took)
	}
	t.Logf("unavailable after %v", took)
	wantValue(t, pool, app.SessionOptions{Timeout: 5 * time.Second}, "SELECT 1", int32(1))
}

// The session that was waiting before the caller gets the only connection and gives it back to a pool that the
// server no longer answers, so at the end of the wait nothing is in use. The pool was saturated all along.
func TestSaturatedPoolIsAtCapacityEvenIfNothingIsInUseWhenTheWaitEnds(t *testing.T) {
	s := startPostgres(t)
	dbname := newDatabase(t, s, "")
	t.Parallel() // about 33 s, almost all of it waiting
	p := newProxy(t, s)
	uri := "postgresql://" + mcpRole + ":" + s.mcpPassword + "@" + p.addr + "/" + dbname + "?sslmode=disable"
	pool, err := newConnector(t, uri, 1, slog.New(slog.DiscardHandler)).Open(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	release := make(chan struct{})
	holding := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = pool.WithSession(t.Context(), app.SessionOptions{}, func(context.Context, app.Session) error {
			close(holding)
			<-release
			return nil
		})
	})
	<-holding
	// The silence ends only with the test. The ROLLBACK that closes the session of the second caller then waits
	// its second, which leaves the connection closed and nothing in use from t=28 s, before the third caller's t=33 s.
	silent := false
	defer func() {
		if silent {
			p.mu.Unlock()
		}
	}()
	wg.Go(func() {
		err := pool.WithSession(t.Context(), app.SessionOptions{}, func(ctx context.Context, s app.Session) error {
			_, err := s.Query(ctx, "SELECT 1")
			p.mu.Lock()
			silent = true
			return err
		})
		if err != nil {
			t.Errorf("second caller: %v", err)
		}
	})
	time.Sleep(3 * time.Second)
	time.AfterFunc(24*time.Second, func() { close(release) })
	_, err = run(t.Context(), pool, app.SessionOptions{}, "SELECT 1")
	wg.Wait()
	wantCode(t, err, "POOL_CAPACITY_EXCEEDED")
}
