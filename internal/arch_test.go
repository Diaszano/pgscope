package internal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// stdlib is the set of standard library import paths, loaded once from `go list std`.
var stdlib = sync.OnceValue(func() map[string]bool {
	out, err := exec.CommandContext(context.Background(), "go", "list", "std").Output()
	if err != nil {
		panic(fmt.Sprintf("go list std: %v", err))
	}
	set := map[string]bool{}
	for _, p := range strings.Fields(string(out)) {
		set[p] = true
	}
	return set
})

// checkImport applies the layering rules to one import. pkg and imported are
// module-relative paths for module packages (for example "internal/app") and
// full import paths for everything else. Anything not explicitly allowed is rejected.
func checkImport(pkg, imported string) error {
	if !strings.HasPrefix(pkg, "internal/") {
		return nil // cmd/ and test/ may import anything
	}
	switch {
	case under(pkg, "internal/domain"):
		if stdlib()[imported] || under(imported, "internal/domain") {
			return nil
		}
		return fmt.Errorf("domain package %s may import only the standard library and domain, got %s", pkg, imported)
	case under(pkg, "internal/app"):
		if stdlib()[imported] || under(imported, "internal/domain") || under(imported, "internal/app") || under(imported, "golang.org/x/sync") {
			return nil
		}
		return fmt.Errorf("app package %s may import only the standard library, domain, app and golang.org/x/sync, got %s", pkg, imported)
	case under(pkg, "internal/adapters"):
		adapter := strings.Join(strings.SplitN(pkg, "/", 4)[:3], "/")
		if under(imported, "internal/adapters") && !under(imported, adapter) {
			return fmt.Errorf("adapter %s must not import another adapter, got %s", pkg, imported)
		}
		return nil
	}
	return fmt.Errorf("package %s is in an unknown layer: use internal/domain, internal/app or internal/adapters", pkg)
}

// under reports whether p is dir or a package below it.
func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

func TestImportRulesRejectViolations(t *testing.T) {
	cases := []struct {
		pkg, imported string
		wantErr       bool
	}{
		{"internal/domain/fault", "fmt", false},
		{"internal/domain/database", "internal/domain/fault", false},
		{"internal/domain/database", "internal/app", true},
		{"internal/domain/database", "github.com/jackc/pgx/v5", true},
		{"internal/app", "internal/domain/fault", false},
		{"internal/app", "internal/adapters/config", true},
		{"internal/app", "github.com/modelcontextprotocol/go-sdk/mcp", true},
		{"internal/app", "golang.org/x/sync/singleflight", false},
		{"internal/adapters/mcpserver", "internal/adapters/postgres", true},
		{"cmd/pgscope", "internal/adapters/postgres", false},
		{"internal/domain/database", "example/foo", true},
		{"internal/app", "pkg/x", true},
		{"internal/misc", "fmt", true},
	}
	for _, c := range cases {
		err := checkImport(c.pkg, c.imported)
		if (err != nil) != c.wantErr {
			t.Errorf("checkImport(%q, %q) error = %v, wantErr %v", c.pkg, c.imported, err, c.wantErr)
		}
	}
}

type listedPackage struct {
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

func goOutput(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", args...) //nolint:gosec // arguments are literals from this file
	cmd.Dir = ".."                                         // the module root, one level above internal/
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return out
}

func TestImportRules(t *testing.T) {
	modulePath := strings.TrimSpace(string(goOutput(t, "list", "-m")))
	out := goOutput(t, "list", "-tags", "integration compare", "-json", "./...")
	rel := func(p string) string { return strings.TrimPrefix(p, modulePath+"/") }
	checked := 0
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		pkg := rel(p.ImportPath)
		if strings.HasPrefix(pkg, "internal/") {
			checked++
		}
		for _, imported := range p.Imports {
			if rel(imported) == "internal/sqlcorpus" {
				t.Errorf("%s imports internal/sqlcorpus outside its tests", pkg)
			}
		}
		for _, list := range [][]string{p.Imports, p.TestImports, p.XTestImports} {
			for _, imported := range list {
				if err := checkImport(pkg, rel(imported)); err != nil {
					t.Error(err)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatalf("no package under internal/ was checked (module path %q)", modulePath)
	}
}
