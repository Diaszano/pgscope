//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestMain(m *testing.M) { os.Exit(testMain(m)) }

func testMain(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute) // a cold build is slow
	defer cancel()
	dockerCtx, cancelDocker := context.WithTimeout(ctx, 30*time.Second)
	defer cancelDocker()
	if err := exec.CommandContext(dockerCtx, "docker", "version").Run(); err != nil {
		fmt.Fprintln(os.Stderr, "integration tests need Docker:", err)
		return 1
	}
	dir, err := os.MkdirTemp("", "pgscope-integration-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	binary = filepath.Join(dir, "pgscope")
	if out, err := exec.CommandContext(ctx, "go", "build", "-race", "-o", binary, "../../cmd/pgscope").CombinedOutput(); err != nil { //nolint:gosec // fixed arguments
		fmt.Fprintf(os.Stderr, "building pgscope: %v\n%s", err, out)
		return 1
	}
	defer stopPostgres()
	return m.Run()
}
