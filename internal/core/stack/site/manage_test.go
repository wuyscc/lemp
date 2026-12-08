package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

type fakeDistro struct {
	selinux []string
}

func (d *fakeDistro) PHPSock(ver string) string { return "/run/php/php" + ver + "-fpm.sock" }
func (d *fakeDistro) SELinuxPath(_ context.Context, dir, typ string) error {
	if typ == "" {
		d.selinux = append(d.selinux, dir)
	} else {
		d.selinux = append(d.selinux, dir+" "+typ)
	}
	return nil
}
func (d *fakeDistro) NginxFixLabels(_ context.Context) error { return nil }
func (d *fakeDistro) PHPFPMBin(ver string) string            { return "php-fpm" + ver }
func (d *fakeDistro) PHPFPMService(ver string) string        { return "php" + ver + "-fpm" }
func (d *fakeDistro) PHPPoolFile(ver string) string {
	return "/etc/php/" + ver + "/fpm/pool.d/www.conf"
}
func (d *fakeDistro) PHPIniDir(ver string) string { return "/etc/php/" + ver + "/fpm/conf.d" }

type fakeSvc struct {
	reloads  []string
	onReload func(svc string)
}

func (s *fakeSvc) Reload(_ context.Context, svc string) error {
	s.reloads = append(s.reloads, "reload "+svc)
	if s.onReload != nil {
		s.onReload(svc)
	}
	return nil
}
func (s *fakeSvc) Restart(_ context.Context, svc string) error {
	s.reloads = append(s.reloads, "restart "+svc)
	return nil
}

type fakePMA struct {
	installed  bool
	defaultPHP string
	snippets   string
}

func (p *fakePMA) Installed() bool { return p.installed }
func (p *fakePMA) EnsureSnippet(phpVer string) (string, error) {
	name := "pma.conf"
	if phpVer != "" && phpVer != p.defaultPHP {
		name = "pma-" + phpVer + ".conf"
	}
	return filepath.Join(p.snippets, name), nil
}

type fakeDB struct {
	calls []string
}

func (f *fakeDB) Provision(_ context.Context, name string) (db.Provisioned, error) {
	f.calls = append(f.calls, name)
	short := nonAlnumRe.ReplaceAllString(strings.ToLower(name), "_")
	if len(short) > db.MaxIdent {
		short = short[:db.MaxIdent]
	}
	return db.Provisioned{Name: short, User: short, Pass: "pass1234"}, nil
}

type testEnv struct {
	t      *testing.T
	tmp    string
	runner *sys.Fake
	distro *fakeDistro
	svc    *fakeSvc
	pma    *fakePMA
	out    bytes.Buffer
	errOut bytes.Buffer
	mgr    *Manager
}

