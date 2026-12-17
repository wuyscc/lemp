package stack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/distro"
	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func setupInstalledStack(t *testing.T, root string, runner sys.Runner) *Stack {
	t.Helper()
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: runner})
	info := sys.OSInfo{ID: "ubuntu", Version: "24.04", Major: 24, Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: runner, UI: u})
	if err != nil {
		t.Fatalf("distro.New: %v", err)
	}
	st := state.Store{Root: root, Version: "0.0.0-test"}
	if err := st.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteEnv(state.EnvInput{
		Family:    info.Family,
		OSID:      info.ID,
		OSVersion: info.Version,
		NginxDir:  "/etc/nginx",
		WebUser:   "www-data",
		PHP: []state.PHP{{
			Ver:        "8.3",
			FPMService: d.PHPFPMService("8.3"),
			FPMBin:     d.PHPFPMBin("8.3"),
			PoolDir:    filepath.Dir(d.PHPPoolFile("8.3")),
			IniDir:     d.PHPIniDir("8.3"),
			SockDir:    filepath.Dir(d.PHPSock("8.3")),
		}},
	}); err != nil {
		t.Fatal(err)
	}
	stk := New(Options{
		Root:   root,
		Runner: runner,
		State:  st,
		UI:     u,
		NumCPU: func() int { return 2 },
	})
	seedEmptyAdvisories(t, root)
	stk.Info = info
	stk.Distro = d
	if _, err := stk.LoadEnv(); err != nil {
		t.Fatal(err)
	}
	return stk
}

func TestResolveInstalledPHP(t *testing.T) {
	stk := New(Options{})
	if _, err := stk.ResolveInstalledPHP(""); err == nil || err.Error() != "no PHP version installed" {
		t.Fatalf("got %v, want 'no PHP version installed'", err)
	}

	stk.Env = &state.Env{PHP: []state.PHP{{Ver: "8.3"}, {Ver: "8.2"}}}
	got, err := stk.ResolveInstalledPHP("")
	if err != nil || got != "8.3" {
		t.Fatalf("ResolveInstalledPHP(\"\") = (%q, %v), want (\"8.3\", nil)", got, err)
	}
	got, err = stk.ResolveInstalledPHP("8.2")
	if err != nil || got != "8.2" {
		t.Fatalf("ResolveInstalledPHP(\"8.2\") = (%q, %v), want (\"8.2\", nil)", got, err)
	}
	if _, err := stk.ResolveInstalledPHP("8.1"); err == nil || err.Error() != "PHP 8.1 is not installed" {
		t.Fatalf("got %v, want 'PHP 8.1 is not installed'", err)
	}
}

func TestListPHP(t *testing.T) {
	tmp := t.TempDir()
	fake := sys.NewFake()
	fake.On("systemctl is-active --quiet php8.3-fpm", sys.Result{}, nil)
	fake.On("systemctl is-active --quiet php8.2-fpm", sys.Result{}, errors.New("inactive"))

	stk := setupInstalledStack(t, tmp, fake)
	if err := stk.opts.State.UpdatePHP(stk.Env, append(stk.Env.PHP, state.PHP{Ver: "8.2", FPMService: "php8.2-fpm"})); err != nil {
		t.Fatal(err)
	}
	if _, err := stk.LoadEnv(); err != nil {
		t.Fatal(err)
	}

	rows, err := stk.ListPHP(context.Background())
	if err != nil {
		t.Fatalf("ListPHP: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2", len(rows))
	}
	if rows[0].Ver != "8.3" || !rows[0].Active || !rows[0].Default {
		t.Errorf("row[0] = %+v, want 8.3 active default", rows[0])
	}
	if rows[1].Ver != "8.2" || rows[1].Active || rows[1].Default {
		t.Errorf("row[1] = %+v, want 8.2 inactive non-default", rows[1])
	}
}

