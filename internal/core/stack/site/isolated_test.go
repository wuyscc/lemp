package site

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

func TestRenderPoolIsolated(t *testing.T) {
	got := RenderPool(PoolConfig{
		Domain:      "a.example.com",
		Name:        "meow-a.example.com",
		User:        "s_a_example_com",
		ListenGroup: "meow-web",
		Sock:        "/run/php/meow-0123abcd-83.sock",
		PM:          "ondemand",
		MaxChildren: 5,
		OpenBasedir: "/meow/a.example.com/public_html/:/meow/a.example.com/tmp/:/meow/a.example.com/sessions/",
		SessionDir:  "/meow/a.example.com/sessions",
		TmpDir:      "/meow/a.example.com/tmp",
		ErrorLog:    "/meow/a.example.com/logs/php/error.log",
		AdminIni:    []PoolIni{{"session.gc_probability", "1"}, {"memory_limit", "256M"}},
	})
	want := `; Managed by meow-lemp
[meow-a.example.com]
user = s_a_example_com
group = s_a_example_com
listen = /run/php/meow-0123abcd-83.sock
listen.owner = s_a_example_com
listen.group = meow-web
listen.mode = 0660

pm = ondemand
pm.max_children = 5
pm.process_idle_timeout = 10s
pm.max_requests = 500

php_admin_value[open_basedir] = /meow/a.example.com/public_html/:/meow/a.example.com/tmp/:/meow/a.example.com/sessions/
php_admin_value[session.save_path] = /meow/a.example.com/sessions
php_admin_value[upload_tmp_dir] = /meow/a.example.com/tmp
php_admin_value[sys_temp_dir] = /meow/a.example.com/tmp
php_admin_value[soap.wsdl_cache_dir] = /meow/a.example.com/tmp
php_admin_value[error_log] = /meow/a.example.com/logs/php/error.log
php_admin_value[session.gc_probability] = 1
php_admin_value[memory_limit] = 256M
`
	if got != want {
		t.Errorf("RenderPool =\n%s\nwant:\n%s", got, want)
	}
}

func TestParseSiteIni(t *testing.T) {
	pairs, ignored := ParseSiteIni([]byte(`; a comment
# another

[PHP]
memory_limit = 256M
upload_max_filesize=64M
date.timezone = "Europe/Berlin"
display_errors = Off ; trailing comment
open_basedir = /
max_input_vars = 3000` + "\r" + `
post_max_size = "64M
extra"
max_execution_time = 1M;rm
memory_limit = 512M
no equals sign
`))
	want := []PoolIni{
		{"memory_limit", "512M"},
		{"upload_max_filesize", "64M"},
		{"date.timezone", "Europe/Berlin"},
		{"max_input_vars", "3000"},
	}
	if !slices.Equal(pairs, want) {
		t.Errorf("pairs = %q, want %q", pairs, want)
	}
	for _, key := range []string{"[PHP]", "display_errors", "open_basedir", "post_max_size", "extra", "max_execution_time", "no equals sign"} {
		if !slices.ContainsFunc(ignored, func(s string) bool { return strings.Contains(s, key) }) {
			t.Errorf("ignored %q does not name %q", ignored, key)
		}
	}
	for _, s := range ignored {
		if strings.HasPrefix(s, ";") || strings.HasPrefix(s, "#") {
			t.Errorf("a comment was reported: %q", s)
		}
	}
}

// accounts answers id, getent, useradd and userdel like a host would.
type accounts struct {
	*sys.Fake
	uids map[string]int
}

func (a *accounts) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	res, err := a.Fake.Run(ctx, c)
	if err != nil {
		return res, err
	}
	name := ""
	if len(c.Args) > 0 {
		name = c.Args[len(c.Args)-1]
	}
	switch c.Name {
	case "id", "getent":
		if _, ok := a.uids[name]; !ok {
			return res, &sys.ExitError{Cmd: c, Code: 1}
		}
	case "useradd":
		a.uids[name] = 990
	case "userdel":
		delete(a.uids, name)
	}
	return res, nil
}