func newTestEnv(t *testing.T, dryRun bool) *testEnv {
	t.Helper()
	tmp := t.TempDir()
	runner := sys.NewFake()
	d := &fakeDistro{}
	sv := &fakeSvc{}
	te := &testEnv{
		t:      t,
		tmp:    tmp,
		runner: runner,
		distro: d,
		svc:    sv,
	}
	u := ui.New(ui.Options{
		Out:    &te.out,
		Err:    &te.errOut,
		Runner: runner,
		DryRun: dryRun,
	})
	lay := nginx.At(tmp)
	if err := os.MkdirAll(lay.VhostDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	st := state.Store{
		Root:         tmp,
		SitesRootEnv: filepath.Join(tmp, "www"),
	}
	tx := txn.New(runner, u, d, sv)
	env := state.Env{
		Family:    "debian",
		WebUser:   "nginx",
		SitesRoot: filepath.Join(tmp, "www"),
		PHP: []state.PHP{
			{Ver: "8.3", FPMService: "php8.3-fpm", IniDir: filepath.Join(tmp, "etc/php/8.3/fpm/conf.d")},
			{Ver: "8.2", FPMService: "php8.2-fpm", IniDir: filepath.Join(tmp, "etc/php/8.2/fpm/conf.d")},
		},
	}
	te.pma = &fakePMA{defaultPHP: "8.3", snippets: lay.Snippets()}
	te.mgr = &Manager{
		Runner: runner,
		UI:     u,
		Distro: d,
		Layout: lay,
		State:  st,
		Txn:    tx,
		Env:    env,
		PHPCfg: php.Cfg{
			Ini:    php.Ini{D: d, Root: tmp},
			Layout: lay,
			Txn:    tx,
		},
		PMA: te.pma,
	}
	return te
}

func TestValidDomainAndRoot(t *testing.T) {
	for _, good := range []string{"example.com", "a.b.example.com", "my-site1.org"} {
		if !ValidDomain(good) {
			t.Errorf("ValidDomain(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "bad_domain", "Example.com", "localhost", "-a.com", "a-.com", "a.123"} {
		if ValidDomain(bad) {
			t.Errorf("ValidDomain(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"/var/www", "/srv/sites/app1", "/etc2/www", "/opt/apps"} {
		if !ValidRoot(good) {
			t.Errorf("ValidRoot(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "relative/path", "/", "///", "/etc", "/etc/x", "/root", "/root/a", "/usr/share/x", "/opt/meow-lemp", "/opt/meow-lemp/y", "/a/../b", "/with space"} {
		if ValidRoot(bad) {
			t.Errorf("ValidRoot(%q) = true, want false", bad)
		}
	}
}

func TestAddRejections(t *testing.T) {
	te := newTestEnv(t, false)
	ctx := context.Background()

	cases := []struct {
		name string
		opts AddOptions
	}{
		{"invalid domain", AddOptions{Domain: "bad_domain"}},
		{"unknown type", AddOptions{Domain: "a.example.com", Type: "nope"}},
		{"php not installed", AddOptions{Domain: "a.example.com", PHP: "7.4"}},
		{"--db without db", AddOptions{Domain: "a.example.com", DB: true}},
		{"--pma without pma", AddOptions{Domain: "a.example.com", PMA: true}},
	}
	for _, tc := range cases {
		if _, err := te.mgr.Add(ctx, tc.opts); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
	for _, badRoot := range []string{"relative/path", "/etc/x", "/root", "/usr/share/x", "/opt/meow-lemp/y", "/", "/a/../b", "/with space"} {
		if _, err := te.mgr.Add(ctx, AddOptions{Domain: "r.example.com", Root: badRoot}); err == nil {
			t.Errorf("--root %q: expected error, got nil", badRoot)
		}
	}
	ents, err := os.ReadDir(te.mgr.Layout.VhostDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("expected no vhosts written on rejection, got %d", len(ents))
	}
}

func TestAddLifecycleListRemove(t *testing.T) {
	te := newTestEnv(t, false)
	ctx := context.Background()

	// 1. Add PHP site (upper-case domain is lowercased)
	res, err := te.mgr.Add(ctx, AddOptions{Domain: "A.Example.com"})
	if err != nil {
		t.Fatalf("Add php site: %v", err)
	}
	conf := te.mgr.Layout.Vhost("a.example.com")
	if res.Vhost != conf {
		t.Fatalf("Vhost = %q, want %q", res.Vhost, conf)
	}
	raw, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	sraw := string(raw)
	if !strings.HasPrefix(sraw, "# meow-lemp: type=php php=8.3\n") {
		t.Errorf("unexpected vhost header:\n%s", sraw)
	}
	if !strings.Contains(sraw, "unix:/run/php/php8.3-fpm-a.example.com.sock") {
		t.Errorf("missing per-site php socket in vhost:\n%s", sraw)
	}
	poolPath := filepath.Join(te.tmp, "etc/php/8.3/fpm/pool.d/a.example.com.conf")
	if _, err := os.Stat(poolPath); err != nil {
		t.Errorf("per-site php-fpm pool missing: %v", err)
	}
	if !strings.Contains(sraw, "include "+te.mgr.Layout.PHPSnippet()+";") {
		t.Errorf("missing php snippet include in vhost:\n%s", sraw)
	}
	if _, err := os.Stat(te.mgr.Layout.PHPSnippet()); err != nil {
		t.Errorf("php snippet not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "www/a.example.com/public/index.php")); err != nil {
		t.Errorf("placeholder index.php missing: %v", err)
	}
	wantReloads := []string{"reload php8.3-fpm", "reload nginx"}
	if !slices.Equal(te.svc.reloads, wantReloads) {
		t.Errorf("reloads = %v, want %v", te.svc.reloads, wantReloads)
	}

	// Duplicate add rejected
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "a.example.com"}); err == nil {
		t.Errorf("duplicate add should fail")
	}

	// 2. Static site on PHP 8.2
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "s.example.com", Type: "static", PHP: "8.2"}); err != nil {
		t.Fatalf("Add static site: %v", err)
	}
	sConf, err := os.ReadFile(te.mgr.Layout.Vhost("s.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sConf), "fastcgi") {
		t.Errorf("static vhost should not contain fastcgi")
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "www/s.example.com/public/index.html")); err != nil {
		t.Errorf("static index.html missing: %v", err)
	}

	// 3. AppHook for wordpress (with writable wp-content)
	var hookSite Site
	if _, err := te.mgr.Add(ctx, AddOptions{
		Domain: "w.example.com",
		Type:   "wordpress",
		AppHook: func(_ context.Context, s Site) error {
			hookSite = s
			return os.WriteFile(filepath.Join(s.Base, "hook.txt"), []byte("hook "+s.Domain+" "+s.DocRoot+" "+s.PHP), 0o644)
		},
	}); err != nil {
		t.Fatalf("Add wordpress site: %v", err)
	}
	if hookSite.Domain != "w.example.com" || hookSite.PHP != "8.3" {
		t.Errorf("unexpected hook Site: %+v", hookSite)
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "www/w.example.com/public/index.php")); !os.IsNotExist(err) {
		t.Errorf("expected no placeholder index.php when AppHook is set")
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "www/w.example.com/wp-content")); err != nil {
		t.Errorf("expected wp-content writable dir created: %v", err)
	}

	// 4. --pma
	te.pma.installed = true
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "p.example.com", PMA: true}); err != nil {
		t.Fatalf("Add --pma site: %v", err)
	}
	pConf, err := os.ReadFile(te.mgr.Layout.Vhost("p.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pConf), "snippets/pma.conf;") {
		t.Errorf("expected snippets/pma.conf include in vhost:\n%s", string(pConf))
	}

	// 5. nginx -t failure rolls back vhost
	te.runner.On("nginx -t", sys.Result{Stderr: []byte("bad config")}, errors.New("exit 1"))
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "bad.example.com"}); err == nil {
		t.Fatalf("expected Add to fail when nginx -t fails")
	}
	if _, err := os.Stat(te.mgr.Layout.Vhost("bad.example.com")); !os.IsNotExist(err) {
		t.Errorf("expected bad.example.com.conf rolled back")
	}
	te.runner.On("nginx -t", sys.Result{}, nil)

	// 6. List
	entries, err := te.mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("List count = %d, want 4: %+v", len(entries), entries)
	}
	var sEntry Entry
	for _, e := range entries {
		if e.Domain == "s.example.com" {
			sEntry = e
		}
	}
	if sEntry.Type != "static" || sEntry.PHP != "8.2" || sEntry.Root != filepath.Join(te.tmp, "www/s.example.com") {
		t.Errorf("unexpected s.example.com entry: %+v", sEntry)
	}

	// 7. Remove: foreign refused, declined kept, accepted removes vhost only
	foreign := te.mgr.Layout.Vhost("foreign.example.com")
	if err := os.WriteFile(foreign, []byte("# foreign\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := te.mgr.Remove(ctx, "foreign.example.com", RemoveOptions{Yes: true}); err == nil {
		t.Errorf("expected foreign vhost removal to be refused")
	}

	if err := te.mgr.Remove(ctx, "a.example.com", RemoveOptions{}); !errors.Is(err, ui.ErrNoInput) {
		t.Errorf("Remove without Yes or Confirm = %v, want ui.ErrNoInput", err)
	}

	if err := te.mgr.Remove(ctx, "a.example.com", RemoveOptions{
		Confirm: func(string) (bool, error) { return false, nil },
	}); err != nil {
		t.Fatalf("declined Remove: %v", err)
	}
	if _, err := os.Stat(conf); err != nil {
		t.Errorf("vhost should remain after declined Remove")
	}

	if err := te.mgr.Remove(ctx, "a.example.com", RemoveOptions{Yes: true}); err != nil {
		t.Fatalf("accepted Remove: %v", err)
	}
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Errorf("vhost should be gone after accepted Remove")
	}
	if _, err := os.Stat(poolPath); !os.IsNotExist(err) {
		t.Errorf("php-fpm pool should be gone after accepted Remove")
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "www/a.example.com/public")); err != nil {
		t.Errorf("files should remain after Remove: %v", err)
	}
}

