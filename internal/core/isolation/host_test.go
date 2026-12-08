package isolation

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

const stockConf = `
user  nginx;
worker_processes  auto;
# user  nobody;

events {
    worker_connections  1024;
}

http {
    log_format main '{ $remote_addr';
    include /etc/nginx/conf.d/*.conf;
}
`

type txnDistro struct{}

func (txnDistro) NginxFixLabels(context.Context) error { return nil }
func (txnDistro) PHPFPMBin(v string) string            { return "php-fpm" + v }
func (txnDistro) PHPFPMService(v string) string        { return "php" + v + "-fpm" }

const (
	confFile  = "etc/nginx/nginx.conf"
	dropFile  = "etc/nginx/conf.d/00-meow-isolation.conf"
	ini83File = "etc/php/8.3/fpm/conf.d/99-meow-isolation.ini"
	ini84File = "etc/php/8.4/fpm/conf.d/99-meow-isolation.ini"
)

func newTestHost(t *testing.T, conf string) (Host, *sys.Fake) {
	t.Helper()
	root := t.TempDir()
	for _, d := range []string{"etc/nginx/conf.d", "etc/php/8.3/fpm/conf.d", "etc/php/8.4/fpm/conf.d"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, confFile), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	r := sys.NewFake()
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: r})
	return Host{
		Runner:     r,
		Root:       root,
		Layout:     nginx.At(root),
		Txn:        txn.New(r, nil, txnDistro{}, svc.Manager{UI: u, Runner: r}),
		PHP:        []state.PHP{{Ver: "8.3", IniDir: "/etc/php/8.3/fpm/conf.d"}, {Ver: "8.4", IniDir: "/etc/php/8.4/fpm/conf.d"}},
		PHPService: txnDistro{}.PHPFPMService,
		SitesRoot:  "/var/www",
	}, r
}

// read returns the content of a file under the host root, or "<absent>".
func read(t *testing.T, h Host, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.Root, rel))
	if errors.Is(err, os.ErrNotExist) {
		return "<absent>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func count(r *sys.Fake, line string) int {
	n := 0
	for _, l := range r.Lines() {
		if l == line {
			n++
		}
	}
	return n
}

func assertUntouched(t *testing.T, h Host, conf string) {
	t.Helper()
	if got := read(t, h, confFile); got != conf {
		t.Errorf("nginx.conf = %q, want the original", got)
	}
	for _, f := range []string{dropFile, ini83File, ini84File} {
		if got := read(t, h, f); got != "<absent>" {
			t.Errorf("%s was left behind: %q", f, got)
		}
	}
	if h.Enabled() {
		t.Error("Enabled() = true")
	}
}

func fail(r *sys.Fake, line string) {
	r.On(line, sys.Result{}, errors.New("boom"))
}