func (a *accounts) lookup(name string) (int, int, error) {
	uid, ok := a.uids[name]
	if !ok {
		return 0, 0, user.UnknownUserError(name)
	}
	return uid, uid, nil
}

const isoDomain = "a.example.com"

// enableIsolation gives te a host on which isolation is enabled.
func enableIsolation(t *testing.T, te *testEnv) *accounts {
	t.Helper()
	lay := te.mgr.Layout
	for _, f := range []struct{ path, data string }{
		{lay.MainConf(), "user meow-web;\n"},
		{filepath.Join(lay.VhostDir(), "00-meow-isolation.conf"), "disable_symlinks if_not_owner;\n"},
	} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, []byte(f.data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var php []state.PHP
	for _, p := range te.mgr.Env.PHP {
		dir := "/etc/php/" + p.Ver + "/fpm/conf.d"
		if err := os.MkdirAll(filepath.Join(te.tmp, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		php = append(php, state.PHP{Ver: p.Ver, IniDir: dir})
	}
	acc := &accounts{Fake: te.runner, uids: map[string]int{}}
	te.mgr.Runner = acc
	te.mgr.Lookup = acc.lookup
	te.mgr.Isolation = &isolation.Host{
		Runner:     acc,
		Root:       te.tmp,
		Layout:     lay,
		Txn:        te.mgr.Txn,
		PHP:        php,
		PHPService: te.distro.PHPFPMService,
	}
	return acc
}

func isoPaths(t *testing.T, te *testEnv) isolation.Paths {
	t.Helper()
	p, err := isolation.PathsFor(te.tmp, isoDomain)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func isoPoolFile(te *testEnv, ver string) string {
	return filepath.Join(te.mgr.poolDir(ver), "meow-"+isoDomain+".conf")
}

func TestAddIsolatedPHP(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	p := isoPaths(t, te)
	hookAt := -1
	res, err := te.mgr.Add(context.Background(), AddOptions{
		Domain:   isoDomain,
		Isolated: true,
		AppHook: func(_ context.Context, s Site) error {
			hookAt = len(te.runner.Lines())
			if s.Base != p.Code || s.DocRoot != p.Code || s.User != "s_a_example_com" {
				t.Errorf("hook site = %+v", s)
			}
			return os.WriteFile(filepath.Join(s.DocRoot, "index.php"), []byte("<?php\n"), 0o644)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Site.User != "s_a_example_com" || res.Site.Base != p.Code {
		t.Errorf("site = %+v", res.Site)
	}
	e, ok, err := isolation.RegistryAt(te.tmp).Get(isoDomain)
	if err != nil || !ok || e.State != isolation.StateActive {
		t.Fatalf("registry: %+v %v %v", e, ok, err)
	}
	sock := filepath.Join("/run/php", "meow-"+e.ID+"-83.sock")

	vhost := readFile(t, res.Vhost)
	for _, want := range []string{
		"# root: " + p.Code + "\n",
		"    root " + p.Code + ";\n",
		"    access_log " + p.NginxLogs + "/access.log meow_json buffer=32k flush=5s;\n",
		"    error_log  " + p.NginxLogs + "/error.log;\n",
		"    include " + p.NginxConf + "/*.conf;\n",
		"fastcgi_pass unix:" + sock + ";",
		"include " + te.mgr.Layout.PHPSnippet() + ";",
	} {
		if !strings.Contains(vhost, want) {
			t.Errorf("vhost lacks %q:\n%s", want, vhost)
		}
	}
	if strings.Contains(vhost, "/var/log/nginx") {
		t.Errorf("vhost logs to /var/log/nginx:\n%s", vhost)
	}

	pool := readFile(t, isoPoolFile(te, "8.3"))
	for _, want := range []string{
		"[meow-a.example.com]\n",
		"user = s_a_example_com\ngroup = s_a_example_com\n",
		"listen = " + sock + "\n",
		"listen.owner = s_a_example_com\nlisten.group = meow-web\n",
		"pm = ondemand\npm.max_children = 5\n",
		"php_admin_value[open_basedir] = " + p.Code + "/:" + p.Tmp + "/:" + p.Sessions + "/\n",
		"php_admin_value[session.save_path] = " + p.Sessions + "\n",
		"php_admin_value[upload_tmp_dir] = " + p.Tmp + "\n",
		"php_admin_value[error_log] = " + p.PHPLogs + "/error.log\n",
		"php_admin_value[session.gc_probability] = 1\n",
	} {
		if !strings.Contains(pool, want) {
			t.Errorf("pool lacks %q:\n%s", want, pool)
		}
	}
	// Whole entries only: on Linux the test tree itself lives under /tmp.
	if strings.Contains(pool, ":/tmp/:") || strings.Contains(pool, ":/tmp/\n") {
		t.Errorf("pool opens /tmp:\n%s", pool)
	}
	if _, err := os.Stat(filepath.Join(te.mgr.poolDir("8.3"), isoDomain+".conf")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an ordinary pool was written too: %v", err)
	}

	ini := readFile(t, p.PHPIni)
	for _, line := range strings.Split(strings.TrimSpace(ini), "\n") {
		if !strings.HasPrefix(line, ";") {
			t.Errorf("starter php.ini has a setting: %q", line)
		}
	}
	if pairs, _ := ParseSiteIni([]byte(ini)); len(pairs) != 0 {
		t.Errorf("starter php.ini sets %q", pairs)
	}

	if hookAt < 0 {
		t.Fatal("AppHook did not run")
	}
	lines := te.runner.Lines()
	if !slices.ContainsFunc(lines[:hookAt], func(l string) bool { return strings.HasPrefix(l, "useradd ") }) {
		t.Errorf("the account was not made before AppHook: %q", lines[:hookAt])
	}
	// Repair hands the files the hook wrote to the site user.
	if !slices.Contains(lines[hookAt:], "chown -R s_a_example_com:meow-web "+p.Code) {
		t.Errorf("no repair after AppHook: %q", lines[hookAt:])
	}
	// The OPcache drop-in of the site's PHP was missing.
	if got := readFile(t, filepath.Join(te.tmp, "etc/php/8.3/fpm/conf.d/99-meow-isolation.ini")); !strings.Contains(got, "opcache.validate_root=1") {
		t.Errorf("opcache drop-in = %q", got)
	}
	if !slices.Contains(lines, "systemctl restart php8.3-fpm") {
		t.Errorf("PHP 8.3 not restarted for the drop-in: %q", lines)
	}
	if !strings.Contains(te.out.String(), "s_a_example_com") {
		t.Errorf("summary does not name the user:\n%s", te.out.String())
	}
}

func TestAddIsolatedDefaultIndexAndChosenUser(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	p := isoPaths(t, te)
	res, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, User: "alice", PHP: "8.2"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Site.User != "alice" {
		t.Errorf("user = %q", res.Site.User)
	}
	if _, err := os.Stat(filepath.Join(p.Code, "index.php")); err != nil {
		t.Errorf("placeholder index.php: %v", err)
	}
	if !strings.Contains(readFile(t, isoPoolFile(te, "8.2")), "user = alice\n") {
		t.Error("pool does not run as alice")
	}
}

func TestAddIsolatedLaravelServesPublic(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	p := isoPaths(t, te)
	res, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, Type: "laravel"})
	if err != nil {
		t.Fatal(err)
	}
	docroot := filepath.Join(p.Code, "public")
	if res.Site.DocRoot != docroot || res.Site.Base != p.Code {
		t.Errorf("site = %+v", res.Site)
	}
	if !strings.Contains(readFile(t, res.Vhost), "    root "+docroot+";\n") {
		t.Error("vhost does not serve public/")
	}
}

func TestAddIsolatedStaticHasNoPool(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	p := isoPaths(t, te)
	res, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, Type: "static"})
	if err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{"8.3", "8.2"} {
		if m, _ := filepath.Glob(filepath.Join(te.mgr.poolDir(ver), "*")); len(m) != 0 {
			t.Errorf("pool files: %q", m)
		}
	}
	for _, l := range te.runner.Lines() {
		if strings.Contains(l, "php-fpm") {
			t.Errorf("ran %q", l)
		}
	}
	vhost := readFile(t, res.Vhost)
	if !strings.Contains(vhost, "    include "+p.NginxConf+"/*.conf;\n") || !strings.Contains(vhost, p.NginxLogs+"/access.log") {
		t.Errorf("vhost:\n%s", vhost)
	}
	if _, err := os.Stat(filepath.Join(p.Code, "index.html")); err != nil {
		t.Errorf("placeholder index.html: %v", err)
	}
}

// Settings an admin left in conf.d/php.ini go into the pool through the
// allowlist only.
func TestAddIsolatedReadsSiteIni(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	p := isoPaths(t, te)
	if err := os.MkdirAll(p.Conf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.PHPIni, []byte("memory_limit = 256M\nopen_basedir = /\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	pool := readFile(t, isoPoolFile(te, "8.3"))
	if !strings.Contains(pool, "php_admin_value[memory_limit] = 256M\n") || strings.Contains(pool, "open_basedir] = /\n") {
		t.Errorf("pool:\n%s", pool)
	}
	if got := readFile(t, p.PHPIni); got != "memory_limit = 256M\nopen_basedir = /\n" {
		t.Errorf("php.ini was replaced: %q", got)
	}
	if !strings.Contains(te.errOut.String()+te.out.String(), "open_basedir") {
		t.Errorf("the ignored line was not reported:\n%s%s", te.out.String(), te.errOut.String())
	}
}

func TestAddIsolatedRejections(t *testing.T) {
	ctx := context.Background()
	te := newTestEnv(t, false)
	cases := []struct {
		name string
		opts AddOptions
		want string
	}{
		{"user without isolated", AddOptions{Domain: isoDomain, User: "alice"}, "--user needs --isolated"},
		{"isolated with root", AddOptions{Domain: isoDomain, Isolated: true, Root: filepath.Join(te.tmp, "srv")}, "--root"},
		// The site's code would run on phpMyAdmin's origin.
		{"isolated with pma", AddOptions{Domain: isoDomain, Isolated: true, PMA: true}, "--pma cannot be used with --isolated"},
		{"not enabled", AddOptions{Domain: isoDomain, Isolated: true}, "Run 'sudo meow isolation enable' first."},
	}
	for _, tc := range cases {
		_, err := te.mgr.Add(ctx, tc.opts)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}

	// nginx.conf put back by a package upgrade
	enableIsolation(t, te)
	if err := os.WriteFile(te.mgr.Layout.MainConf(), []byte("user nginx;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true}); err == nil || !strings.Contains(err.Error(), "sudo meow isolation enable") {
		t.Errorf("reverted nginx.conf: err = %v", err)
	}
	if lines := te.runner.Lines(); len(lines) != 0 {
		t.Errorf("ran %q", lines)
	}
	if _, err := os.Stat(isolation.Home(te.tmp)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("home created: %v", err)
	}
	if _, err := os.Stat(te.mgr.Layout.Vhost(isoDomain)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("vhost written: %v", err)
	}
}

func TestAddIsolatedDryRunChangesNothing(t *testing.T) {
	te := newTestEnv(t, true)
	enableIsolation(t, te)
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	if lines := te.runner.Lines(); len(lines) != 0 {
		t.Errorf("ran %q", lines)
	}
	if _, err := os.Stat(isolation.Home(te.tmp)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("home created: %v", err)
	}
}

// A failure after the account and files exist leaves nothing behind, files
// the run wrote included, so that the same command works again.
func TestAddIsolatedFailureLeavesNothing(t *testing.T) {
	for _, step := range []string{"php-fpm8.3 -t", "nginx -t", "hook"} {
		t.Run(step, func(t *testing.T) {
			te := newTestEnv(t, false)
			acc := enableIsolation(t, te)
			p := isoPaths(t, te)
			outside := filepath.Join(te.tmp, "outside")
			if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
			hook := func(_ context.Context, s Site) error {
				// The OPcache step has passed its own php-fpm -t by now.
				if step != "hook" {
					te.runner.On(step, sys.Result{}, errors.New("rejected"))
				}
				if err := os.MkdirAll(filepath.Join(s.DocRoot, "wp-content"), 0o755); err != nil {
					return err
				}
				if err := os.Symlink(outside, filepath.Join(s.DocRoot, "link")); err != nil {
					return err
				}
				if err := os.Symlink(te.tmp, filepath.Join(s.DocRoot, "dirlink")); err != nil {
					return err
				}
				if step == "hook" {
					return errors.New("download failed")
				}
				return nil
			}
			if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, AppHook: hook}); err == nil {
				t.Fatal("Add succeeded")
			}
			if e, ok, err := isolation.RegistryAt(te.tmp).Get(isoDomain); ok || err != nil {
				t.Errorf("registry holds %+v (%v)", e, err)
			}
			if len(acc.uids) != 0 {
				t.Errorf("accounts left: %v", acc.uids)
			}
			for _, f := range []string{te.mgr.Layout.Vhost(isoDomain), isoPoolFile(te, "8.3")} {
				if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s left: %v", f, err)
				}
			}
			if left, err := os.ReadDir(p.Code); err != nil || len(left) != 0 {
				t.Errorf("public_html holds %v (%v)", left, err)
			}
			if got := readFile(t, outside); got != "keep" {
				t.Errorf("a symlink target was changed: %q", got)
			}

			te.runner.On(step, sys.Result{}, nil)
			if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
				t.Fatalf("retry: %v", err)
			}
		})
	}
}

// The site is live once nginx reloads; if it cannot be marked active then, its
// vhost and pool are taken out again.
func TestAddIsolatedActivateFailureDropsTheConfig(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)
	regDir := filepath.Dir(isolation.RegistryAt(te.tmp).Path)
	nginxReloads := 0
	te.svc.onReload = func(svc string) {
		if svc != "nginx" {
			return
		}
		nginxReloads++
		mode := os.FileMode(0o755)
		if nginxReloads == 1 {
			mode = 0o555
		}
		if err := os.Chmod(regDir, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(regDir, 0o755) })
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err == nil {
		t.Fatal("Add succeeded")
	}
	if nginxReloads != 2 {
		t.Errorf("nginx reloaded %d times, want 2", nginxReloads)
	}
	for _, f := range []string{te.mgr.Layout.Vhost(isoDomain), isoPoolFile(te, "8.3")} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left: %v", f, err)
		}
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok || acc.uids["s_a_example_com"] != 0 {
		t.Errorf("registered=%v accounts=%v", ok, acc.uids)
	}
}

