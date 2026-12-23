//go:build integration

package integration

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestMain(m *testing.M) {
	if err := exec.CommandContext(context.Background(), "docker", "version").Run(); err != nil {
		fmt.Fprintln(os.Stderr, "integration tests need Docker:", err)
		os.Exit(1)
	}
	code := m.Run()
	stopPostgres()
	os.Exit(code)
}
