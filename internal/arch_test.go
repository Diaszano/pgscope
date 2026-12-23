package internal_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
)

const modulePath = "github.com/Diaszano/pgscope"

// checkImport applies the layering rules to one import. pkg and imported are
// module-relative paths for module packages (for example "internal/app") and
// full import paths for everything else.
func checkImport(pkg, imported string) error {
	if !strings.HasPrefix(pkg, "internal/") {
		return nil // cmd/ and test/ may import anything
	}
	switch {
	case pkg == "internal/domain" || strings.HasPrefix(pkg, "internal/domain/"):
		if isStdlib(imported) || isDomain(imported) {
			return nil
		}
		return fmt.Errorf("domain package %s may import only the standard library and domain, got %s", pkg, imported)
	case pkg == "internal/app" || strings.HasPrefix(pkg, "internal/app/"):
		if imported == "internal/app" || strings.HasPrefix(imported, "internal/app/") {
			return nil
		}
		if isStdlib(imported) || isDomain(imported) || imported == "golang.org/x/sync" || strings.HasPrefix(imported, "golang.org/x/sync/") {
			return nil
		}
		return fmt.Errorf("app package %s may import only the standard library, domain and golang.org/x/sync, got %s", pkg, imported)
	case strings.HasPrefix(pkg, "internal/adapters/"):
		adapter := strings.Join(strings.SplitN(pkg, "/", 4)[:3], "/")
		if strings.HasPrefix(imported, "internal/adapters/") && imported != adapter && !strings.HasPrefix(imported, adapter+"/") {
			return fmt.Errorf("adapter %s must not import another adapter, got %s", pkg, imported)
		}
	}
	return nil
}

func isDomain(p string) bool {
	return p == "internal/domain" || strings.HasPrefix(p, "internal/domain/")
}

// isStdlib reports whether an import path belongs to the standard library:
// its first element has no dot and it is not a module-relative path.
func isStdlib(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return !strings.Contains(first, ".") && first != "internal" && first != "cmd" && first != "test"
}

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
	}
	for _, c := range cases {
		err := checkImport(c.pkg, c.imported)
		if (err != nil) != c.wantErr {
			t.Errorf("checkImport(%q, %q) error = %v, wantErr %v", c.pkg, c.imported, err, c.wantErr)
		}
	}
}

type listedPackage struct {
	ImportPath  string
	Imports     []string
	TestImports []string
}

func TestImportRules(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-json", "./...")
	cmd.Dir = ".." // the module root, one level above internal/
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	rel := func(p string) string { return strings.TrimPrefix(p, modulePath+"/") }
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		pkg := rel(p.ImportPath)
		for _, imported := range append(p.Imports, p.TestImports...) {
			if err := checkImport(pkg, rel(imported)); err != nil {
				t.Error(err)
			}
		}
	}
}
