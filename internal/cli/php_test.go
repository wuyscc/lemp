package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

func cmdLine(c sys.Cmd) string {
	if len(c.Args) == 0 {
		return c.Name
	}
	return c.Name + " " + strings.Join(c.Args, " ")
}

func TestPHPList(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	// Add a second PHP version to env.json
	st := state.Store{Root: root}
	env, err := st.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdatePHP(env, append(env.PHP, state.PHP{Ver: "8.2", FPMService: "php8.2-fpm"})); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if cmdLine(c) == "systemctl is-active --quiet php8.2-fpm" {
				return sys.Result{}, errors.New("inactive")
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, nil, false, fr)

	code, out, errs := runWith(h, "php", "list")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, "8.3") || !strings.Contains(out, "active") || !strings.Contains(out, "*") {
		t.Fatalf("unexpected output for 8.3: %q", out)
	}
	if !strings.Contains(out, "8.2") || !strings.Contains(out, "inactive") {
		t.Fatalf("unexpected output for 8.2: %q", out)
	}
}

func TestPHPInstallAndDefault(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)

	cache := filepath.Join(root, "var/cache/meow-lemp/php.ubuntu24.rows")
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte("8.4|false|2099-12-31|2024-11-21|y\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Prepare pool file for 8.4 and nginx conf dir for tune
	pool84 := filepath.Join(root, "etc/php/8.4/fpm/pool.d/www.conf")
	if err := os.MkdirAll(filepath.Dir(pool84), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pool84, []byte("[www]\nuser = www-data\ngroup = www-data\nlisten.owner = www-data\nlisten.group = www-data\npm = dynamic\npm.max_children = 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Provide pool for 8.3 too since runTune tunes all installed PHP versions
	pool83 := filepath.Join(root, "etc/php/8.3/fpm/pool.d/www.conf")
	if err := os.MkdirAll(filepath.Dir(pool83), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pool83, []byte("[www]\nuser = nginx\ngroup = nginx\npm = dynamic\npm.max_children = 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Provide nginx.conf for tune
	nginxConf := filepath.Join(root, "etc/nginx/nginx.conf")
	if err := os.MkdirAll(filepath.Dir(nginxConf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nginxConf, []byte("worker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			line := cmdLine(c)
			if strings.HasPrefix(line, "apt-cache policy ") {
				return sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, map[string]string{
		"MEOW_RAM_MB": "2048",
		"MEOW_CPUS":   "2",
	}, false, fr)

	// Installing already-installed version fails
	code, _, errs := runWith(h, "php", "install", "8.3")
	if code == 0 || !strings.Contains(errs, "already installed") {
		t.Fatalf("expected already installed error, got code=%d err=%q", code, errs)
	}

	// Installing invalid version fails
	code, _, errs = runWith(h, "php", "install", "bad")
	if code == 0 || !strings.Contains(errs, "bad PHP version") {
		t.Fatalf("expected bad version error, got code=%d err=%q", code, errs)
	}

	// Install 8.4
	code, _, errs = runWith(h, "php", "install", "8.4")
	if code != 0 {
		t.Fatalf("php install 8.4 failed: code=%d err=%q", code, errs)
	}

	st := state.Store{Root: root}
	env, err := st.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(env.PHP) != 2 || env.PHP[0].Ver != "8.3" || env.PHP[1].Ver != "8.4" {
		t.Fatalf("unexpected env.PHP after install: %+v", env.PHP)
	}

	// Set default to 8.4
	code, _, errs = runWith(h, "php", "default", "8.4")
	if code != 0 {
		t.Fatalf("php default 8.4 failed: code=%d err=%q", code, errs)
	}
	env, err = st.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(env.PHP) != 2 || env.PHP[0].Ver != "8.4" || env.PHP[1].Ver != "8.3" {
		t.Fatalf("unexpected env.PHP after default: %+v", env.PHP)
	}

	// Default on non-installed version fails
	code, _, errs = runWith(h, "php", "default", "8.1")
	if code == 0 || !strings.Contains(errs, "not installed") {
		t.Fatalf("expected not installed error, got code=%d err=%q", code, errs)
	}
}

func TestPHPRemove(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	fr := &fakeRunner{}
	h := testHost(root, nil, false, fr)

	// Cannot remove the only PHP version
	code, _, errs := runWith(h, "php", "remove", "8.3")
	if code == 0 || !strings.Contains(errs, "only installed PHP version") {
		t.Fatalf("expected only-version error, got code=%d err=%q", code, errs)
	}

	// Add 8.2 and create a site using 8.2
	st := state.Store{Root: root}
	env, err := st.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdatePHP(env, append(env.PHP, state.PHP{Ver: "8.2", FPMService: "php8.2-fpm"})); err != nil {
		t.Fatal(err)
	}
	vhost := filepath.Join(root, "etc/nginx/conf.d/example.com.conf")
	if err := os.MkdirAll(filepath.Dir(vhost), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vhost, []byte("# meow-lemp: type=php php=8.2\n# root: /meow/example.com/public_html\nserver {\n    server_name example.com;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := isolation.RegistryAt(root).Put(isolation.Entry{Domain: "example.com", User: "s_example_com", ID: "s1", UID: 1000, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}

	// Refuses to remove 8.2 while site uses it
	code, _, errs = runWith(h, "php", "remove", "8.2")
	if code == 0 || !strings.Contains(errs, "example.com") {
		t.Fatalf("expected site-in-use error, got code=%d err=%q", code, errs)
	}

	// --force removes 8.2 anyway
	code, _, errs = runWith(h, "php", "remove", "8.2", "--force")
	if code != 0 {
		t.Fatalf("php remove --force failed: code=%d err=%q", code, errs)
	}
	env, err = st.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(env.PHP) != 1 || env.PHP[0].Ver != "8.3" {
		t.Fatalf("unexpected env.PHP after remove: %+v", env.PHP)
	}
}

func TestPHPExt(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	var failAPT bool
	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			line := cmdLine(c)
			switch {
			case line == "php8.3 -m":
				return sys.Result{Stdout: []byte("[PHP Modules]\nredis\nCore\n\n[Zend Modules]\nZend OPcache\n")}, nil
			case strings.HasPrefix(line, "apt-cache policy php8.3-"):
				return sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil
			case c.Name == "apt-get" && failAPT:
				return sys.Result{Stderr: []byte("E: Could not get lock /var/lib/dpkg/lock-frontend\n")}, &sys.ExitError{Cmd: c, Code: 100}
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, nil, false, fr)

	code, out, errs := runWith(h, "php", "ext", "list")
	if code != 0 {
		t.Fatalf("ext list failed: code=%d err=%q", code, errs)
	}
	if out != "Core\nredis\n" {
		t.Fatalf("ext list out = %q", out)
	}

	code, _, errs = runWith(h, "php", "ext", "add", "imagick")
	if code != 0 {
		t.Fatalf("ext add failed: code=%d err=%q", code, errs)
	}

	code, _, errs = runWith(h, "php", "ext", "remove", "imagick")
	if code != 0 {
		t.Fatalf("ext remove failed: code=%d err=%q", code, errs)
	}

	failAPT = true
	code, _, errs = runWith(h, "php", "ext", "add", "--php", "8.3", "--", "redis")
	if code == 0 || !strings.Contains(errs, "E: Could not get lock /var/lib/dpkg/lock-frontend") {
		t.Fatalf("expected APT stderr, got code=%d err=%q", code, errs)
	}

	// Non-installed PHP version fails
	code, _, errs = runWith(h, "php", "ext", "list", "--php", "8.2")
	if code == 0 || !strings.Contains(errs, "not installed") {
		t.Fatalf("expected not installed error, got code=%d err=%q", code, errs)
	}
}