func TestCustomRootAndSetRoot(t *testing.T) {
	te := newTestEnv(t, false)
	ctx := context.Background()

	customBase := filepath.Join(te.tmp, "custom/r")
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "r.example.com", Root: customBase + "/"}); err != nil {
		t.Fatalf("Add with --root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(customBase, "public/index.php")); err != nil {
		t.Errorf("custom docroot missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "www/r.example.com")); !os.IsNotExist(err) {
		t.Errorf("nothing should be created under default root")
	}
	vh := te.mgr.vhosts()
	gotRoot, err := vh.Get("r.example.com", "root")
	if err != nil || gotRoot != customBase {
		t.Errorf("vhost root = %q (err=%v), want %q", gotRoot, err, customBase)
	}
	if !slices.Contains(te.distro.selinux, customBase+" httpd_sys_content_t") {
		t.Errorf("expected custom root SELinux httpd_sys_content_t, got %v", te.distro.selinux)
	}

	// SetRoot
	te.mgr.State.SitesRootEnv = ""
	if err := te.mgr.SetRoot(ctx, "/etc/www"); err == nil {
		t.Errorf("SetRoot(/etc/www) should fail")
	}
	www2 := filepath.Join(te.tmp, "www2")
	if err := te.mgr.SetRoot(ctx, www2); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if got := te.mgr.GetRoot(); got != www2 {
		t.Errorf("GetRoot() = %q, want %q", got, www2)
	}
	if _, err := os.Stat(www2); err != nil {
		t.Errorf("new default dir not created: %v", err)
	}
	te.distro.selinux = nil
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "n.example.com"}); err != nil {
		t.Fatalf("Add under new root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(www2, "n.example.com/public/index.php")); err != nil {
		t.Errorf("new site not under new default: %v", err)
	}
	wantSE := filepath.Join(www2, "n.example.com")
	if !slices.Contains(te.distro.selinux, wantSE) {
		t.Errorf("expected default SELinux call for %q, got %v", wantSE, te.distro.selinux)
	}
}

