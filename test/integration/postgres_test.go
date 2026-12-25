//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	mcpRole         = "mcp_test_role"
	blockedDatabase = "blocked_db"
)

var visibleDatabases = []string{"app_development", "app_testing", "analytics"}

// testServer is the shared PostgreSQL container, with the roles and databases
// of the Python suite's _prepare.
type testServer struct {
	host, port    string
	adminPassword string
	mcpPassword   string
}

func (s *testServer) uri(user, password, dbname, query string) string {
	u := fmt.Sprintf("postgresql://%s:%s@%s/%s", user, password, net.JoinHostPort(s.host, s.port), dbname)
	if query != "" {
		u += "?" + query
	}
	return u
}

func (s *testServer) mcpURI(dbname, query string) string {
	return s.uri(mcpRole, s.mcpPassword, dbname, query)
}

func (s *testServer) admin(ctx context.Context, dbname string) (*pgx.Conn, error) {
	return pgx.Connect(ctx, s.uri("postgres", s.adminPassword, dbname, ""))
}

// shared is created once per run; stopPostgres removes it from TestMain.
var shared struct {
	once        sync.Once
	containerID string
	server      *testServer
	err         error
}

// startPostgres returns the shared server, starting it on first use.
func startPostgres(t *testing.T) *testServer {
	t.Helper()
	shared.once.Do(func() { shared.server, shared.err = createPostgres() })
	if shared.err != nil {
		t.Fatal(shared.err)
	}
	return shared.server
}

// stopPostgres removes the container, if one was started. TestMain calls it
// after the tests, failed or not.
func stopPostgres() {
	if shared.containerID == "" {
		return
	}
	if _, err := docker("rm", "-f", shared.containerID); err != nil {
		fmt.Fprintf(os.Stderr, "removing container %s: %v\n", shared.containerID, err)
	}
}

func randomHex() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// docker runs one docker command with a time bound and returns its stdout.
func docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).Output() //nolint:gosec // arguments are built by this file
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
	}
	return strings.TrimSpace(string(out)), err
}

func createPostgres() (*testServer, error) {
	s, err := runPostgres(func(id string) { shared.containerID = id }, "-c", "shared_preload_libraries=pg_stat_statements")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := prepare(ctx, s); err != nil {
		return nil, fmt.Errorf("prepare: %w", err)
	}
	return s, nil
}

// startPlainPostgres starts a server of its own, without the libraries the shared one preloads, and without
// the roles and databases of prepare. It is removed when the test ends.
func startPlainPostgres(t *testing.T) *testServer {
	t.Helper()
	s, err := runPostgres(func(id string) {
		t.Cleanup(func() {
			if _, err := docker("rm", "-f", id); err != nil {
				t.Error(err)
			}
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// runPostgres starts a container with the settings in args and waits until it accepts connections. started
// gets the container as soon as it exists, so that it is removed whatever happens next.
func runPostgres(started func(id string), args ...string) (*testServer, error) {
	image := os.Getenv("MULTIDB_PG_IMAGE")
	if image == "" {
		image = "postgres-hypopg:16"
	}
	if _, err := docker("image", "inspect", image); err != nil {
		return nil, fmt.Errorf("image %s not found (build it with scripts/ci/build_hypopg_image.sh 16): %w", image, err)
	}
	s := &testServer{host: "127.0.0.1", adminPassword: randomHex(), mcpPassword: randomHex()}
	// The server stops by itself after 15 minutes, so a panic or a go test
	// timeout, which skip TestMain's cleanup, cannot leave it running.
	// Without autovacuum: it makes new connections rebuild a cache from the catalog, and they would wait for lockExtensions.
	id, err := docker(append([]string{
		"run", "-d", "--rm", "-p", "127.0.0.1::5432", "-e", "POSTGRES_PASSWORD=" + s.adminPassword,
		image, "timeout", "900", "docker-entrypoint.sh", "postgres", "-c", "autovacuum=off",
	}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("docker run: %w", err)
	}
	started(id)
	mapped, err := docker("port", id, "5432/tcp")
	if err != nil {
		return nil, fmt.Errorf("docker port: %w", err)
	}
	_, s.port, err = net.SplitHostPort(strings.Fields(mapped)[0])
	if err != nil {
		return nil, fmt.Errorf("docker port output %q: %w", mapped, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := waitReady(ctx, s); err != nil {
		return nil, fmt.Errorf("postgres did not become ready in 60s: %w", err)
	}
	return s, nil
}

// waitReady polls over TCP: the image's init phase listens on the socket only,
// so a TCP connection means the final server is up.
func waitReady(ctx context.Context, s *testServer) error {
	for {
		conn, err := s.admin(ctx, "postgres")
		if err == nil {
			return conn.Close(ctx)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func prepare(ctx context.Context, s *testServer) error {
	conn, err := s.admin(ctx, "postgres")
	if err != nil {
		return err
	}
	defer conn.Close(ctx) //nolint:errcheck // best effort in test setup
	stmts := []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '%s'", mcpRole, s.mcpPassword),
		"GRANT pg_read_all_stats TO " + mcpRole,
	}
	for _, name := range append([]string{blockedDatabase}, visibleDatabases...) {
		stmts = append(stmts, "CREATE DATABASE "+name, fmt.Sprintf("REVOKE CONNECT ON DATABASE %s FROM PUBLIC", name))
	}
	for _, name := range visibleDatabases {
		stmts = append(stmts, fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", name, mcpRole))
	}
	for i, q := range stmts {
		// The statements carry the role password, so only their position is reported.
		if _, err := conn.Exec(ctx, q); err != nil {
			return fmt.Errorf("setup statement %d: %w", i, err)
		}
	}
	var allowed bool
	if err := conn.QueryRow(ctx, "SELECT has_database_privilege($1, $2, 'CONNECT')", mcpRole, blockedDatabase).Scan(&allowed); err != nil {
		return err
	}
	if allowed {
		return fmt.Errorf("%s must not be able to connect to %s", mcpRole, blockedDatabase)
	}
	return nil
}
