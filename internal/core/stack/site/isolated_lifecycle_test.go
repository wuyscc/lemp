package site

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/sys"
)

// addIsolatedSite sets up an enabled host with one isolated site.
func addIsolatedSite(t *testing.T, opts AddOptions) (*testEnv, *accounts, isolation.Paths) {
	t.Helper()
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)
	opts.Domain, opts.Isolated = isoDomain, true
	if _, err := te.mgr.Add(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	return te, acc, isoPaths(t, te)
}

func (te *testEnv) rotateFile() string {
	return filepath.Join(te.tmp, "etc/logrotate.d/meow-"+isoDomain)
}

func (te *testEnv) cronFile() string {
	return filepath.Join(te.tmp, "etc/cron.d/meow-lemp-a-example-com")
}

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertGone(t *testing.T, files ...string) {
	t.Helper()
	for _, f := range files {
		if _, err := os.Lstat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left: %v", f, err)
		}
	}
}

func ranUserdel(te *testEnv) bool {
	return slices.ContainsFunc(te.runner.Lines(), func(l string) bool { return strings.HasPrefix(l, "userdel") })
}

func TestAddIsolatedWritesLogrotate(t *testing.T) {
	te, _, p := addIsolatedSite(t, AddOptions{})
	want := `# Managed by meow-lemp
` + p.NginxLogs + `/*.log {
    daily
    rotate 14
    compress
    delaycompress
    missingok
    notifempty
    sharedscripts
    postrotate
        [ ! -f /run/nginx.pid ] || kill -USR1 "$(cat /run/nginx.pid)"
    endscript
}

` + p.PHPLogs + `/*.log {
    su s_a_example_com s_a_example_com
    daily
    rotate 14
    compress
    delaycompress
    missingok
    notifempty
}
`
	if got := readFile(t, te.rotateFile()); got != want {
		t.Errorf("logrotate =\n%s\nwant:\n%s", got, want)
	}
}

func TestAddOrdinaryWritesNoLogrotate(t *testing.T) {
	te := newTestEnv(t, false)
	writeTestFile(t, filepath.Join(te.tmp, "etc/fail2ban/jail.d/meow-isolation.local"), "x\n")
	addSites(t, te, isoDomain)
	assertGone(t, te.rotateFile())
	if slices.Contains(te.runner.Lines(), "fail2ban-client reload") {
		t.Error("an ordinary add reloaded fail2ban")
	}
}

func TestAddIsolatedReloadsFail2ban(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	if slices.Contains(te.runner.Lines(), "fail2ban-client reload") {
		t.Error("reloaded fail2ban without the drop-in")
	}

	te = newTestEnv(t, false)
	enableIsolation(t, te)
	writeTestFile(t, filepath.Join(te.tmp, "etc/fail2ban/jail.d/meow-isolation.local"), "x\n")
	te.runner.On("fail2ban-client reload", sys.Result{}, errors.New("not running"))
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, Type: "static"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(te.runner.Lines(), "fail2ban-client reload") {
		t.Errorf("fail2ban not reloaded: %q", te.runner.Lines())
	}
}

// A logrotate file naming a deleted user is an error on every run.
func TestAddIsolatedFailureLeavesNoLogrotate(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	// left by a run that was killed
	writeTestFile(t, te.rotateFile(), "stale\n")
	hook := func(context.Context, Site) error {
		te.runner.On("nginx -t", sys.Result{}, errors.New("rejected"))
		return nil
	}
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true, AppHook: hook}); err == nil {
		t.Fatal("Add succeeded")
	}
	assertGone(t, te.rotateFile())
}

func TestRemoveIsolated(t *testing.T) {
	te, acc, p := addIsolatedSite(t, AddOptions{})
	// a pool left on another version
	writeTestFile(t, isoPoolFile(te, "8.2"), "[meow-a.example.com]\nuser = s_a_example_com\n")
	writeTestFile(t, te.cronFile(), "* * * * * s_a_example_com cd "+p.Code+" && php artisan schedule:run\n")
	configs := []string{te.mgr.Layout.Vhost(isoDomain), isoPoolFile(te, "8.3"), isoPoolFile(te, "8.2"), te.rotateFile(), te.cronFile()}
	te.mgr.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		if c.Name == "userdel" {
			assertGone(t, configs...) // nothing may name the user any more
		}
		return acc.Run(ctx, c)
	})
	te.svc.reloads = nil

	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, configs...)
	if !ranUserdel(te) || len(acc.uids) != 0 {
		t.Errorf("account left: %v", acc.uids)
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok {
		t.Error("still registered")
	}
	for _, want := range []string{"reload php8.3-fpm", "reload php8.2-fpm", "reload nginx"} {
		if !slices.Contains(te.svc.reloads, want) {
			t.Errorf("reloads %q lack %q", te.svc.reloads, want)
		}
	}
	if _, err := os.Stat(filepath.Join(p.Code, "index.php")); err != nil {
		t.Errorf("the site's files were deleted: %v", err)
	}
}