// An ordinary site named meow-<d> has the pool file and section of the
// isolated site <d>, so neither may be added over the other.
func TestIsolatedAndOrdinaryPoolsNeverCollide(t *testing.T) {
	ctx := context.Background()

	t.Run("isolated after ordinary", func(t *testing.T) {
		te := newTestEnv(t, false)
		acc := enableIsolation(t, te)
		if _, err := te.mgr.Add(ctx, AddOptions{Domain: "meow-" + isoDomain, PHP: "8.2"}); err != nil {
			t.Fatal(err)
		}
		pool := isoPoolFile(te, "8.2")
		before := readFile(t, pool)
		n := len(te.runner.Lines())
		_, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true})
		if err == nil || !strings.Contains(err.Error(), pool) {
			t.Fatalf("err = %v, want it to name %s", err, pool)
		}
		if got := readFile(t, pool); got != before {
			t.Errorf("pool overwritten:\n%s", got)
		}
		if lines := te.runner.Lines()[n:]; len(lines) != 0 {
			t.Errorf("ran %q", lines)
		}
		if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok || acc.uids["s_a_example_com"] != 0 {
			t.Errorf("registered=%v accounts=%v", ok, acc.uids)
		}
		if _, err := os.Stat(isolation.Home(te.tmp)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("home created: %v", err)
		}
	})

	t.Run("ordinary after isolated", func(t *testing.T) {
		te := newTestEnv(t, false)
		enableIsolation(t, te)
		if _, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
			t.Fatal(err)
		}
		pool := isoPoolFile(te, "8.3")
		before := readFile(t, pool)
		for _, ver := range []string{"8.3", "8.2"} {
			_, err := te.mgr.Add(ctx, AddOptions{Domain: "meow-" + isoDomain, PHP: ver})
			if err == nil || !strings.Contains(err.Error(), isoDomain) {
				t.Errorf("PHP %s: err = %v", ver, err)
			}
		}
		if got := readFile(t, pool); got != before {
			t.Errorf("pool overwritten:\n%s", got)
		}
		if _, err := os.Stat(te.mgr.Layout.Vhost("meow-" + isoDomain)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("vhost written: %v", err)
		}
	})
}

