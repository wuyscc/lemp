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
	for _, d := range listDeps(t, "../../cmd/meow-panel") {
		if strings.HasPrefix(d, "github.com/gofiber/fiber") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("cmd/meow-panel does not depend on github.com/gofiber/fiber; detection is not proven")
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
// the path element boundary (meow/internal/panel must not match meow/internal/panelx).
var panelPackages = []string{"meow/internal/panel"}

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
		"meow/internal/panel": true, "meow/internal/panel/api": true, "meow/internal/panelx": false,
		"meow/internal/core/stack": false,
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

// TestServerNoHelperDaemonDeps guards the unprivileged panel server: it may
// import internal/panel/helper/rpc, but must never pull in the privileged
// helper daemon or its backup/remote-storage dependencies (note: fasthttp
// already pulls in klauspost/compress/zstd for HTTP compression).
func TestServerNoHelperDaemonDeps(t *testing.T) {
	forbidden := []string{
		"filippo.io/age",
		"github.com/minio/minio-go",
		"github.com/pkg/sftp",
	}
	for _, d := range listDeps(t, "../../internal/panel/server") {
		if d == "meow/internal/panel/helper" {
			t.Errorf("internal/panel/server imports helper daemon package %s", d)
		}
		for _, p := range forbidden {
			if d == p || strings.HasPrefix(d, p+"/") {
				t.Errorf("internal/panel/server depends on forbidden package %s", d)
			}
		}
	}
}

// TestNoPanelDepsServices guards the panel domain packages: backups and
// monitoring must remain decoupled from the HTTP layer (api and fiber).
func TestNoPanelDepsServices(t *testing.T) {
	forbidden := []string{
		"meow/internal/panel/api",
		"github.com/gofiber/fiber/v3",
	}
	for _, pkg := range []string{"../../internal/panel/backups", "../../internal/panel/monitoring"} {
		for _, d := range listDeps(t, pkg) {
			for _, f := range forbidden {
				if d == f || strings.HasPrefix(d, f+"/") {
					t.Errorf("%s depends on forbidden package %s", pkg, d)
				}
			}
		}
	}
}