func TestRemoveIsolatedKeepsEverythingWhenTheCheckFails(t *testing.T) {
	te, acc, _ := addIsolatedSite(t, AddOptions{})
	te.runner.On("nginx -t", sys.Result{}, errors.New("broken"))
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err == nil {
		t.Fatal("Remove succeeded")
	}
	for _, f := range []string{te.mgr.Layout.Vhost(isoDomain), isoPoolFile(te, "8.3"), te.rotateFile()} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s was not restored: %v", f, err)
		}
	}
	if ranUserdel(te) || len(acc.uids) != 1 {
		t.Errorf("account deleted: %v", acc.uids)
	}
}

// The account of that name is not the one made for the site.
func TestRemoveIsolatedKeepsAForeignAccount(t *testing.T) {
	te, acc, _ := addIsolatedSite(t, AddOptions{})
	acc.uids["s_a_example_com"] = 1234
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if ranUserdel(te) {
		t.Error("userdel ran")
	}
}

// userdel fails while a PHP worker is still exiting; the command works again
// although the vhost is already gone.
func TestRemoveIsolatedCanBeRepeated(t *testing.T) {
	te, acc, _ := addIsolatedSite(t, AddOptions{})
	te.runner.On("userdel s_a_example_com", sys.Result{}, errors.New("user is currently used by process 7"))
	ctx := context.Background()
	err := te.mgr.Remove(ctx, isoDomain, RemoveOptions{Yes: true})
	if err == nil || !strings.Contains(err.Error(), "meow site remove "+isoDomain) {
		t.Fatalf("err = %v", err)
	}
	te.runner.On("userdel s_a_example_com", sys.Result{}, nil)
	if err := te.mgr.Remove(ctx, isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok || len(acc.uids) != 0 {
		t.Errorf("registered=%v accounts=%v", ok, acc.uids)
	}
}

// a-example.com and a.example.com have the same cron file name.
func TestRemoveIsolatedKeepsAnotherSitesCron(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	line := "* * * * * nginx cd /var/www/a-example.com && php artisan schedule:run\n"
	writeTestFile(t, te.cronFile(), line)
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, te.cronFile()); got != line {
		t.Errorf("cron = %q", got)
	}
}

// An interrupted isolated add leaves an entry; an ordinary site added under the
// name afterwards stays an ordinary site.
func TestOrdinarySiteWithALeftoverEntry(t *testing.T) {
	te := newTestEnv(t, false)
	if err := isolation.RegistryAt(te.tmp).Put(isolation.Entry{Domain: isoDomain, ID: "0123abcd", User: "s_a_example_com", State: isolation.StateProvisioning}); err != nil {
		t.Fatal(err)
	}
	addSites(t, te, isoDomain)
	list, err := te.mgr.List()
	if err != nil || len(list) != 1 || list[0].User != "" {
		t.Fatalf("list = %+v %v", list, err)
	}
	n := len(te.runner.Lines())
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, te.pool(isoDomain))
	if !strings.Contains(te.ran(n), "userdel site_a_example_com") {
		t.Errorf("ran %s", te.ran(n))
	}
}