func TestFix(t *testing.T) {
	te := newTestEnv(t, false)
	ctx := context.Background()

	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "f.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "l.example.com", Type: "laravel"}); err != nil {
		t.Fatal(err)
	}
	// Panel vhost is not a site
	panelVhost := te.mgr.Layout.Vhost("pn.example.com")
	if err := os.WriteFile(panelVhost, []byte("# meow-lemp: type=panel php=-\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := te.mgr.Fix(ctx, "nope.example.com", FixOptions{Yes: true}); err == nil {
		t.Errorf("Fix unknown site should fail")
	}
	if err := te.mgr.Fix(ctx, "pn.example.com", FixOptions{Yes: true}); err == nil {
		t.Errorf("Fix panel vhost should fail")
	}

	// Declined Fix runs no chown/find
	before := len(te.runner.Calls())
	if err := te.mgr.Fix(ctx, "f.example.com", FixOptions{
		Confirm: func([]Entry) (bool, error) { return false, nil },
	}); err != nil {
		t.Fatalf("declined Fix: %v", err)
	}
	if len(te.runner.Calls()) != before {
		t.Errorf("declined Fix should not run commands")
	}

	// Accepted Fix runs chown and find on laravel (with storage and bootstrap/cache)
	before = len(te.runner.Calls())
	if err := te.mgr.Fix(ctx, "l.example.com", FixOptions{Yes: true}); err != nil {
		t.Fatalf("Fix laravel: %v", err)
	}
	lines := strings.Join(te.runner.Lines()[before:], "\n")
	if !strings.Contains(lines, "chown -R root:nginx") ||
		!strings.Contains(lines, "storage") ||
		!strings.Contains(lines, "bootstrap/cache") {
		t.Errorf("unexpected Fix commands:\n%s", lines)
	}

	// Fix all
	before = len(te.runner.Calls())
	if err := te.mgr.Fix(ctx, "", FixOptions{Yes: true}); err != nil {
		t.Fatalf("Fix all: %v", err)
	}
	lines = strings.Join(te.runner.Lines()[before:], "\n")
	if !strings.Contains(lines, "f.example.com") || !strings.Contains(lines, "l.example.com") {
		t.Errorf("Fix all should cover both sites, got:\n%s", lines)
	}
}

