//go:build integration

package integration

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Diaszano/pgscope/internal/adapters/postgres"
)

func discover(t *testing.T, uri string) ([]string, error) {
	t.Helper()
	cfg, err := postgres.ParseURI(uri)
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewDiscovery(cfg).Discover(t.Context())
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
	if _, err := postgres.NewDiscovery(cfg).Discover(ctx); err == nil {
		t.Error("Discover with a cancelled context succeeded")
	}
}

// With pg_database locked by another session the server never answers; the
// context must still end the call and the connection must still be closed.
func TestDiscoverObeysItsContextWhileTheServerBlocks(t *testing.T) {
	s := startPostgres(t)
	locker, err := s.admin(t.Context(), "postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(context.Background()) //nolint:errcheck // test cleanup
	if _, err := locker.Exec(t.Context(), "BEGIN; LOCK TABLE pg_catalog.pg_database IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	cfg, err := postgres.ParseURI(s.mcpURI("postgres", "sslmode=disable"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := postgres.NewDiscovery(cfg).Discover(ctx)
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
	if _, err := locker.Exec(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	waitNoMCPConnections(t, s)
}