func TestFixIsolated(t *testing.T) {
	te, _, p := addIsolatedSite(t, AddOptions{PHP: "8.2"})
	writeTestFile(t, p.PHPIni, "memory_limit = 384M\nopen_basedir = /\n")
	before := readFile(t, isoPoolFile(te, "8.2"))
	n := len(te.runner.Lines())
	te.svc.reloads = nil

	var asked []Entry
	err := te.mgr.Fix(context.Background(), isoDomain, FixOptions{Confirm: func(e []Entry) (bool, error) {
		asked = e
		return true, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0].User != "s_a_example_com" || asked[0].Root != p.Code {
		t.Errorf("asked about %+v", asked)
	}
	pool := readFile(t, isoPoolFile(te, "8.2"))
	if want := before + "php_admin_value[memory_limit] = 384M\n"; pool != want {
		t.Errorf("pool =\n%s\nwant:\n%s", pool, want)
	}
	lines := te.runner.Lines()[n:]
	if !slices.Contains(lines, "chown -R s_a_example_com:meow-web "+p.Code) {
		t.Errorf("no repair: %q", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "root:nginx") || strings.Contains(l, ":nginx ") || strings.HasPrefix(l, "chmod -R") {
			t.Errorf("ordinary permissions applied: %q", l)
		}
	}
	if !slices.Equal(te.svc.reloads, []string{"reload php8.2-fpm"}) {
		t.Errorf("reloads = %q", te.svc.reloads)
	}
}

func TestFixIsolatedRollsBackABadPool(t *testing.T) {
	te, _, p := addIsolatedSite(t, AddOptions{})
	writeTestFile(t, p.PHPIni, "memory_limit = lots\n")
	before := readFile(t, isoPoolFile(te, "8.3"))
	te.runner.On("php-fpm8.3 -t", sys.Result{}, errors.New("invalid value"))
	if err := te.mgr.Fix(context.Background(), isoDomain, FixOptions{Yes: true}); err == nil {
		t.Fatal("Fix succeeded")
	}
	if got := readFile(t, isoPoolFile(te, "8.3")); got != before {
		t.Errorf("pool =\n%s", got)
	}
}

func TestFixIsolatedStatic(t *testing.T) {
	te, _, p := addIsolatedSite(t, AddOptions{Type: "static"})
	n := len(te.runner.Lines())
	if err := te.mgr.Fix(context.Background(), "", FixOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, isoPoolFile(te, "8.3"))
	if !slices.Contains(te.runner.Lines()[n:], "chown -R s_a_example_com:meow-web "+p.Code) {
		t.Errorf("no repair: %q", te.runner.Lines()[n:])
	}
}

// Fixing all sites treats each kind its own way, and never lets the ordinary
// reset reach into an isolated tree.
func TestFixAllMixedSites(t *testing.T) {
	te, _, p := addIsolatedSite(t, AddOptions{})
	ctx := context.Background()
	addSites(t, te, "plain.example.com")
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "inside.example.com", Root: p.Code}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "above.example.com", Root: isolation.Home(te.tmp)}); err != nil {
		t.Fatal(err)
	}
	n := len(te.runner.Lines())
	if err := te.mgr.Fix(ctx, "", FixOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	ran := te.ran(n)
	plain := filepath.Join(te.mgr.GetRoot(), "plain.example.com")
	for _, want := range []string{"chown -R root:nginx " + plain + "\n", "chown -R site_plain_example_com:nginx " + plain} {
		if !strings.Contains(ran+"\n", want) {
			t.Errorf("ordinary fix lacks %q:\n%s", want, ran)
		}
	}
	for _, bad := range []string{
		"root:nginx " + p.Code, "site_inside_example_com", "root:nginx " + isolation.Home(te.tmp) + "\n", "site_above_example_com",
	} {
		if strings.Contains(ran+"\n", bad) {
			t.Errorf("reached an isolated tree with %q:\n%s", bad, ran)
		}
	}
}

func TestListShowsTheUserOfIsolatedSites(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	addSites(t, te, "plain.example.com")
	list, err := te.mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	users := map[string]string{}
	for _, e := range list {
		users[e.Domain] = e.User
	}
	if users[isoDomain] != "s_a_example_com" || users["plain.example.com"] != "" || len(users) != 2 {
		t.Errorf("users = %v", users)
	}
}

// An ordinary site must neither adopt the account of an isolated site nor keep
// its own because of one that runs as someone else.
func TestOrdinaryUsersAndIsolatedAccounts(t *testing.T) {
	ctx := context.Background()

	t.Run("name is taken", func(t *testing.T) {
		// site_ names are the ordinary sites', so an isolated site cannot take
		// the one b.example.com will want.
		te := newTestEnv(t, false)
		enableIsolation(t, te)
		_, err := te.mgr.Add(ctx, AddOptions{Domain: isoDomain, Isolated: true, User: "site_b_example_com"})
		if err == nil || !strings.Contains(err.Error(), "invalid user name") {
			t.Fatalf("err = %v", err)
		}
		addSites(t, te, "b.example.com")
		if got := poolUser(t, te.pool("b.example.com")); got != "site_b_example_com" {
			t.Errorf("user = %q", got)
		}
	})

	t.Run("name is not in use", func(t *testing.T) {
		te, _, _ := addIsolatedSite(t, AddOptions{})
		addSites(t, te, "a-example.com")
		if got := poolUser(t, te.pool("a-example.com")); got != "site_a_example_com" {
			t.Fatalf("user = %q", got)
		}
		n := len(te.runner.Lines())
		if err := te.mgr.Remove(ctx, "a-example.com", RemoveOptions{Yes: true}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(te.ran(n), "userdel site_a_example_com") {
			t.Errorf("ran %s", te.ran(n))
		}
	})
}

// "meow php remove --force" leaves the pool files behind, and installing the
// version again must not find a pool of a deleted user.
func TestRemoveIsolatedDeletesPoolsOfUninstalledPHP(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	left := []string{
		filepath.Join(te.tmp, "etc/php/8.1/fpm/pool.d/meow-"+isoDomain+".conf"),
		filepath.Join(te.tmp, "etc/opt/remi/php80/php-fpm.d/meow-"+isoDomain+".conf"),
	}
	for _, f := range left {
		writeTestFile(t, f, "[meow-a.example.com]\nuser = s_a_example_com\n")
	}
	te.svc.reloads = nil
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, left...)
	if !slices.Equal(te.svc.reloads, []string{"reload php8.3-fpm", "reload nginx"}) {
		t.Errorf("reloads = %q", te.svc.reloads)
	}
}

