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

func TestDiscoverClosesItsConnection(t *testing.T) {
	s := startPostgres(t)
	if _, err := discover(t, s.mcpURI("postgres", "sslmode=disable")); err != nil {
		t.Fatal(err)
	}
	admin, err := s.admin(t.Context(), "postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background()) //nolint:errcheck // test cleanup
	// The server notices the closed socket asynchronously.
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