func TestDBCollision32Char(t *testing.T) {
	te := newTestEnv(t, false)
	ctx := context.Background()
	te.mgr.Env.DB = state.DB{Engine: "mariadb", Service: "mariadb"}

	// Two distinct domains whose sanitized 32-char prefixes are identical.
	d1 := "very-long-subdomain-prefix-12345.example.com"
	d2 := "very-long-subdomain-prefix-12345.example.org"
	sanitizedPrefix := "very_long_subdomain_prefix_12345" // 32 chars

	ownedPath := filepath.Join(te.tmp, "db-owned.json")
	if err := db.SaveOwned(ownedPath, db.Owned{
		DBs:   []string{sanitizedPrefix},
		Users: []string{sanitizedPrefix + "@localhost"},
	}); err != nil {
		t.Fatal(err)
	}
	ledger, err := db.NewLedger(ownedPath)
	if err != nil {
		t.Fatal(err)
	}
	fdb := &fakeDB{}
	te.mgr.DB = fdb
	te.mgr.DBOwned = ledger

	// Store d1 as owning sanitizedPrefix in Creds
	sealer := &secrets.Sealer{Path: filepath.Join(te.tmp, "master.key")}
	creds := &secrets.Store{Path: filepath.Join(te.tmp, "creds.enc"), Sealer: sealer}
	d1Sanitized := nonAlnumRe.ReplaceAllString(d1, "_")
	if err := creds.Set(d1Sanitized+"_db_name", sanitizedPrefix); err != nil {
		t.Fatal(err)
	}
	te.mgr.Creds = creds

	// Adding d1 should keep sanitizedPrefix (same domain)
	res1, err := te.mgr.Add(ctx, AddOptions{Domain: d1, DB: true})
	if err != nil {
		t.Fatalf("Add d1: %v", err)
	}
	if res1.Site.DBName != sanitizedPrefix {
		t.Errorf("d1 DBName = %q, want %q", res1.Site.DBName, sanitizedPrefix)
	}

	// Adding d2 should detect collision with d1 and append deterministic 4-hex suffix
	res2, err := te.mgr.Add(ctx, AddOptions{Domain: d2, DB: true})
	if err != nil {
		t.Fatalf("Add d2: %v", err)
	}
	sum := sha256.Sum256([]byte(d2))
	wantD2 := sanitizedPrefix[:27] + "_" + hex.EncodeToString(sum[:2])
	if len(res2.Site.DBName) != 32 || res2.Site.DBName != wantD2 {
		t.Errorf("d2 DBName = %q (len %d), want %q (len 32)", res2.Site.DBName, len(res2.Site.DBName), wantD2)
	}
}