// A static or panel site meow-<d> has no pool of its own, but removing it
// takes out meow-<d>.conf in every PHP version, which is the pool of <d>.
func TestRemovingMeowNamedSiteKeepsTheIsolatedPool(t *testing.T) {
	ctx := context.Background()
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	pool := isoPoolFile(te, "8.3")
	before := readFile(t, pool)
	other := "meow-" + isoDomain
	if err := te.mgr.vhosts().Write(other, "panel", "8.3", filepath.Join(te.tmp, "var/www", other), "server {\n    server_name "+other+";\n}\n"); err != nil {
		t.Fatal(err)
	}
	if err := te.mgr.Remove(ctx, other, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, pool); got != before {
		t.Errorf("pool changed:\n%s", got)
	}
	if _, err := os.Stat(te.mgr.Layout.Vhost(other)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("vhost of %s kept: %v", other, err)
	}
}

// The other order: a static site meow-<d> has no pool to collide with, but
// removing it later would delete the pool of <d>.
func TestAddIsolatedRefusesWhenAMeowNamedVhostExists(t *testing.T) {
	ctx := context.Background()
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "meow-" + isoDomain, Type: "static"}); err != nil {
		t.Fatal(err)
	}
	_, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true})
	if err == nil || !strings.Contains(err.Error(), te.mgr.Layout.Vhost("meow-"+isoDomain)) {
		t.Fatalf("err = %v", err)
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok || acc.uids["s_a_example_com"] != 0 {
		t.Errorf("registered=%v accounts=%v", ok, acc.uids)
	}
}