func TestInstallPHPAndSetDefault(t *testing.T) {
	tmp := t.TempDir()
	seedSupportedPHPVersions(t, tmp)
	// Seed proc/meminfo and pool files for TunePHP
	if err := os.MkdirAll(filepath.Join(tmp, "proc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "proc/meminfo"), []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{"8.4", "8.3"} {
		pool := filepath.Join(tmp, "etc/php", ver, "fpm/pool.d/www.conf")
		if err := os.MkdirAll(filepath.Dir(pool), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pool, []byte("[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fake := sys.NewFake()
	fake.On("apt-cache policy php8.4-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)

	stk := setupInstalledStack(t, tmp, fake)

	if err := stk.InstallPHP(context.Background(), "bad", PHPInstallOptions{}); err == nil || !strings.Contains(err.Error(), "bad PHP version") {
		t.Fatalf("expected bad version error, got %v", err)
	}
	if err := stk.InstallPHP(context.Background(), "8.3", PHPInstallOptions{}); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatalf("expected already installed error, got %v", err)
	}

	// Dry-run does not update env.json
	if err := stk.InstallPHP(context.Background(), "8.4", PHPInstallOptions{DryRun: true}); err != nil {
		t.Fatalf("InstallPHP dry-run: %v", err)
	}
	if len(stk.Env.PHP) != 1 {
		t.Fatalf("dry-run modified stk.Env.PHP: %+v", stk.Env.PHP)
	}

	// Real install updates env.json with directory PoolDir and SockDir
	if err := stk.InstallPHP(context.Background(), "8.4", PHPInstallOptions{TuneRole: "shared"}); err != nil {
		t.Fatalf("InstallPHP 8.4: %v", err)
	}
	if len(stk.Env.PHP) != 2 || stk.Env.PHP[1].Ver != "8.4" {
		t.Fatalf("unexpected stk.Env.PHP: %+v", stk.Env.PHP)
	}
	if !strings.HasSuffix(stk.Env.PHP[1].PoolDir, "pool.d") || !strings.HasSuffix(stk.Env.PHP[1].SockDir, "/run/php") {
		t.Errorf("unexpected PoolDir/SockDir: %+v", stk.Env.PHP[1])
	}

	// SetDefaultPHP
	if err := stk.SetDefaultPHP("8.1"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("expected not installed error, got %v", err)
	}
	if err := stk.SetDefaultPHP("8.4"); err != nil {
		t.Fatalf("SetDefaultPHP(8.4): %v", err)
	}
	if stk.DefaultPHP() != "8.4" {
		t.Errorf("DefaultPHP() = %q, want 8.4", stk.DefaultPHP())
	}
}

func TestRemovePHP(t *testing.T) {
	tmp := t.TempDir()
	fake := sys.NewFake()
	stk := setupInstalledStack(t, tmp, fake)

	// Cannot remove only PHP version
	if err := stk.RemovePHP(context.Background(), "8.3", false, false); err == nil || !strings.Contains(err.Error(), "only installed PHP version") {
		t.Fatalf("expected only-version error, got %v", err)
	}
	// Not installed
	if err := stk.RemovePHP(context.Background(), "8.1", false, false); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("expected not installed error, got %v", err)
	}

	// Add 8.2 and a site referencing 8.2
	if err := stk.opts.State.UpdatePHP(stk.Env, append(stk.Env.PHP, state.PHP{Ver: "8.2", FPMService: "php8.2-fpm"})); err != nil {
		t.Fatal(err)
	}
	if _, err := stk.LoadEnv(); err != nil {
		t.Fatal(err)
	}
	vhost := filepath.Join(tmp, "etc/nginx/conf.d/example.com.conf")
	if err := os.MkdirAll(filepath.Dir(vhost), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vhost, []byte("# meow-lemp: type=php php=8.2\n# root: /meow/example.com/public_html\nserver {\n    server_name example.com;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := isolation.RegistryAt(tmp).Put(isolation.Entry{Domain: "example.com", User: "s_example_com", ID: "s1", UID: 1000, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}

	err := stk.RemovePHP(context.Background(), "8.2", false, false)
	var inUse *PHPInUseError
	if !errors.As(err, &inUse) || inUse.Version != "8.2" || len(inUse.Sites) != 1 || inUse.Sites[0] != "example.com" {
		t.Fatalf("expected PHP 8.2 site-in-use error for example.com, got %v", err)
	}
	if got, want := err.Error(), "PHP 8.2 is in use by site(s): example.com (use --force to remove anyway)"; got != want {
		t.Fatalf("error message = %q, want %q", got, want)
	}
	// Dry-run with force leaves env.json intact
	if err := stk.RemovePHP(context.Background(), "8.2", true, true); err != nil {
		t.Fatalf("RemovePHP dry-run: %v", err)
	}
	if len(stk.Env.PHP) != 2 {
		t.Fatalf("dry-run modified stk.Env.PHP: %+v", stk.Env.PHP)
	}
	// Real force remove updates env.json
	if err := stk.RemovePHP(context.Background(), "8.2", true, false); err != nil {
		t.Fatalf("RemovePHP force: %v", err)
	}
	if len(stk.Env.PHP) != 1 || stk.Env.PHP[0].Ver != "8.3" {
		t.Fatalf("unexpected stk.Env.PHP after remove: %+v", stk.Env.PHP)
	}
}

func TestPHPConfigAndExtDelegates(t *testing.T) {
	tmp := t.TempDir()
	fake := sys.NewFake()
	fake.On("php8.3 -m", sys.Result{Stdout: []byte("[PHP Modules]\nredis\nCore\n\n[Zend Modules]\nZend OPcache\n")}, nil)
	fake.On("apt-cache policy php8.3-imagick", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)

	stk := setupInstalledStack(t, tmp, fake)

	// SetPHPConfig checks installed version
	if err := stk.SetPHPConfig(context.Background(), "8.1", map[string]string{"memory_limit": "256M"}); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("expected not installed error, got %v", err)
	}
	if err := stk.SetPHPConfig(context.Background(), "", map[string]string{"memory_limit": "256M"}); err != nil {
		t.Fatalf("SetPHPConfig: %v", err)
	}

	mods, err := stk.ListPHPExt(context.Background(), "")
	if err != nil {
		t.Fatalf("ListPHPExt: %v", err)
	}
	if strings.Join(mods, ",") != "Core,redis" {
		t.Errorf("ListPHPExt = %v, want [Core redis]", mods)
	}
	if err := stk.AddPHPExt(context.Background(), "", []string{"imagick"}); err != nil {
		t.Fatalf("AddPHPExt: %v", err)
	}
	if err := stk.RemovePHPExt(context.Background(), "", []string{"imagick"}); err != nil {
		t.Fatalf("RemovePHPExt: %v", err)
	}
	if _, err := stk.ListPHPExt(context.Background(), "8.1"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("expected not installed error, got %v", err)
	}
}

func TestInstallPHPLegacyRequiresOptInAndVerifiedRecipe(t *testing.T) {
	root := t.TempDir()
	fake := sys.NewFake()
	stk := setupInstalledStack(t, root, fake)
	cache := filepath.Join(root, "var/cache/meow-lemp/php-legacy-x86_64-.ubuntu24.rows")
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	// The lifecycle is known, but the cache has no verified package recipe.
	if err := os.WriteFile(cache, []byte("5.6|false|2018-12-31|2014-08-28|n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		allowEOL bool
		want     string
	}{
		{want: "opt-in"},
		{allowEOL: true, want: "verified legacy release"},
	} {
		err := stk.InstallPHP(context.Background(), "5.6", PHPInstallOptions{AllowEOL: tc.allowEOL})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("PHP 5.6 with opt-in %t: want %q, got %v", tc.allowEOL, tc.want, err)
		}
	}
	if commands := fake.Lines(); len(commands) != 0 {
		t.Fatalf("legacy admission ran after host commands: %q", commands)
	}
}

// staleTwin returns a second Stack over the same root whose Env is loaded now,
// so it goes stale once stk changes env.json.
func staleTwin(t *testing.T, stk *Stack) *Stack {
	t.Helper()
	twin := New(stk.opts)
	twin.Info = stk.Info
	twin.Distro = stk.Distro
	if _, err := twin.LoadEnv(); err != nil {
		t.Fatal(err)
	}
	return twin
}

func envVersions(t *testing.T, stk *Stack) string {
	t.Helper()
	env, err := stk.opts.State.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	var vers []string
	for _, p := range env.PHP {
		vers = append(vers, p.Ver)
	}
	return strings.Join(vers, ",")
}

func TestPHPListAddsFromStaleStacksBothSurvive(t *testing.T) {
	a := setupInstalledStack(t, t.TempDir(), sys.NewFake())
	b := staleTwin(t, a)
	if err := a.recordPHPInstalled("8.4"); err != nil {
		t.Fatal(err)
	}
	if err := b.recordPHPInstalled("8.2"); err != nil {
		t.Fatal(err)
	}
	if got := envVersions(t, a); got != "8.3,8.4,8.2" {
		t.Fatalf("env.json PHP = %s, want 8.3,8.4,8.2", got)
	}
	if got := strings.Join(b.PHPVersions(), ","); got != "8.3,8.4,8.2" {
		t.Fatalf("b.Env not refreshed: %s", got)
	}
	// Recording an already listed version is a no-op.
	if err := a.recordPHPInstalled("8.2"); err != nil {
		t.Fatal(err)
	}
	if got := envVersions(t, a); got != "8.3,8.4,8.2" {
		t.Fatalf("re-adding duplicated: %s", got)
	}
}

func TestSetDefaultPHPOnStaleStackFailsWhenVersionRemoved(t *testing.T) {
	a := setupInstalledStack(t, t.TempDir(), sys.NewFake())
	if err := a.recordPHPInstalled("8.2"); err != nil {
		t.Fatal(err)
	}
	b := staleTwin(t, a)
	if err := a.RemovePHP(context.Background(), "8.2", true, false); err != nil {
		t.Fatal(err)
	}
	err := b.SetDefaultPHP("8.2")
	if err == nil || !strings.Contains(err.Error(), "PHP 8.2 is not installed") {
		t.Fatalf("SetDefaultPHP on stale stack = %v, want not installed", err)
	}
	if got := envVersions(t, a); got != "8.3" {
		t.Fatalf("env.json PHP = %s, want 8.3", got)
	}
}

func TestRemovePHPRefusedWhenFreshListHasOneEntry(t *testing.T) {
	a := setupInstalledStack(t, t.TempDir(), sys.NewFake())
	if err := a.recordPHPInstalled("8.2"); err != nil {
		t.Fatal(err)
	}
	b := staleTwin(t, a)
	if err := a.RemovePHP(context.Background(), "8.2", true, false); err != nil {
		t.Fatal(err)
	}
	// b still sees 8.3 and 8.2, but the fresh list holds only 8.3.
	err := b.RemovePHP(context.Background(), "8.3", true, false)
	if err == nil || !strings.Contains(err.Error(), "only installed PHP version") {
		t.Fatalf("RemovePHP on stale stack = %v, want only-version refusal", err)
	}
	if got := envVersions(t, a); got != "8.3" {
		t.Fatalf("env.json PHP = %s, want 8.3", got)
	}
}
