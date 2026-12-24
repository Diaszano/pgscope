//go:build integration

package integration

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
)

func discover(t *testing.T, uri string) ([]string, error) {
	t.Helper()
	cfg, err := postgres.ParseURI(uri)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewDiscovery(cfg, slog.New(slog.DiscardHandler)).Discover(t.Context())
}

func TestDiscoverReturnsOnlyConnectableDatabases(t *testing.T) {
	s := startPostgres(t)
	got, err := discover(t, s.mcpURI("postgres", "sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"analytics", "app_development", "app_testing", "postgres"}
	if !slices.Equal(got, want) {
		t.Errorf("Discover = %v, want %v", got, want)
	}
}

// waitNoMCPConnections waits for the server to notice closed sockets.
func waitNoMCPConnections(t *testing.T, s *testServer) {
	t.Helper()
	admin, err := s.admin(t.Context(), "postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background()) //nolint:errcheck // test cleanup
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := admin.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE usename = $1", mcpRole).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections of %s still open", n, mcpRole)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestDiscoverClosesItsConnection(t *testing.T) {
	s := startPostgres(t)
	if _, err := discover(t, s.mcpURI("postgres", "sslmode=disable")); err != nil {
		t.Fatal(err)
	}
	waitNoMCPConnections(t, s)
}

func TestLibpqOnlyOptionsStillConnect(t *testing.T) {
	s := startPostgres(t)
	if _, err := discover(t, s.mcpURI("postgres", "sslmode=disable&keepalives=1&gssencmode=disable")); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverObeysItsContext(t *testing.T) {
	s := startPostgres(t)
	cfg, err := postgres.ParseURI(s.mcpURI("postgres", "sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := postgres.NewDiscovery(cfg, slog.New(slog.DiscardHandler)).Discover(ctx); err == nil {
		t.Error("Discover with a cancelled context succeeded")
	}
}

// lockCatalog makes every later read of pg_database wait until the returned
// release runs, from a session of its own.
func lockCatalog(t *testing.T, s *testServer) (release func()) {
	t.Helper()
	locker, err := s.admin(t.Context(), "postgres")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := locker.Exec(t.Context(), "BEGIN; LOCK TABLE pg_catalog.pg_database IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	return sync.OnceFunc(func() { _ = locker.Close(context.Background()) }) // closing ends the transaction and frees the lock
}

// assertDiscoverEndsWithItsContext runs Discover against a server that never
// answers, then cancels and expects it to return and to close its connection.
func assertDiscoverEndsWithItsContext(t *testing.T, s *testServer, cfg *pgx.ConnConfig, release func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := postgres.NewDiscovery(cfg, slog.New(slog.DiscardHandler)).Discover(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Discover returned while the catalog was locked: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Discover succeeded after cancellation")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Discover ignored its context")
	}
	release()
	waitNoMCPConnections(t, s)
}

// The lock is taken from AfterConnect, so the connection is already
// established and it is the catalog query that waits.
func TestDiscoverObeysItsContextWhileTheQueryWaits(t *testing.T) {
	s := startPostgres(t)
	cfg, err := postgres.ParseURI(s.mcpURI("postgres", "sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	var release func()
	cfg.AfterConnect = func(context.Context, *pgconn.PgConn) error {
		release = lockCatalog(t, s)
		return nil
	}
	t.Cleanup(func() {
		if release != nil {
			release()
		}
	})
	// Discover copies cfg, and the copy keeps the hook.
	assertDiscoverEndsWithItsContext(t, s, cfg, func() { release() })
}

// Whether the server blocks while connecting or while querying is up to its
// internals; this only proves the context ends the call either way.
func TestDiscoverObeysItsContextWhileTheCatalogIsLocked(t *testing.T) {
	s := startPostgres(t)
	cfg, err := postgres.ParseURI(s.mcpURI("postgres", "sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	release := lockCatalog(t, s)
	t.Cleanup(release)
	assertDiscoverEndsWithItsContext(t, s, cfg, release)
}

func TestDiscoverReadsNonASCIINamesWhateverTheURIEncoding(t *testing.T) {
	s := startPostgres(t)
	admin, err := s.admin(t.Context(), "postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context()) //nolint:errcheck // test cleanup
	if _, err := admin.Exec(t.Context(), `CREATE DATABASE "café"`); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(t.Context(), `DROP DATABASE "café" WITH (FORCE)`) //nolint:errcheck // test cleanup, before the Close above
	got, err := discover(t, s.mcpURI("postgres", "sslmode=disable&client_encoding=latin1"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, "café") {
		t.Errorf("Discover = %q, want it to contain café", got)
	}
}
