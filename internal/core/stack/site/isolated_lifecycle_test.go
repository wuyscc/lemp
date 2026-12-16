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
	"meow/internal/core/resolver"
	"meow/internal/core/stack/db"
	"meow/internal/core/sys"
)

// addIsolatedSite sets up an enabled host with one isolated site.
func addIsolatedSite(t *testing.T, opts AddOptions) (*testEnv, *accounts, isolation.Paths) {
	t.Helper()
	te := newTestEnv(t, false)
	acc := enableIsolation(t, te)
	opts.Domain = isoDomain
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
    su s_a_example_com_e6d88828f9 s_a_example_com_e6d88828f9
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

func TestAddIsolatedReloadsFail2ban(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	if slices.Contains(te.runner.Lines(), "fail2ban-client reload") {
		t.Error("reloaded fail2ban without the drop-in")
	}

	te = newTestEnv(t, false)
	enableIsolation(t, te)
	writeTestFile(t, filepath.Join(te.tmp, "etc/fail2ban/jail.d/meow-isolation.local"), "x\n")
	te.runner.On("fail2ban-client reload", sys.Result{}, errors.New("not running"))
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, Type: "static"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(te.runner.Lines(), "fail2ban-client reload") {
		t.Errorf("fail2ban not reloaded: %q", te.runner.Lines())
	}
}

func TestFailedApplicationDropsDatabaseForItsCreation(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	database := &fakeDB{}
	te.mgr.Env.DB.Engine = "mariadb"
	te.mgr.DB = database
	const key = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	hookErr := errors.New("application setup failed")
	_, err := te.mgr.Add(t.Context(), AddOptions{
		Domain: isoDomain, Type: "wordpress", DB: true, PanelCreationKey: key,
		AppHook: func(context.Context, Site) error { return hookErr },
	})
	if !errors.Is(err, hookErr) || !slices.Equal(database.dropped, []string{isoDomain + "/" + key}) {
		t.Fatalf("database cleanup = %v, error = %v", database.dropped, err)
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
	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain, AppHook: hook}); err == nil {
		t.Fatal("Add succeeded")
	}
	assertGone(t, te.rotateFile())
}