type stubAccounts struct {
	inner       isolation.Accounts
	provisioned int
	removed     int
}

func (s *stubAccounts) Provision(ctx context.Context, domain, wantUser string) (isolation.Entry, isolation.Paths, error) {
	s.provisioned++
	return s.inner.Provision(ctx, domain, wantUser)
}

func (s *stubAccounts) Remove(ctx context.Context, domain string) error {
	s.removed++
	return s.inner.Remove(ctx, domain)
}

func TestPrepareLeavesActiveSiteWithoutVhostOrPool(t *testing.T) {
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)

	e, p, err := te.mgr.Prepare(context.Background(), isoDomain, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if e.State != isolation.StateActive {
		t.Errorf("State = %q, want %q", e.State, isolation.StateActive)
	}
	if _, ok := acc.uids[e.User]; !ok {
		t.Errorf("user %s not created", e.User)
	}
	got, ok, err := isolation.RegistryAt(te.tmp).Get(isoDomain)
	if err != nil || !ok || got.State != isolation.StateActive {
		t.Errorf("registry = (%+v, %v, %v), want active", got, ok, err)
	}
	entries, err := os.ReadDir(p.Code)
	if err != nil || len(entries) != 0 {
		t.Errorf("public_html = (%v, %v), want empty", entries, err)
	}
	if _, err := os.Lstat(p.PHPIni); err != nil {
		t.Errorf("php.ini missing: %v", err)
	}
	if body := readFile(t, te.rotateFile()); !strings.Contains(body, e.User) {
		t.Errorf("logrotate missing user %s:\n%s", e.User, body)
	}
	assertGone(t,
		te.mgr.Layout.Vhost(isoDomain),
		IsolatedPoolFile(te.mgr.poolDir("8.2"), isoDomain),
	)
}

func TestPrepareUndoOnLogrotateFailure(t *testing.T) {
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)

	// Block /etc/logrotate.d with a regular file so writing logrotate fails.
	writeTestFile(t, filepath.Join(te.tmp, "etc/logrotate.d"), "not a dir")

	if _, _, err := te.mgr.Prepare(context.Background(), isoDomain, ""); err == nil {
		t.Fatal("expected Prepare to fail when logrotate dir is a file")
	}
	if _, ok, err := isolation.RegistryAt(te.tmp).Get(isoDomain); err != nil || ok {
		t.Errorf("registry entry left behind: ok=%v err=%v", ok, err)
	}
	if len(acc.uids) != 0 {
		t.Errorf("users left behind: %v", acc.uids)
	}
}

func TestReleaseRemovesPanelCronAndWorksWithoutVhost(t *testing.T) {
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)

	e, _, err := te.mgr.Prepare(context.Background(), isoDomain, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	panelCron := filepath.Join(te.tmp, "etc/cron.d/lemp-a_example_com")
	writeTestFile(t, panelCron, "* * * * * "+e.User+" /usr/bin/php\n")

	if err := te.mgr.Release(context.Background(), isoDomain); err != nil {
		t.Fatalf("Release: %v", err)
	}
	assertGone(t, te.rotateFile(), panelCron)
	if _, ok := acc.uids[e.User]; ok {
		t.Errorf("user %s still exists", e.User)
	}
	if _, ok, err := isolation.RegistryAt(te.tmp).Get(isoDomain); err != nil || ok {
		t.Errorf("registry entry still exists: ok=%v err=%v", ok, err)
	}
	if err := te.mgr.Release(context.Background(), "unknown.example.com"); err != nil {
		t.Errorf("Release unknown domain: %v", err)
	}
}

func TestAddUsesCustomAccounts(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	stub := &stubAccounts{inner: te.mgr.Provisioner()}
	te.mgr.Accounts = stub

	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Isolated: true}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if stub.provisioned != 1 {
		t.Errorf("provisioned = %d, want 1", stub.provisioned)
	}
}