func TestDryRun(t *testing.T) {
	ctx := context.Background()

	// Seed one existing site in non-dry-run first so Remove and Fix have a target.
	seed := newTestEnv(t, false)
	if _, err := seed.mgr.Add(ctx, AddOptions{Domain: "live.example.com"}); err != nil {
		t.Fatal(err)
	}
	liveConf := seed.mgr.Layout.Vhost("live.example.com")

	// Construct a dry-run Manager pointing at the same temp tree.
	var dryOut, dryErr bytes.Buffer
	dryRunner := sys.NewFake()
	dryDistro := &fakeDistro{}
	drySvc := &fakeSvc{}
	dryUI := ui.New(ui.Options{
		Out:    &dryOut,
		Err:    &dryErr,
		Runner: dryRunner,
		DryRun: true,
	})
	dryMgr := &Manager{
		Runner: dryRunner,
		UI:     dryUI,
		Distro: dryDistro,
		Layout: seed.mgr.Layout,
		State:  seed.mgr.State,
		Txn:    txn.New(dryRunner, dryUI, dryDistro, drySvc),
		Env:    seed.mgr.Env,
		PHPCfg: seed.mgr.PHPCfg,
	}

	// 1. Add (dry-run): preview printed, no vhost or docroot created.
	if _, err := dryMgr.Add(ctx, AddOptions{Domain: "dry.example.com"}); err != nil {
		t.Fatalf("dry Add: %v", err)
	}
	if _, err := os.Stat(seed.mgr.Layout.Vhost("dry.example.com")); !os.IsNotExist(err) {
		t.Errorf("dry Add should not write vhost")
	}
	if _, err := os.Stat(filepath.Join(seed.tmp, "www/dry.example.com")); !os.IsNotExist(err) {
		t.Errorf("dry Add should not create site dir")
	}

	// 2. Remove (dry-run): preview printed, existing vhost remains.
	if err := dryMgr.Remove(ctx, "live.example.com", RemoveOptions{Yes: true}); err != nil {
		t.Fatalf("dry Remove: %v", err)
	}
	if _, err := os.Stat(liveConf); err != nil {
		t.Errorf("dry Remove should keep vhost: %v", err)
	}

	// 3. SetRoot (dry-run): preview printed, dir not created, state unchanged.
	dryMgr.State.SitesRootEnv = ""
	newRoot := filepath.Join(seed.tmp, "www-dry")
	if err := dryMgr.SetRoot(ctx, newRoot); err != nil {
		t.Fatalf("dry SetRoot: %v", err)
	}
	if _, err := os.Stat(newRoot); !os.IsNotExist(err) {
		t.Errorf("dry SetRoot should not create directory")
	}
	if got := dryMgr.State.Get("sites_root"); got != "" {
		t.Errorf("dry SetRoot should not persist sites_root, got %q", got)
	}

	// 4. Fix (dry-run): preview printed, no commands executed.
	if err := dryMgr.Fix(ctx, "live.example.com", FixOptions{Yes: true}); err != nil {
		t.Fatalf("dry Fix: %v", err)
	}
	if len(dryRunner.Calls()) != 0 {
		t.Errorf("dry Fix should not execute commands, got %v", dryRunner.Lines())
	}

	out := dryOut.String()
	for _, want := range []string{
		"[dry-run] site dry.example.com:",
		"[dry-run] remove " + liveConf,
		"[dry-run] default site root -> " + newRoot,
		"[dry-run] reset owners (group nginx)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in dry-run output:\n%s", want, out)
		}
	}
}