// fs.protected_hardlinks can be turned off after "isolation enable"; add and
// fix chown -R the site's tree and must refuse then.
func TestIsolatedAddAndFixNeedProtectedHardlinks(t *testing.T) {
	ctx := context.Background()
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(te.tmp, "proc/sys/fs/protected_hardlinks")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n := len(te.runner.Lines())
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "b.example.com", Isolated: true}); err == nil || !strings.Contains(err.Error(), "protected_hardlinks") {
		t.Errorf("add: err = %v", err)
	}
	if err := te.mgr.Fix(ctx, isoDomain, FixOptions{Yes: true}); err == nil || !strings.Contains(err.Error(), "protected_hardlinks") {
		t.Errorf("fix: err = %v", err)
	}
	if lines := te.runner.Lines()[n:]; len(lines) != 0 {
		t.Errorf("ran %q", lines)
	}
}

// APCu would share one user cache between this site and every other.
func TestAddIsolatedWarnsAboutAPCu(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	if err := os.WriteFile(filepath.Join(te.tmp, "etc/php/8.3/fpm/conf.d/20-apcu.ini"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	if out := te.out.String() + te.errOut.String(); !strings.Contains(out, "APCu") || !strings.Contains(out, "8.3") {
		t.Errorf("no APCu warning:\n%s", out)
	}
}

// Taking our own vhost and pool out again must stick even when the check of
// what is left fails: a pool whose user is deleted stops every site on that
// PHP version.
func TestAddIsolatedDropSticksWhenTheCheckFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)
	regDir := filepath.Dir(isolation.RegistryAt(te.tmp).Path)
	t.Cleanup(func() { _ = os.Chmod(regDir, 0o755) })
	te.svc.onReload = func(svc string) {
		if svc == "nginx" {
			if err := os.Chmod(regDir, 0o555); err != nil { // Activate fails
				t.Fatal(err)
			}
			te.runner.On("php-fpm8.3 -t", sys.Result{}, errors.New("another pool is broken"))
		}
	}
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err == nil {
		t.Fatal("Add succeeded")
	}
	for _, f := range []string{te.mgr.Layout.Vhost(isoDomain), isoPoolFile(te, "8.3")} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was put back: %v", f, err)
		}
	}
	if len(acc.uids) != 0 {
		t.Errorf("accounts left: %v", acc.uids)
	}
}

