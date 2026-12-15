package cli

import (
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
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

// ran reports whether a command line starting with prefix was run.
func ran(r *fakeRunner, prefix string) bool {
	for _, c := range r.calls {
		if strings.HasPrefix(c.String(), prefix) {
			return true
		}
	}
	return false
}

func TestIsolationStatusAndRemovedCommands(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	code, out, errs := runWith(h, "isolation", "status")
	if code != 0 || !strings.Contains(out, "Isolation: disabled") || !strings.Contains(out, "Isolated sites: 0") {
		t.Fatalf("status: code=%d out=%q err=%q", code, out, errs)
	}
	for _, sub := range []string{"enable", "disable"} {
		code, _, errs := runWith(h, "isolation", sub)
		if code == 0 || !strings.Contains(errs, "unknown command") {
			t.Errorf("isolation %s: code=%d err=%q, want unknown command", sub, code, errs)
		}
	}
}

func TestIsolationNeedsRoot(t *testing.T) {
	h := Host{Geteuid: func() int { return 1000 }, Runner: sys.NewFake()}
	if code, _, errs := runWith(h, "isolation", "status"); code != 1 || !strings.Contains(errs, "root") {
		t.Errorf("status: code=%d err=%q", code, errs)
	}
}

func TestSiteAddRemovedFlags(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"site", "add", "a.example.com", "--isolated"}, "unknown flag: --isolated"},
		{[]string{"site", "add", "a.example.com", "--root", "/srv/a"}, "unknown flag: --root"},
		{[]string{"site", "add", "a.example.com", "--pma"}, "unknown flag: --pma"},
		{[]string{"site", "add", "a.example.com", "--user", "alice"}, "Run 'sudo meow install' first."},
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

func TestAppInstallRemovedFlags(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)
	for _, app := range [][]string{{"wp", "install"}, {"laravel", "new"}} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"--isolated"}, "unknown flag: --isolated"},
			{[]string{"--pma"}, "unknown flag: --pma"},
			{[]string{"--user", "alice"}, "Run 'sudo meow install' first."},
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

func TestPMACommandFlags(t *testing.T) {
	root, r := setupIsolationRoot(t)
	h := testHost(root, nil, false, r)

	// Non-interactive `meow pma install` without --domain errors.
	code, out, errs := runWith(h, "pma", "install")
	if code == 0 || !strings.Contains(out+errs, `no answer for "Domain for phpMyAdmin": set MEOW_PMA_DOMAIN`) {
		t.Errorf("non-interactive pma install: code=%d out=%q err=%q", code, out, errs)
	}

	// `meow pma attach` is no longer a command.
	code, out, errs = runWith(h, "pma", "attach", "a.example.com")
	if !strings.Contains(out+errs, "manage phpMyAdmin on its own domain") || strings.Contains(out+errs, "attach /pma") {
		t.Errorf("pma attach should be unknown: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestIsolationAccountAddJSONCleanOnRHEL(t *testing.T) {
	root, _ := setupIsolationRoot(t)
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=\"rocky\"\nVERSION_ID=\"9.4\"\nID_LIKE=\"rhel centos fedora\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envJSON, err := json.Marshal(map[string]any{
		"family":         "rhel",
		"os":             "rocky 9.4",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
		"php":            []map[string]any{{"ver": "8.3", "fpm_service": "php-fpm"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/lemp/env.json"), envJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	createdUsers := map[string]bool{}
	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			switch c.Name {
			case "getenforce":
				return sys.Result{Stdout: []byte("Enforcing\n")}, nil
			case "id", "getent":
				if len(c.Args) > 0 && !createdUsers[c.Args[len(c.Args)-1]] {
					return sys.Result{}, &sys.ExitError{Code: 1}
				}
			case "useradd":
				if len(c.Args) > 0 {
					createdUsers[c.Args[len(c.Args)-1]] = true
				}
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, nil, false, fr)
	h.Lookup = func(name string) (int, int, error) {
		if createdUsers[name] {
			return 990, 990, nil
		}
		return 0, 0, user.UnknownUserError(name)
	}

	code, out, errs := runWith(h, "isolation", "account", "add", "wp.wuys.cc")
	if code != 0 || errs != "" {
		t.Fatalf("isolation account add: code=%d out=%q err=%q", code, out, errs)
	}

	var entry isolation.Entry
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &entry); err != nil {
		t.Fatalf("unmarshal account entry from stdout %q: %v", out, err)
	}
	if entry.Domain != "wp.wuys.cc" || entry.UID != 990 {
		t.Errorf("entry = %+v, want domain=wp.wuys.cc uid=990", entry)
	}

	var labeled bool
	for _, c := range fr.calls {
		if strings.Contains(c.String(), "semanage fcontext") && strings.Contains(c.String(), "restorecon") {
			labeled = true
			break
		}
	}
	if !labeled {
		t.Errorf("expected SELinux labeling command to run; calls=%v", fr.calls)
	}
}