func TestFixPermissionsCustomRootWritable(t *testing.T) {
	ctx := context.Background()

	t.Run("wordpress", func(t *testing.T) {
		te := newTestEnv(t, false)
		customBase := filepath.Join(te.tmp, "custom/wp")
		if err := os.MkdirAll(filepath.Join(customBase, "public"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := te.mgr.FixPermissions(ctx, customBase, "wordpress"); err != nil {
			t.Fatalf("FixPermissions wordpress: %v", err)
		}
		wantSE := []string{
			customBase + " httpd_sys_content_t",
			filepath.Join(customBase, "wp-content"),
		}
		if !slices.Equal(te.distro.selinux, wantSE) {
			t.Errorf("selinux = %v, want %v", te.distro.selinux, wantSE)
		}
	})

	t.Run("laravel", func(t *testing.T) {
		te := newTestEnv(t, false)
		customBase := filepath.Join(te.tmp, "custom/laravel")
		if err := os.MkdirAll(filepath.Join(customBase, "public"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := te.mgr.FixPermissions(ctx, customBase, "laravel"); err != nil {
			t.Fatalf("FixPermissions laravel: %v", err)
		}
		wantSE := []string{
			customBase + " httpd_sys_content_t",
			filepath.Join(customBase, "storage"),
			filepath.Join(customBase, "bootstrap/cache"),
		}
		if !slices.Equal(te.distro.selinux, wantSE) {
			t.Errorf("selinux = %v, want %v", te.distro.selinux, wantSE)
		}
	})
}

func TestSiteUser(t *testing.T) {
	if got := SiteUser("Example.COM"); got != "site_example_com" {
		t.Errorf("SiteUser(Example.COM) = %q, want site_example_com", got)
	}
	if got := SiteUser("a-b.example.com"); got != "site_a_b_example_com" {
		t.Errorf("SiteUser(a-b.example.com) = %q, want site_a_b_example_com", got)
	}

	d1 := "very-long-domain-prefix-one.example.com"
	d2 := "very-long-domain-prefix-two.example.com"
	u1 := SiteUser(d1)
	u2 := SiteUser(d2)
	if len(u1) > 32 || len(u2) > 32 {
		t.Fatalf("SiteUser exceeded 32 chars: %q (%d), %q (%d)", u1, len(u1), u2, len(u2))
	}
	if u1 == u2 {
		t.Errorf("long domains collided: both produced %q", u1)
	}
	if u1 != SiteUser(d1) {
		t.Errorf("SiteUser is not deterministic: %q != %q", u1, SiteUser(d1))
	}
}

func TestPoolIsolationAndOwnership(t *testing.T) {
	te := newTestEnv(t, false)
	ctx := context.Background()
	domain := "iso.example.com"
	user := SiteUser(domain)

	// Simulate missing system user so useradd is invoked.
	te.runner.On("id "+user, sys.Result{}, errors.New("no such user"))

	if _, err := te.mgr.Add(ctx, AddOptions{Domain: domain, Type: "wordpress"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	lines := strings.Join(te.runner.Lines(), "\n")
	wantUseradd := "useradd --system --user-group --no-create-home --shell /usr/sbin/nologin " + user
	if !strings.Contains(lines, wantUseradd) {
		t.Errorf("missing useradd in:\n%s", lines)
	}
	base := filepath.Join(te.tmp, "www", domain)
	docroot := filepath.Join(base, "public")
	if !strings.Contains(lines, "chown -R "+user+":nginx "+base) {
		t.Errorf("missing isolated chown in:\n%s", lines)
	}
	if !strings.Contains(lines, "chmod 0750 "+docroot) {
		t.Errorf("missing docroot chmod 0750 in:\n%s", lines)
	}
	if !strings.Contains(lines, "php-fpm8.3 -t") {
		t.Errorf("missing php-fpm8.3 -t in:\n%s", lines)
	}

	poolPath := filepath.Join(te.tmp, "etc/php/8.3/fpm/pool.d", domain+".conf")
	poolBytes, err := os.ReadFile(poolPath)
	if err != nil {
		t.Fatalf("read pool config: %v", err)
	}
	pool := string(poolBytes)
	for _, want := range []string{
		"[" + domain + "]",
		"user = " + user,
		"group = " + user,
		"listen = /run/php/php8.3-fpm-" + domain + ".sock",
		"listen.owner = nginx",
		"listen.group = nginx",
		"listen.mode = 0660",
		"pm = dynamic",
	} {
		if !strings.Contains(pool, want) {
			t.Errorf("pool config missing %q:\n%s", want, pool)
		}
	}

	// php-fpm -t failure rolls back both pool file and vhost.
	failDomain := "failfpm.example.com"
	te.runner.On("php-fpm8.3 -t", sys.Result{Stderr: []byte("bad pool")}, errors.New("exit 1"))
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: failDomain}); err == nil {
		t.Fatalf("expected Add to fail when php-fpm8.3 -t fails")
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "etc/php/8.3/fpm/pool.d", failDomain+".conf")); !os.IsNotExist(err) {
		t.Errorf("expected failed pool file rolled back")
	}
	if _, err := os.Stat(te.mgr.Layout.Vhost(failDomain)); !os.IsNotExist(err) {
		t.Errorf("expected failed vhost rolled back")
	}
	te.runner.On("php-fpm8.3 -t", sys.Result{}, nil)

	// Remove deletes pool file, reloads php8.3-fpm + nginx, and deletes user.
	te.runner.On("id "+user, sys.Result{Stdout: []byte("uid=999\n")}, nil)
	before := len(te.runner.Calls())
	te.svc.reloads = nil
	if err := te.mgr.Remove(ctx, domain, RemoveOptions{Yes: true}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(poolPath); !os.IsNotExist(err) {
		t.Errorf("pool file still exists after Remove")
	}
	wantReloads := []string{"reload php8.3-fpm", "reload nginx"}
	if !slices.Equal(te.svc.reloads, wantReloads) {
		t.Errorf("Remove reloads = %v, want %v", te.svc.reloads, wantReloads)
	}
	remLines := strings.Join(te.runner.Lines()[before:], "\n")
	if !strings.Contains(remLines, "userdel "+user) {
		t.Errorf("missing userdel in Remove:\n%s", remLines)
	}
}
