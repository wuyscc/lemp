package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

const isolationConf = "user  nginx;\nhttp {\n    include conf.d/*.conf;\n}\n"

func setupIsolationRoot(t *testing.T) (string, *fakeRunner) {
	t.Helper()
	root := t.TempDir()
	setupServiceRoot(t, root, false)
	for _, d := range []string{"etc/nginx/conf.d", "etc/php/8.3/fpm/conf.d", "var/www"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// env.json names the sites root under the test root; the state file wins and
	// holds it the way a real host does.
	if err := os.WriteFile(filepath.Join(root, "etc/meow-lemp/state"), []byte("installed=1\nsites_root=/var/www\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/nginx/nginx.conf"), []byte(isolationConf), 0o644); err != nil {
		t.Fatal(err)
	}
	// Without it every command first migrates the server and reloads nginx.
	if err := os.WriteFile(filepath.Join(root, "etc/nginx/conf.d/00-default.conf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, &fakeRunner{}
}

// tree lists every path under root with its content.
func tree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		b.WriteString(path)
		if e.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			b.WriteString(" " + string(data))
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// ran reports whether a command line starting with prefix was run.
func ran(r *fakeRunner, prefix string) bool {
	for _, c := range r.calls {
		if strings.HasPrefix(c.String(), prefix) {
			return true
		}
	}
	return false
}

func TestIsolationEnableStatusDisable(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	status := func(want string) {
		t.Helper()
		code, out, errs := runWith(h, "isolation", "status")
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("status: code=%d out=%q err=%q, want %q", code, out, errs, want)
		}
	}
	status("Isolation: disabled")

	h = testHost(root, map[string]string{"MEOW_YES": "1"}, false, r)
	if code, out, errs := runWith(h, "isolation", "enable"); code != 0 {
		t.Fatalf("enable: code=%d out=%q err=%q", code, out, errs)
	}
	status("Isolation: enabled")
	status("Isolated sites: 0")

	if code, out, errs := runWith(h, "isolation", "disable"); code != 0 {
		t.Fatalf("disable: code=%d out=%q err=%q", code, out, errs)
	}
	status("Isolation: disabled")
}

func TestIsolationDryRunChangesNothing(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	for _, action := range []string{"enable", "disable"} {
		if action == "disable" { // something to disable
			yes := testHost(root, map[string]string{"MEOW_YES": "1"}, false, &fakeRunner{})
			if code, _, errs := runWith(yes, "isolation", "enable"); code != 0 {
				t.Fatal(errs)
			}
		}
		before := tree(t, root)
		r.calls = nil
		code, out, errs := runWith(h, "isolation", action, "--dry-run")
		if code != 0 || !strings.Contains(out, "[dry-run]") {
			t.Fatalf("%s: code=%d out=%q err=%q", action, code, out, errs)
		}
		if after := tree(t, root); after != before {
			t.Errorf("%s changed files:\n%s\nwant:\n%s", action, after, before)
		}
		for _, name := range []string{"useradd", "usermod", "chown", "systemctl restart", "systemctl reload", "nginx"} {
			if ran(r, name) {
				t.Errorf("%s --dry-run ran %s", action, name)
			}
		}
	}
}

// Enabling breaks symlinks to other owners, so with any of them the default
// answer is no.
func TestIsolationEnableAsksAboutRiskyLinks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a file owned by someone else")
	}
	root, r := setupIsolationRoot(t)
	link := filepath.Join(root, "var/www/shared")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	h := testHost(root, map[string]string{"MEOW_YES": "1"}, false, r)
	code, out, errs := runWith(h, "isolation", "enable")
	if code != 0 || !strings.Contains(out+errs, link) || !strings.Contains(out, "Cancelled.") {
		t.Fatalf("enable: code=%d out=%q err=%q", code, out, errs)
	}
	if ran(r, "usermod") || ran(r, "systemctl restart") {
		t.Errorf("declined enable ran %v", r.calls)
	}

	h = testHost(root, map[string]string{"MEOW_ISOLATION": "y"}, false, r)
	if code, out, errs := runWith(h, "isolation", "enable"); code != 0 || !ran(r, "usermod") {
		t.Fatalf("confirmed enable: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestIsolationNeedsRoot(t *testing.T) {
	h := Host{Geteuid: func() int { return 1000 }, Runner: sys.NewFake()}
	for _, action := range []string{"status", "enable", "disable"} {
		if code, _, errs := runWith(h, "isolation", action); code != 1 || !strings.Contains(errs, "root") {
			t.Errorf("%s: code=%d err=%q", action, code, errs)
		}
	}
}

func TestSiteAddIsolatedFlags(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"site", "add", "a.example.com", "--user", "alice"}, "--user needs --isolated"},
		{[]string{"site", "add", "a.example.com", "--isolated"}, "Run 'sudo meow isolation enable' first."},
	} {
		code, out, errs := runWith(h, tc.args...)
		if code == 0 || !strings.Contains(out+errs, tc.want) {
			t.Errorf("%q: code=%d out=%q err=%q, want %q", tc.args, code, out, errs, tc.want)
		}
	}
	if ran(r, "useradd") {
		t.Error("an account was created")
	}
}

func TestAppInstallIsolatedFlags(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	for _, app := range [][]string{{"wp", "install"}, {"laravel", "new"}} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"--user", "alice"}, "--user needs --isolated"},
			{[]string{"--isolated"}, "Run 'sudo meow isolation enable' first."},
		} {
			args := append(append(slices.Clone(app), "a.example.com"), tc.args...)
			code, out, errs := runWith(h, args...)
			if code == 0 || !strings.Contains(out+errs, tc.want) {
				t.Errorf("%q: code=%d out=%q err=%q, want %q", args, code, out, errs, tc.want)
			}
		}
	}
	if ran(r, "useradd") {
		t.Error("an account was created")
	}
}

func TestIsolationEnableWarnsAboutAPCu(t *testing.T) {
	root, r := setupIsolationRoot(t)
	if err := os.WriteFile(filepath.Join(root, "etc/php/8.3/fpm/conf.d/20-apcu.ini"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h := testHost(root, map[string]string{"MEOW_YES": "1"}, false, r)
	code, out, errs := runWith(h, "isolation", "enable")
	if code != 0 || !strings.Contains(out+errs, "APCu is loaded by PHP 8.3") {
		t.Fatalf("enable: code=%d out=%q err=%q", code, out, errs)
	}
}