func TestRemoveIsolated(t *testing.T) {
	te, acc, p := addIsolatedSite(t, AddOptions{})
	// a pool left on another version
	writeTestFile(t, isoPoolFile(te, "8.2"), "[meow-a.example.com]\nuser = s_a_example_com_e6d88828f9\n")
	writeTestFile(t, te.cronFile(), "* * * * * s_a_example_com_e6d88828f9 cd "+p.Code+" && php artisan schedule:run\n")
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
	acc.uids["s_a_example_com_e6d88828f9"] = 1234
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
	te.runner.On("userdel s_a_example_com_e6d88828f9", sys.Result{}, errors.New("user is currently used by process 7"))
	ctx := context.Background()
	err := te.mgr.Remove(ctx, isoDomain, RemoveOptions{Yes: true})
	if err == nil || !strings.Contains(err.Error(), "meow site remove "+isoDomain) {
		t.Fatalf("err = %v", err)
	}
	te.runner.On("userdel s_a_example_com_e6d88828f9", sys.Result{}, nil)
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
	if len(asked) != 1 || asked[0].User != "s_a_example_com_e6d88828f9" || asked[0].Root != p.Code {
		t.Errorf("asked about %+v", asked)
	}
	pool := readFile(t, isoPoolFile(te, "8.2"))
	if want := before + "php_admin_value[memory_limit] = 384M\n"; pool != want {
		t.Errorf("pool =\n%s\nwant:\n%s", pool, want)
	}
	lines := te.runner.Lines()[n:]
	if !slices.Contains(lines, "chown -R s_a_example_com_e6d88828f9:meow-web "+p.Code) {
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

func TestFixIsolatedPreservesPanelPoolTuning(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "explicit overrides"
		if legacy {
			name = "legacy flattened overrides"
		}
		t.Run(name, func(t *testing.T) {
			te, _, paths := addIsolatedSite(t, AddOptions{PHP: "8.2"})
			e, _, err := isolation.RegistryAt(te.tmp).Get(isoDomain)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, paths.PHPIni, "memory_limit = 128M\nupload_max_filesize = 64M\ndate.timezone = UTC\ndisplay_errors = On\n")
			body, _, err := te.mgr.serving(e, paths, "php", "8.2").Pool(&PoolTuning{
				PM: "dynamic", MaxChildren: 12, Ini: []PoolIni{{Key: "memory_limit", Value: "256M"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			vhost := te.mgr.Layout.Vhost(isoDomain)
			writeTestFile(t, vhost, MarkUserEdited(readFile(t, vhost)))
			if legacy {
				body = strings.Replace(body, panelPoolHeader+"\n"+panelPoolOverride+"memory_limit = 256M", defaultPoolHeader, 1)
				body += "php_admin_value[open_basedir] = /tmp\nphp_admin_value[max_input_vars] = 900000\n"
			} else {
				body = strings.Replace(body, "[meow-"+isoDomain+"]", panelPoolOverride+"open_basedir = /tmp\n"+panelPoolOverride+"max_input_vars = 900000\n[meow-"+isoDomain+"]", 1)
			}
			pool := isoPoolFile(te, "8.2")
			writeTestFile(t, pool, body)
			writeTestFile(t, paths.PHPIni, "memory_limit = 192M\nupload_max_filesize = 96M\ndate.timezone = Asia/Tokyo\nmax_input_time = 42\n")

			if err := te.mgr.Fix(context.Background(), isoDomain, FixOptions{Yes: true}); err != nil {
				t.Fatal(err)
			}
			got := readFile(t, pool)
			uploadMax := "96M"
			if legacy {
				uploadMax = "64M" // The old pool did not record the setting's source.
			}
			for _, want := range []string{
				panelPoolOverride + "memory_limit = 256M",
				"pm = dynamic",
				"pm.max_children = 12",
				"php_admin_value[memory_limit] = 256M",
				"php_admin_value[upload_max_filesize] = " + uploadMax,
				"php_admin_value[date.timezone] = Asia/Tokyo",
				"php_admin_value[max_input_time] = 42",
			} {
				if !strings.Contains(got, want+"\n") {
					t.Errorf("pool missing %q:\n%s", want, got)
				}
			}
			var basedirs []string
			for line := range strings.SplitSeq(got, "\n") {
				if value, ok := strings.CutPrefix(line, "php_admin_value[open_basedir] = "); ok {
					basedirs = append(basedirs, value)
				}
			}
			wantBasedir := paths.Code + "/:" + paths.Tmp + "/:" + paths.Sessions + "/"
			if !slices.Equal(basedirs, []string{wantBasedir}) {
				t.Errorf("open_basedir values = %q, want exactly %q", basedirs, wantBasedir)
			}
			for _, stale := range []string{"display_errors", "= 192M", panelPoolOverride + "open_basedir", "max_input_vars"} {
				if strings.Contains(got, stale) {
					t.Errorf("pool kept %q:\n%s", stale, got)
				}
			}
		})
	}
}

func TestFixIsolatedStatic(t *testing.T) {
	te, _, p := addIsolatedSite(t, AddOptions{Type: "static"})
	n := len(te.runner.Lines())
	if err := te.mgr.Fix(context.Background(), "", FixOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, isoPoolFile(te, "8.3"))
	if !slices.Contains(te.runner.Lines()[n:], "chown -R s_a_example_com_e6d88828f9:meow-web "+p.Code) {
		t.Errorf("no repair: %q", te.runner.Lines()[n:])
	}
}

func TestListShowsTheUserOfIsolatedSites(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	list, err := te.mgr.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Domain != isoDomain || list[0].User != "s_a_example_com_e6d88828f9" {
		t.Errorf("list = %+v", list)
	}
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
		writeTestFile(t, f, "[meow-a.example.com]\nuser = s_a_example_com_e6d88828f9\n")
	}
	te.svc.reloads = nil
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, left...)
	if !slices.Equal(te.svc.reloads, []string{"reload nginx", "reload php8.3-fpm"}) {
		t.Errorf("reloads = %q", te.svc.reloads)
	}
}

type stubAccounts struct {
	inner       isolation.Accounts
	provisioned int
	removed     int
}

func (s *stubAccounts) ProvisionForCreation(ctx context.Context, domain, wantUser, key string) (isolation.Entry, isolation.Paths, error) {
	s.provisioned++
	return s.inner.ProvisionForCreation(ctx, domain, wantUser, key)
}

func (s *stubAccounts) Retire(ctx context.Context, domain, id string, deleteFiles bool) error {
	s.removed++
	return s.inner.Retire(ctx, domain, id, deleteFiles)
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

	if _, err := te.mgr.Retire(context.Background(), isoDomain, Retirement{}); err != nil {
		t.Fatalf("Release: %v", err)
	}
	assertGone(t, te.rotateFile(), panelCron)
	if _, ok := acc.uids[e.User]; ok {
		t.Errorf("user %s still exists", e.User)
	}
	if _, ok, err := isolation.RegistryAt(te.tmp).Get(isoDomain); err != nil || ok {
		t.Errorf("registry entry still exists: ok=%v err=%v", ok, err)
	}
	if _, err := te.mgr.Retire(context.Background(), "unknown.example.com", Retirement{}); err != nil {
		t.Errorf("Release unknown domain: %v", err)
	}
}

func TestRetireRejectsIdentityRuleViolations(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	id := "01234567"
	for _, tc := range []struct {
		name string
		opts Retirement
		want string
	}{
		{"bad host id", Retirement{HostID: "nope"}, "invalid site identity"},
		{"creation key with files", Retirement{CreationKey: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", DeleteFiles: true}, "invalid creation cleanup"},
		{"creation key with host id", Retirement{CreationKey: "ABCDEFGHIJKLMNOPQRSTUVWXYZ", HostID: id}, "invalid creation cleanup"},
		{"panel files without identity", Retirement{Panel: true, DeleteFiles: true}, "file deletion requires a site identity"},
		{"panel database without identity", Retirement{Panel: true, DeleteDatabase: true}, "database deletion requires a site identity"},
	} {
		_, err := te.mgr.Retire(context.Background(), isoDomain, tc.opts)
		var invalid *InvalidRetirementError
		if !errors.As(err, &invalid) || invalid.Message != tc.want {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if err := (Retirement{Panel: true, HostID: id, DeleteFiles: true, DeleteDatabase: true}).Validate(); err != nil {
		t.Errorf("pinned panel request: %v", err)
	}
	if err := (Retirement{DeleteFiles: true}).Validate(); err != nil {
		t.Errorf("CLI-style request: %v", err)
	}
}

func TestAddUsesCustomAccounts(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	stub := &stubAccounts{inner: te.mgr.Provisioner()}
	te.mgr.Accounts = stub

	if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: isoDomain}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if stub.provisioned != 1 {
		t.Errorf("provisioned = %d, want 1", stub.provisioned)
	}
}

func TestAddNamesWWWOnlyWhenItResolves(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resolver resolver.Resolver
		www      *bool
		panel    bool
		want     bool
	}{
		{"auto, www resolves", resolver.AllResolve(), nil, false, true},
		{"auto, no www record", resolver.Static(isoDomain), nil, false, false},
		{"auto, no www record, panel install", resolver.Static(isoDomain), nil, true, false},
		{"--www without a record", resolver.Static(isoDomain), new(true), false, true},
		{"--no-www with a record", resolver.AllResolve(), new(false), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t, false)
			enableIsolation(t, te)
			te.mgr.Resolver = tc.resolver
			opts := AddOptions{Domain: isoDomain, WWW: tc.www}
			if tc.panel {
				opts.PanelCreationKey = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			}
			res, err := te.mgr.Add(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			v := Parse(readFile(t, res.Vhost))
			if v.HasName("www."+isoDomain) != tc.want || !v.HasName(isoDomain) {
				t.Fatalf("server_name %v, want www=%v", v.Names, tc.want)
			}
		})
	}
}

func TestRemoveWithDatabaseDropsItAfterTheSite(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	entry, _, _ := isolation.RegistryAt(te.tmp).Get(isoDomain)
	database := &fakeDB{}
	te.mgr.DB = database

	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if len(database.dropped) != 0 {
		t.Fatalf("dropped without the option: %q", database.dropped)
	}

	te, _, _ = addIsolatedSite(t, AddOptions{})
	entry, _, _ = isolation.RegistryAt(te.tmp).Get(isoDomain)
	te.mgr.DB = database
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true, DeleteDatabase: true}); err != nil {
		t.Fatal(err)
	}
	// A CLI site's credentials are saved under its registry entry ID.
	if want := []string{isoDomain + "/" + entry.ID}; !slices.Equal(database.dropped, want) {
		t.Errorf("dropped %q, want %q", database.dropped, want)
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok {
		t.Error("site still registered")
	}
	if !strings.Contains(te.out.String(), "Dropped database shop_db and user shop_user") {
		t.Errorf("output lacks the drop:\n%s", te.out.String())
	}
}

func TestRemoveKeepsTheSiteRemovedWhenTheDatabaseDropFails(t *testing.T) {
	te, acc, _ := addIsolatedSite(t, AddOptions{})
	te.mgr.DB = &fakeDB{dropErr: db.ErrNotManaged}
	err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true, DeleteDatabase: true})
	var kept *DatabaseKeptError
	if !errors.As(err, &kept) || kept.Name != "shop_db" || kept.User != "shop_user" || !errors.Is(err, db.ErrNotManaged) {
		t.Fatalf("Remove = %v", err)
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok || len(acc.uids) != 0 {
		t.Error("a failed drop undid the removal")
	}
}

func TestRetireWithDatabaseUsesThePanelCreationKey(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	e, _, _, err := te.mgr.PrepareForCreation(context.Background(), isoDomain, "", "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err != nil {
		t.Fatal(err)
	}
	database := &fakeDB{}
	te.mgr.DB = database

	retired, err := te.mgr.Retire(context.Background(), isoDomain, Retirement{DeleteDatabase: true})
	if err != nil {
		t.Fatal(err)
	}
	if retired.Database == nil || *retired.Database != (db.Provisioned{Name: "shop_db", User: "shop_user"}) || retired.DatabaseKept != nil {
		t.Errorf("retired = %+v", retired)
	}
	if want := []string{isoDomain + "/" + e.CreationKey}; !slices.Equal(database.dropped, want) {
		t.Errorf("dropped %q, want %q", database.dropped, want)
	}
}

func TestRetireWithoutADatabaseReportsNone(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	te.mgr.DB = &fakeDB{missing: true}
	retired, err := te.mgr.Retire(context.Background(), isoDomain, Retirement{DeleteDatabase: true})
	if err != nil || retired.Database != nil || retired.DatabaseKept != nil {
		t.Fatalf("Retire = %+v, %v", retired, err)
	}
}

func TestRetireDoesNotDropWhenTheSiteStays(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	database := &fakeDB{}
	te.mgr.DB = database
	_, err := te.mgr.Retire(context.Background(), isoDomain, Retirement{HostID: "01234567", DeleteDatabase: true})
	if !errors.Is(err, ErrSiteIdentityChanged) || len(database.dropped) != 0 {
		t.Fatalf("Retire = %v, dropped %q", err, database.dropped)
	}
}
