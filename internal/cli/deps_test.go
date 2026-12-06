package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var forbiddenPrefixes = []string{
	"github.com/gofiber/fiber",
	"modernc.org/sqlite",
	"filippo.io/age",
	"github.com/minio/minio-go",
	"github.com/pkg/sftp",
}

type listedPkg struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	CgoFiles   []string
	Module     *struct{ Main bool }
}

// listDeps returns the import paths of pkg's dependencies. It also reads
// go.mod, go.sum and every .go file of the module's own packages in the
// graph from this process, so go test's result cache is keyed on them and a
// new import cannot replay a stale PASS.
func listDeps(t *testing.T, pkg string) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "-deps", "-json", pkg).Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v", pkg, err)
	}
	for _, f := range []string{"../../go.mod", "../../go.sum"} {
		if _, err := os.ReadFile(f); err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
	}
	var paths []string
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var p listedPkg
		if err := dec.Decode(&p); err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		paths = append(paths, p.ImportPath)
		if p.Module == nil || !p.Module.Main {
			continue
		}
		// Reading the directory keys the cache on its listing, so a new
		// file in an existing package is noticed.
		if _, err := os.ReadDir(p.Dir); err != nil {
			t.Fatalf("read dir %s: %v", p.Dir, err)
		}
		for _, f := range append(p.GoFiles, p.CgoFiles...) {
			if _, err := os.ReadFile(filepath.Join(p.Dir, f)); err != nil {
				t.Fatalf("read %s: %v", f, err)
			}
		}
	}
	return paths
}

func TestNoPanelDeps(t *testing.T) {
	// Control: the panel must pull in fiber, proving the check can detect it.
	found := false
	for _, d := range listDeps(t, "../../cmd/lemp-panel") {
		if strings.HasPrefix(d, "github.com/gofiber/fiber") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("cmd/lemp-panel does not depend on github.com/gofiber/fiber; detection is not proven")
	}

	for _, d := range listDeps(t, "../../cmd/meow") {
		for _, p := range forbiddenPrefixes {
			if strings.HasPrefix(d, p) {
				t.Errorf("cmd/meow depends on forbidden package %s", d)
			}
		}
	}
}

// panelPackages are the panel-only packages core must never import. Matched on
// the path element boundary (meow/internal/api must not match meow/internal/apix).
var panelPackages = []string{
	"meow/internal/panel", "meow/internal/api", "meow/internal/auth", "meow/internal/helper",
	"meow/internal/server", "meow/internal/store", "meow/internal/sysinfo", "meow/internal/totp",
	"meow/internal/certtest",
}

func isPanelPackage(d string) bool {
	for _, p := range panelPackages {
		if d == p || strings.HasPrefix(d, p+"/") {
			return true
		}
	}
	return false
}

func TestIsPanelPackageBoundary(t *testing.T) {
	for d, want := range map[string]bool{
		"meow/internal/api": true, "meow/internal/api/x": true, "meow/internal/apix": false,
		"meow/internal/helper": true, "meow/internal/core/stack": false, "meow/internal/panel/x": true,
	} {
		if isPanelPackage(d) != want {
			t.Errorf("%s: want %v", d, want)
		}
	}
}

// TestNoCoreForbiddenDeps guards the shared core: no package under
// internal/core may reach a panel-only third-party module or import
// internal/panel. The forbidden-prefix detection is proven by the control in
// TestNoPanelDeps; here we also require the walk to have seen core packages.
func TestNoCoreForbiddenDeps(t *testing.T) {
	core := 0
	for _, d := range listDeps(t, "../../internal/core/...") {
		if strings.HasPrefix(d, "meow/internal/core/") {
			core++
		}
		for _, p := range forbiddenPrefixes {
			if strings.HasPrefix(d, p) {
				t.Errorf("internal/core depends on forbidden package %s", d)
			}
		}
		if isPanelPackage(d) {
			t.Errorf("internal/core imports panel package %s", d)
		}
		// The CLI framework belongs to internal/cli only; the core stays reusable by the panel.
		if d == "github.com/spf13/cobra" || strings.HasPrefix(d, "github.com/spf13/cobra/") {
			t.Errorf("internal/core imports the CLI framework %s", d)
		}
	}
	if core == 0 {
		t.Fatal("go list found no internal/core packages; guard is not exercising anything")
	}
}