func TestEnable(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	r.On("id meow-web", sys.Result{}, &sys.ExitError{Code: 1})
	if h.Enabled() {
		t.Fatal("Enabled() before Enable")
	}
	if err := h.Enable(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(stockConf, "user  nginx;", "user  meow-web;", 1)
	if got := read(t, h, confFile); got != want {
		t.Errorf("nginx.conf = %q, want %q", got, want)
	}
	if got := read(t, h, dropFile); got != "disable_symlinks if_not_owner;\n" {
		t.Errorf("drop-in = %q", got)
	}
	for _, f := range []string{ini83File, ini84File} {
		if got := read(t, h, f); got != "opcache.validate_permission=1\nopcache.validate_root=1\nopcache.restrict_api=/etc/meow-lemp/opcache-api/\n" {
			t.Errorf("%s = %q", f, got)
		}
	}
	fi, err := os.Stat(filepath.Join(h.Root, "meow"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o711 {
		t.Errorf("/meow: %v %v", fi, err)
	}
	lines := r.Lines()
	for _, l := range []string{
		"useradd --system --user-group --no-create-home --shell /usr/sbin/nologin meow-web",
		"usermod -aG nginx meow-web",
		"chown root:root " + filepath.Join(h.Root, "meow"),
		"nginx -t",
		"systemctl restart php8.3-fpm",
		"systemctl restart php8.4-fpm",
		"systemctl reload nginx",
	} {
		if !slices.Contains(lines, l) {
			t.Errorf("missing command %q in %q", l, lines)
		}
	}
	if !h.Enabled() {
		t.Error("Enabled() = false after Enable")
	}
}

// A run killed between writing the files and the reload leaves nginx on the old
// user while Enabled() is true, so running enable again must still reload.
func TestEnableAgainOnlyReloadsNginx(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	if err := h.Enable(context.Background()); err != nil {
		t.Fatal(err)
	}
	dirs := makeTempDirs(t, h)
	before := read(t, h, confFile)
	n := len(r.Lines())
	if err := h.Enable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := read(t, h, confFile); got != before {
		t.Errorf("nginx.conf changed: %q", got)
	}
	lines := r.Lines()[n:]
	for _, l := range lines {
		if strings.HasPrefix(l, "systemctl restart") || strings.HasPrefix(l, "useradd") {
			t.Errorf("second run ran %q", l)
		}
	}
	assertOrder(t, lines, "nginx -t", "systemctl reload nginx")
	for _, d := range dirs {
		assertOrder(t, lines, "chown -R meow-web "+d, "systemctl reload nginx")
	}

	fail(r, "nginx -t")
	if err := h.Enable(context.Background()); err == nil {
		t.Error("a rejected configuration was not reported")
	}
}

// makeTempDirs creates some of nginx's temp directories; the others are absent.
func makeTempDirs(t *testing.T, h Host) []string {
	t.Helper()
	var dirs []string
	for _, name := range []string{"client_temp", "proxy_temp", "fastcgi_temp"} {
		d := filepath.Join(h.Root, "var/cache/nginx", name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, d)
	}
	return dirs
}

func assertOrder(t *testing.T, lines []string, first, then string) {
	t.Helper()
	i, j := slices.Index(lines, first), slices.Index(lines, then)
	if i < 0 || j < 0 || i > j {
		t.Errorf("want %q before %q in %q", first, then, lines)
	}
}

// lastOwner is the user that path was last given to, or "".
func lastOwner(r *sys.Fake, path string) string {
	owner := ""
	for _, c := range r.Calls() {
		if c.Name == "chown" && len(c.Args) == 3 && c.Args[0] == "-R" && c.Args[2] == path {
			owner = c.Args[1]
		}
	}
	return owner
}

// nginx only chowns the top of its temp directories on reload, so the 0700
// subdirectories must follow the new user.
func TestTempDirsFollowTheNginxUser(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	dirs := makeTempDirs(t, h)
	ctx := context.Background()
	for _, step := range []struct {
		run  func(context.Context) error
		user string
	}{{h.Enable, "meow-web"}, {h.Disable, "nginx"}} {
		n := len(r.Lines())
		if err := step.run(ctx); err != nil {
			t.Fatal(err)
		}
		lines := r.Lines()[n:]
		for _, d := range dirs {
			assertOrder(t, lines, "chown -R "+step.user+" "+d, "systemctl reload nginx")
		}
		for _, l := range lines {
			if strings.Contains(l, "uwsgi_temp") || strings.Contains(l, "scgi_temp") {
				t.Errorf("chown of a missing directory: %q", l)
			}
		}
	}
}

func TestTempDirsRestoredOnFailure(t *testing.T) {
	// "nginx -t" is listed because it chowns the top directories by itself.
	for _, failing := range []string{"nginx -t", "systemctl restart php8.4-fpm", "chown", "systemctl reload nginx"} {
		for _, action := range []string{"enable", "disable"} {
			t.Run(action+" "+failing, func(t *testing.T) {
				h, r := newTestHost(t, stockConf)
				dirs := makeTempDirs(t, h)
				ctx := context.Background()
				run, newUser, oldUser := h.Enable, "meow-web", "nginx"
				if action == "disable" {
					if err := h.Enable(ctx); err != nil {
						t.Fatal(err)
					}
					run, newUser, oldUser = h.Disable, "nginx", "meow-web"
				}
				line := failing
				if line == "chown" {
					line = "chown -R " + newUser + " " + dirs[1]
				}
				fail(r, line)
				if err := run(ctx); err == nil {
					t.Fatal("succeeded")
				}
				if h.Enabled() != (action == "disable") {
					t.Errorf("Enabled() = %v", h.Enabled())
				}
				for _, d := range dirs {
					if got := lastOwner(r, d); got != oldUser {
						t.Errorf("%s was left to %q, want %q", d, got, oldUser)
					}
				}
			})
		}
	}
}

func TestEnableFailureLeavesHostAsBefore(t *testing.T) {
	tests := []struct {
		fail string
		// how often each is run, counting the restart that re-applies the old config
		restart83, restart84, reload int
	}{
		{fail: "nginx -t"},
		{fail: "php-fpm8.4 -t"},
		{fail: "systemctl restart php8.3-fpm", restart83: 2},
		{fail: "systemctl restart php8.4-fpm", restart83: 2, restart84: 2},
		{fail: "systemctl reload nginx", restart83: 2, restart84: 2, reload: 2},
	}
	for _, tt := range tests {
		t.Run(tt.fail, func(t *testing.T) {
			h, r := newTestHost(t, stockConf)
			fail(r, tt.fail)
			if err := h.Enable(context.Background()); err == nil {
				t.Fatal("Enable succeeded")
			}
			assertUntouched(t, h, stockConf)
			for line, want := range map[string]int{
				"systemctl restart php8.3-fpm": tt.restart83,
				"systemctl restart php8.4-fpm": tt.restart84,
				"systemctl reload nginx":       tt.reload,
			} {
				if got := count(r, line); got != want {
					t.Errorf("%q ran %d times, want %d", line, got, want)
				}
			}
			r.On(tt.fail, sys.Result{}, nil)
			if err := h.Enable(context.Background()); err != nil || !h.Enabled() {
				t.Errorf("retry: enabled=%v err=%v", h.Enabled(), err)
			}
		})
	}
}

func TestEnableRefusesUnknownMainConf(t *testing.T) {
	for name, conf := range map[string]string{
		"no user directive": "worker_processes auto;\nhttp {\n    user nginx;\n}\n",
		"commented out":     "#user nginx;\n",
		"another user":      "user www-data;\n",
	} {
		t.Run(name, func(t *testing.T) {
			h, r := newTestHost(t, conf)
			if err := h.Enable(context.Background()); err == nil {
				t.Fatal("Enable succeeded")
			}
			assertUntouched(t, h, conf)
			if lines := r.Lines(); len(lines) != 0 {
				t.Errorf("ran %q", lines)
			}
		})
	}
}

func TestEnableRewritesOnlyTheDirective(t *testing.T) {
	for conf, want := range map[string]string{
		"user nginx nginx; # web\n":              "user meow-web; # web\n",
		"pid /run/nginx.pid; user\tnginx ;\n":    "pid /run/nginx.pid; user\tmeow-web ;\n",
		"env 'A=x;{';\nuser \"nginx\";\nuser_x;": "env 'A=x;{';\nuser meow-web;\nuser_x;",
	} {
		h, _ := newTestHost(t, conf)
		if err := h.Enable(context.Background()); err != nil {
			t.Fatalf("%q: %v", conf, err)
		}
		if got := read(t, h, confFile); got != want {
			t.Errorf("%q: got %q, want %q", conf, got, want)
		}
	}
}

func TestEnabledNeedsBothFiles(t *testing.T) {
	h, _ := newTestHost(t, stockConf)
	if err := h.Enable(context.Background()); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(h.Root, confFile)
	enabled, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte(stockConf), 0o644); err != nil { // a package upgrade
		t.Fatal(err)
	}
	if h.Enabled() {
		t.Error("Enabled() with user nginx")
	}
	if err := os.WriteFile(conf, enabled, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.Root, dropFile)); err != nil {
		t.Fatal(err)
	}
	if h.Enabled() {
		t.Error("Enabled() without the drop-in")
	}
}

func TestDisableRoundTrips(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	ctx := context.Background()
	if err := h.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	assertUntouched(t, h, stockConf)
	if got := count(r, "systemctl restart php8.3-fpm"); got != 2 {
		t.Errorf("php restarts = %d, want 2", got)
	}
	n := len(r.Lines())
	if err := h.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	if lines := r.Lines()[n:]; len(lines) != 0 {
		t.Errorf("second disable ran %q", lines)
	}
}

func TestDisableRefusesWithSites(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	ctx := context.Background()
	if err := h.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	if err := RegistryAt(h.Root).Put(Entry{Domain: testDomain, ID: "0a1b2c3d", User: "s_a", State: StateProvisioning}); err != nil {
		t.Fatal(err)
	}
	n := len(r.Lines())
	err := h.Disable(ctx)
	if err == nil || !strings.Contains(err.Error(), testDomain) {
		t.Fatalf("err = %v, want one naming %s", err, testDomain)
	}
	if !h.Enabled() || len(r.Lines()) != n {
		t.Errorf("disable changed the host: %q", r.Lines()[n:])
	}
}

func TestDisableFailureStaysEnabled(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	ctx := context.Background()
	if err := h.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	fail(r, "systemctl restart php8.4-fpm")
	if err := h.Disable(ctx); err == nil {
		t.Fatal("Disable succeeded")
	}
	if !h.Enabled() || read(t, h, ini83File) == "<absent>" || read(t, h, ini84File) == "<absent>" {
		t.Error("the files were not restored")
	}
}

func TestRiskyLinks(t *testing.T) {
	h, _ := newTestHost(t, stockConf)
	if links, err := h.RiskyLinks(); err != nil || len(links) != 0 {
		t.Fatalf("no sites root: %q, %v", links, err)
	}
	dir := filepath.Join(h.Root, "var/www/a")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	symlink := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	symlink("f", "same-owner")
	symlink("gone", "dangling")
	symlink("loop", "loop")
	if links, err := h.RiskyLinks(); err != nil || len(links) != 0 {
		t.Fatalf("same owner: %q, %v", links, err)
	}
	if os.Geteuid() == 0 {
		t.Skip("needs a file owned by someone else")
	}
	symlink("/", "foreign") // "/" belongs to root
	want := []string{filepath.Join(dir, "foreign")}
	if links, err := h.RiskyLinks(); err != nil || !slices.Equal(links, want) {
		t.Fatalf("got %q, %v, want %q", links, err, want)
	}
	// A sites root that is itself a symlink is still searched.
	if err := os.Symlink("www", filepath.Join(h.Root, "var/alias")); err != nil {
		t.Fatal(err)
	}
	h.SitesRoot = "/var/alias"
	want = []string{filepath.Join(h.Root, "var/alias/a/foreign")}
	if links, err := h.RiskyLinks(); err != nil || !slices.Equal(links, want) {
		t.Fatalf("symlinked root: got %q, %v, want %q", links, err, want)
	}
}

type recordLabels struct{ got []string }

func (l *recordLabels) SELinuxPath(_ context.Context, dir, typ string) error {
	l.got = append(l.got, dir+"="+typ)
	return nil
}

// Sites may serve any file under the home, and their own labels override this
// one for their tree.
func TestEnableLabelsTheHome(t *testing.T) {
	h, _ := newTestHost(t, stockConf)
	labels := &recordLabels{}
	h.Labels = labels
	if err := h.Enable(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(h.Root, "meow") + "=httpd_sys_content_t",
		filepath.Join(h.Root, ACMERoot) + "=httpd_sys_content_t",
	}
	if !slices.Equal(labels.got, want) {
		t.Errorf("labels = %q, want %q", labels.got, want)
	}
}

// A PHP version installed after enable has no OPcache drop-in yet.
func TestEnsureOPcache(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	ctx := context.Background()
	if err := h.EnsureOPcache(ctx, "8.3"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, h, ini83File); got != opcacheIni {
		t.Errorf("drop-in = %q", got)
	}
	if got := read(t, h, ini84File); got != "<absent>" {
		t.Errorf("8.4 drop-in written: %q", got)
	}
	assertOrder(t, r.Lines(), "php-fpm8.3 -t", "systemctl restart php8.3-fpm")
	for _, l := range r.Lines() {
		if strings.Contains(l, "nginx") {
			t.Errorf("ran %q", l)
		}
	}

	n := len(r.Lines())
	if err := h.EnsureOPcache(ctx, "8.3"); err != nil {
		t.Fatal(err)
	}
	if lines := r.Lines()[n:]; len(lines) != 0 {
		t.Errorf("second run ran %q", lines)
	}

	if err := h.EnsureOPcache(ctx, "7.4"); err == nil {
		t.Error("an unknown version was accepted")
	}
}

// A host enabled before restrict_api was set has the old drop-in, which the
// next enable or isolated add must replace.
func TestOldOPcacheDropInIsRewritten(t *testing.T) {
	const old = "opcache.validate_permission=1\nopcache.validate_root=1\n"
	for name, run := range map[string]func(Host) error{
		"enable":       func(h Host) error { return h.Enable(context.Background()) },
		"isolated add": func(h Host) error { return h.EnsureOPcache(context.Background(), "8.3") },
	} {
		t.Run(name, func(t *testing.T) {
			h, r := newTestHost(t, stockConf)
			if err := os.WriteFile(filepath.Join(h.Root, ini83File), []byte(old), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := run(h); err != nil {
				t.Fatal(err)
			}
			if got := read(t, h, ini83File); !strings.Contains(got, "\nopcache.restrict_api=/etc/meow-lemp/opcache-api/\n") {
				t.Errorf("drop-in = %q", got)
			}
			if count(r, "systemctl restart php8.3-fpm") != 1 {
				t.Errorf("PHP 8.3 not restarted: %q", r.Lines())
			}
		})
	}
}

func TestEnsureOPcacheFailureRemovesTheFile(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	fail(r, "php-fpm8.4 -t")
	if err := h.EnsureOPcache(context.Background(), "8.4"); err == nil {
		t.Fatal("EnsureOPcache succeeded")
	}
	if got := read(t, h, ini84File); got != "<absent>" {
		t.Errorf("drop-in left behind: %q", got)
	}
	if count(r, "systemctl restart php8.4-fpm") != 0 {
		t.Error("restarted PHP on a rejected config")
	}
}

// Without fs.protected_hardlinks a site can hard-link a file of root's or of
// another site into its tree, and the next chown -R as root gives it away.
func TestEnableRefusesUnprotectedHardlinks(t *testing.T) {
	for value, ok := range map[string]bool{"0\n": false, "1\n": true, "": true} {
		t.Run(strings.TrimSpace(value), func(t *testing.T) {
			h, r := newTestHost(t, stockConf)
			if value != "" {
				f := filepath.Join(h.Root, "proc/sys/fs/protected_hardlinks")
				if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f, []byte(value), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := h.Enable(context.Background())
			if ok {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "sysctl -w fs.protected_hardlinks=1") {
				t.Fatalf("err = %v", err)
			}
			assertUntouched(t, h, stockConf)
			if lines := r.Lines(); len(lines) != 0 {
				t.Errorf("ran %q", lines)
			}
		})
	}
}

// APCu's user cache is one per PHP-FPM master, shared by every pool.
func TestAPCu(t *testing.T) {
	h, _ := newTestHost(t, stockConf)
	if got := h.APCu(); len(got) != 0 {
		t.Errorf("APCu() = %v without it", got)
	}
	if err := os.WriteFile(filepath.Join(h.Root, "etc/php/8.4/fpm/conf.d/20-apcu.ini"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := h.APCu(); !slices.Equal(got, []string{"8.4"}) {
		t.Errorf("APCu() = %v", got)
	}
}