// If the pool cannot be deleted, its user must stay.
func TestAddIsolatedKeepsTheAccountOfAPoolLeftBehind(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)
	regDir := filepath.Dir(isolation.RegistryAt(te.tmp).Path)
	poolDir := te.mgr.poolDir("8.3")
	t.Cleanup(func() { _ = os.Chmod(regDir, 0o755); _ = os.Chmod(poolDir, 0o755) })
	reloads := 0
	te.svc.onReload = func(svc string) {
		if svc != "nginx" {
			return
		}
		reloads++
		if reloads == 1 {
			for _, d := range []string{regDir, poolDir} {
				if err := os.Chmod(d, 0o555); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	_, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true})
	if err == nil || !strings.Contains(err.Error(), isoPoolFile(te, "8.3")) || !strings.Contains(err.Error(), "is kept") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(isoPoolFile(te, "8.3")); err != nil {
		t.Fatalf("pool: %v", err)
	}
	if _, ok := acc.uids["s_a_example_com"]; !ok {
		t.Errorf("the pool's account was deleted: %v", acc.uids)
	}
	if slices.ContainsFunc(te.runner.Lines(), func(l string) bool { return strings.HasPrefix(l, "userdel") }) {
		t.Error("userdel ran")
	}
	if _, err := os.Stat(te.mgr.Layout.Vhost(isoDomain)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("vhost left: %v", err)
	}
}

