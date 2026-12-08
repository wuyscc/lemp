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
		Root: tmp,
	}
	tx := txn.New(runner, u, d, sv)
	env := state.Env{
		Family:  "debian",
		WebUser: "nginx",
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

func TestValidDomain(t *testing.T) {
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
}

func TestAddRejections(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
	ctx := context.Background()

	cases := []struct {
		name string
		opts AddOptions
	}{
		{"invalid domain", AddOptions{Domain: "bad_domain"}},
		{"unknown type", AddOptions{Domain: "a.example.com", Type: "nope"}},
		{"php not installed", AddOptions{Domain: "a.example.com", PHP: "7.4"}},
		{"--db without db", AddOptions{Domain: "a.example.com", DB: true}},
	}
	for _, tc := range cases {
		if _, err := te.mgr.Add(ctx, tc.opts); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
	ents, err := os.ReadDir(te.mgr.Layout.VhostDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range ents {
		if ent.Name() != "00-meow-isolation.conf" {
			t.Errorf("unexpected vhost %q written on rejection", ent.Name())
		}
	}
}

func TestAddLifecycleListRemove(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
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
	if !strings.Contains(sraw, "/run/php/meow-") {
		t.Errorf("missing per-site php socket in vhost:\n%s", sraw)
	}
	poolPath := filepath.Join(te.tmp, "etc/php/8.3/fpm/pool.d/meow-a.example.com.conf")
	if _, err := os.Stat(poolPath); err != nil {
		t.Errorf("per-site php-fpm pool missing: %v", err)
	}
	if !strings.Contains(sraw, "include "+te.mgr.Layout.PHPSnippet()+";") {
		t.Errorf("missing php snippet include in vhost:\n%s", sraw)
	}
	if _, err := os.Stat(te.mgr.Layout.PHPSnippet()); err != nil {
		t.Errorf("php snippet not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(te.tmp, "meow/a.example.com/public_html/index.php")); err != nil {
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
	if _, err := os.Stat(filepath.Join(te.tmp, "meow/s.example.com/public_html/index.html")); err != nil {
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
	if _, err := os.Stat(filepath.Join(te.tmp, "meow/w.example.com/public_html/index.php")); !os.IsNotExist(err) {
		t.Errorf("expected no placeholder index.php when AppHook is set")
	}

	// 4. nginx -t failure rolls back vhost
	te.runner.On("nginx -t", sys.Result{Stderr: []byte("bad config")}, errors.New("exit 1"))
	if _, err := te.mgr.Add(ctx, AddOptions{Domain: "bad.example.com"}); err == nil {
		t.Fatalf("expected Add to fail when nginx -t fails")
	}
	if _, err := os.Stat(te.mgr.Layout.Vhost("bad.example.com")); !os.IsNotExist(err) {
		t.Errorf("expected bad.example.com.conf rolled back")
	}
	te.runner.On("nginx -t", sys.Result{}, nil)

	// 5. List
	entries, err := te.mgr.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("List count = %d, want 3: %+v", len(entries), entries)
	}
	var sEntry Entry
	for _, e := range entries {
		if e.Domain == "s.example.com" {
			sEntry = e
		}
	}
	if sEntry.Type != "static" || sEntry.PHP != "8.2" || sEntry.Root != filepath.Join(te.tmp, "meow/s.example.com/public_html") {
		t.Errorf("unexpected s.example.com entry: %+v", sEntry)
	}

	// 6. Remove: foreign refused, declined kept, accepted removes vhost only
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
	if _, err := os.Stat(filepath.Join(te.tmp, "meow/a.example.com/public_html")); err != nil {
		t.Errorf("files should remain after Remove: %v", err)
	}
}

func TestFix(t *testing.T) {
	te := newTestEnv(t, false)
	enableIsolation(t, te)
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

	// Accepted Fix runs chown on laravel
	before = len(te.runner.Calls())
	if err := te.mgr.Fix(ctx, "l.example.com", FixOptions{Yes: true}); err != nil {
		t.Fatalf("Fix laravel: %v", err)
	}
	lines := strings.Join(te.runner.Lines()[before:], "\n")
	if !strings.Contains(lines, "chown -R s_l_example_com:meow-web") {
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
	enableIsolation(t, te)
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
	enableIsolation(t, seed)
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
		Runner:    dryRunner,
		UI:        dryUI,
		Distro:    dryDistro,
		Layout:    seed.mgr.Layout,
		State:     seed.mgr.State,
		Txn:       txn.New(dryRunner, dryUI, dryDistro, drySvc),
		Env:       seed.mgr.Env,
		PHPCfg:    seed.mgr.PHPCfg,
		Isolation: seed.mgr.Isolation,
		Accounts:  seed.mgr.Accounts,
		Lookup:    seed.mgr.Lookup,
	}

	// 1. Add (dry-run): preview printed, no vhost or docroot created.
	if _, err := dryMgr.Add(ctx, AddOptions{Domain: "dry.example.com"}); err != nil {
		t.Fatalf("dry Add: %v", err)
	}
	if _, err := os.Stat(seed.mgr.Layout.Vhost("dry.example.com")); !os.IsNotExist(err) {
		t.Errorf("dry Add should not write vhost")
	}
	if _, err := os.Stat(filepath.Join(seed.tmp, "meow/dry.example.com")); !os.IsNotExist(err) {
		t.Errorf("dry Add should not create site dir")
	}

	// 2. Remove (dry-run): preview printed, existing vhost remains.
	if err := dryMgr.Remove(ctx, "live.example.com", RemoveOptions{Yes: true}); err != nil {
		t.Fatalf("dry Remove: %v", err)
	}
	if _, err := os.Stat(liveConf); err != nil {
		t.Errorf("dry Remove should keep vhost: %v", err)
	}

	// 3. Fix (dry-run): preview printed, no commands executed.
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
		"[dry-run] reset owners (group meow-web)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in dry-run output:\n%s", want, out)
		}
	}
}
