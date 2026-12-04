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