// killIndex is the position of the command that kills the site user's
// processes, or -1.
func killIndex(calls []sys.Cmd) int {
	return slices.IndexFunc(calls, func(c sys.Cmd) bool {
		return c.Name == "sh" && c.User == "s_a_example_com" && strings.Contains(strings.Join(c.Args, " "), "kill -9 -1")
	})
}

func TestAddIsolatedKillsWhatTheAppHookLeft(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	p := isoPaths(t, te)
	hookAt := -1
	hook := func(context.Context, Site) error {
		hookAt = len(te.runner.Calls())
		return nil
	}
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, AppHook: hook}); err != nil {
		t.Fatal(err)
	}
	after := te.runner.Calls()[hookAt:]
	repair := slices.IndexFunc(after, func(c sys.Cmd) bool { return c.String() == "chown -R s_a_example_com:meow-web "+p.Code })
	if kill := killIndex(after); kill < 0 || kill > repair {
		t.Fatalf("kill=%d repair=%d after the hook", kill, repair)
	}

	// A live site's processes are its visitors' requests.
	n := len(te.runner.Calls())
	if err := te.mgr.Fix(context.Background(), isoDomain, FixOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if killIndex(te.runner.Calls()[n:]) >= 0 {
		t.Error("fix killed processes")
	}

	// Remove kills what is left once the pool is gone, so that the next
	// account of the UID inherits none of it.
	pool := isoPoolFile(te, "8.3")
	n = len(te.runner.Calls())
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	calls := te.runner.Calls()[n:]
	// The check of PHP-FPM without the pool is part of the commit that reloads it.
	commit := slices.IndexFunc(calls, func(c sys.Cmd) bool { return c.String() == "php-fpm8.3 -t" })
	userdel := slices.IndexFunc(calls, func(c sys.Cmd) bool { return c.Name == "userdel" })
	if kill := killIndex(calls); commit < 0 || kill < commit || userdel < kill {
		t.Errorf("commit=%d kill=%d userdel=%d in %q", commit, kill, userdel, calls)
	}
	if _, err := os.Stat(pool); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pool left: %v", err)
	}
}

func TestAddIsolatedFailureKillsBeforeUserdel(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	hook := func(context.Context, Site) error { return errors.New("composer failed") }
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, AppHook: hook}); err == nil {
		t.Fatal("expected an error")
	}
	calls := te.runner.Calls()
	userdel := slices.IndexFunc(calls, func(c sys.Cmd) bool { return c.Name == "userdel" })
	if kill := killIndex(calls); kill < 0 || userdel < 0 || kill > userdel {
		t.Fatalf("kill=%d userdel=%d", kill, userdel)
	}
}
