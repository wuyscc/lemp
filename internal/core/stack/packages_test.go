package stack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func seedEmptyAdvisories(t *testing.T, root string) {
	t.Helper()
	p := filepath.Join(root, "var", "cache", "meow-lemp", "advisories.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"schema_version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPHPExtensionPackagesUseCurrentHostEvidenceForChanges(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	seedEmptyAdvisories(t, root)
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=debian\nVERSION_ID=12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := sys.NewFake()
	stk := New(Options{
		Root: root, Runner: runner,
		UI: ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: runner}),
	})
	stk.Env = &state.Env{Family: "debian", PHP: []state.PHP{{Ver: "8.4"}}}

	on := func(line, output string) { runner.On(line, sys.Result{Stdout: []byte(output)}, nil) }
	on("apt list --all-versions php8.4-*", "php8.4-redis/stable 6.0 amd64\n")
	on("apt-cache policy php8.4-redis", "php8.4-redis:\n  Candidate: 6.0\n")
	if _, err := stk.EnsureDistro(); err != nil {
		t.Fatal(err)
	}
	if status, err := stk.packageManager().Refresh(ctx, true); err != nil || status.Error != "" {
		t.Fatalf("refresh = %+v, %v", status, err)
	}

	on("apt list --all-versions php8.4-*", "")
	on("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n",
		"installed\tphp8.4-mysql\t8.4.15\ninstalled\tphp8.4-pgsql\t8.4.15\n")
	on("dpkg-query -L -- php8.4-mysql", "/usr/lib/php/20240924/pdo_mysql.so\n")
	on("dpkg-query -L -- php8.4-pgsql", "/usr/lib/php/20240924/pgsql.so\n")
	catalog, err := stk.PHPExtensionCatalog(ctx, "")
	if err != nil || len(catalog.Available) != 1 || catalog.Available[0].Name != "php8.4-redis" ||
		len(catalog.Installed) != 2 || catalog.Installed[0].Removable || !catalog.Installed[1].Removable {
		t.Fatalf("catalog = %+v, %v", catalog, err)
	}
	if _, err := stk.PHPExtensionCatalog(ctx, "8.3"); err == nil {
		t.Fatal("accepted an uninstalled PHP version")
	}
	changes := []struct {
		name, message string
		remove        bool
	}{
		{"php8.4-redis", "is not offered", false},
		{"php8.4-mysql", "is not a confirmed optional", true},
		{"php8.4-pgsql", "removal also requires removing php8.4-fpm", true},
	}
	on("apt-get -o DPkg::Lock::Timeout=300 -s remove -- php8.4-pgsql", "Remv php8.4-pgsql [8.4.15]\nRemv php8.4-fpm [8.4.15]\n")
	for _, change := range changes {
		if err := stk.ChangePHPPackage(ctx, "", change.name, change.remove); err == nil || !strings.Contains(err.Error(), change.message) {
			t.Fatalf("change %s: %v, want %q", change.name, err, change.message)
		}
	}
	for _, line := range runner.Lines() {
		if strings.HasPrefix(line, "apt-get -o DPkg::Lock::Timeout=300 install") || strings.HasPrefix(line, "dpkg --remove") || strings.HasPrefix(line, "systemctl restart") {
			t.Fatalf("rejected change ran %s", line)
		}
	}

	on("apt-get -o DPkg::Lock::Timeout=300 -s remove -- php8.4-pgsql", "Remv php8.4-pgsql:amd64 [8.4.15]\n")
	if err := stk.ChangePHPPackage(ctx, "", "php8.4-pgsql", true); err != nil {
		t.Fatal(err)
	}
	lines := runner.Lines()
	want := []string{"apt-get -o DPkg::Lock::Timeout=300 -s remove -- php8.4-pgsql", "dpkg --remove -- php8.4-pgsql", "systemctl restart php8.4-fpm"}
	if len(lines) < len(want) || !slices.Equal(lines[len(lines)-len(want):], want) {
		t.Fatalf("removal ran %v, want commands ending in %v", lines, want)
	}
}
