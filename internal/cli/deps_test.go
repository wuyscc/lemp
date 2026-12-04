package cli

import (
	"os/exec"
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

func listDeps(t *testing.T, pkg string) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "-deps", pkg).CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", pkg, err, out)
	}
	return strings.Fields(string(out))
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
