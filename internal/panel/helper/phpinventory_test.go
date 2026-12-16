package helper

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func TestPHPInventoryUsesPersistedChanges(t *testing.T) {
	root := t.TempDir()
	store := state.Store{Root: root}
	old := state.PHP{Ver: "8.3", FPMService: "php8.3-fpm"}
	if err := store.WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "www-data",
		PHP: []state.PHP{old},
	}); err != nil {
		t.Fatal(err)
	}
	env, err := store.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	fx := &fakeExec{out: map[string][]byte{
		"/usr/local/sbin/new-fpm -i": []byte("memory_limit => 384M => 384M\n"),
		"/usr/local/sbin/new-fpm -t": []byte("new FPM config OK"),
	}}
	s, err := New(Config{
		Root: root, Runner: fx, PHP: env.PHP,
		Units: []string{"nginx", "mariadb", "php8.3-fpm"},
	})
	if err != nil {
		t.Fatal(err)
	}
	control := func(unit, want string) {
		t.Helper()
		wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: unit, Op: "status"}), want)
	}
	control("php8.3-fpm", "")

	// Use the same persisted-state update that the CLI's stack operations use.
	if err := store.UpdatePHP(env, []state.PHP{
		{Ver: "8.4", FPMService: "new-fpm", FPMBin: "/usr/local/sbin/new-fpm"},
	}); err != nil {
		t.Fatal(err)
	}
	resp := do(s, rpc.ActionPHPList, struct{}{})
	wantCode(t, resp, "")
	var list rpc.PHPListResult
	if err := json.Unmarshal(resp.Data, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Versions) != 1 || list.Versions[0].Version != "8.4" || !list.Versions[0].Default ||
		list.Versions[0].CurrentIni["memory_limit"] != "384M" {
		t.Fatalf("unexpected PHP list: %+v", list.Versions)
	}
	control("new-fpm", "")
	control("php8.3-fpm", rpc.CodeInvalidArgs)
	control("mariadb", "")
	services := decode[[]rpc.Service](t, do(s, rpc.ActionSvcList, struct{}{}))
	if len(services) != 2 || services[0].Kind != "nginx" || services[1].Unit != "new-fpm" || !services[1].TestConfig {
		t.Fatalf("live Services inventory: %+v", services)
	}
	resp = do(s, rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "new-fpm"})
	wantCode(t, resp, "")
	var test rpc.SvcTestResult
	if err := json.Unmarshal(resp.Data, &test); err != nil || !test.OK || test.Output != "new FPM config OK" {
		t.Fatalf("unexpected config test: %+v (%v)", test, err)
	}
	wantCode(t, do(s, rpc.ActionPHPInstall, rpc.PHPVersionArgs{PHP: "8.4"}), rpc.CodeConflict)
	wantCode(t, do(s, rpc.ActionPHPRemove, rpc.PHPVersionArgs{PHP: "8.3"}), rpc.CodeInvalidArgs)

	if err := os.WriteFile(store.EnvFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantCode(t, do(s, rpc.ActionPHPList, struct{}{}), rpc.CodeIO)
	control("php8.3-fpm", rpc.CodeIO)
	control("nginx", "")
}

func TestPHPListScopesRuntimeObservation(t *testing.T) {
	root := t.TempDir()
	if err := (state.Store{Root: root}).WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04", NginxDir: "/etc/nginx", WebUser: "www-data",
		PHP: []state.PHP{
			{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3"},
			{Ver: "8.4", FPMService: "php8.4-fpm", FPMBin: "/usr/sbin/php-fpm8.4"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	fx := &fakeExec{out: map[string][]byte{"/usr/sbin/php-fpm8.4 -i": []byte("memory_limit => 384M => 384M\n")}}
	s, err := New(Config{Root: root, Runner: fx})
	if err != nil {
		t.Fatal(err)
	}
	read := func(args rpc.PHPListArgs) rpc.PHPListResult {
		t.Helper()
		resp := do(s, rpc.ActionPHPList, args)
		wantCode(t, resp, "")
		var result rpc.PHPListResult
		if err := json.Unmarshal(resp.Data, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	inventory := read(rpc.PHPListArgs{InventoryOnly: true})
	if len(inventory.Versions) != 2 || !inventory.Versions[1].Default || len(fx.calls) != 0 {
		t.Fatalf("inventory performed runtime reads or lost its default: %+v, %v", inventory, fx.calls)
	}
	observed := read(rpc.PHPListArgs{Version: "8.4"})
	if len(observed.Versions) != 1 || observed.Versions[0].CurrentIni["memory_limit"] != "384M" ||
		len(fx.calls) != 2 || !slices.Equal(fx.calls[0], call{"systemctl", "is-active", "--quiet", "php8.4-fpm"}) ||
		!slices.Equal(fx.calls[1], call{"/usr/sbin/php-fpm8.4", "-i"}) {
		t.Fatalf("expected only PHP 8.4 runtime reads: %+v, %v", observed, fx.calls)
	}
}

func TestPHPInventoryFollowsConfiguredEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom-env.json")
	writeEnv := func(phps ...state.PHP) {
		t.Helper()
		data, err := json.Marshal(state.Env{
			Family: "debian", NginxConfDir: "/etc/nginx",
			WebUser: "www-data", PHP: phps,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEnv(state.PHP{Ver: "8.3", FPMService: "php8.3-fpm"})
	env, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{
		EnvFile: path, Root: t.TempDir(), Runner: &fakeExec{},
		PHP: env.PHP, Units: rpc.Units(env),
	})
	if err != nil {
		t.Fatal(err)
	}
	writeEnv(
		state.PHP{Ver: "8.4", FPMService: "php8.4-fpm"},
		state.PHP{Ver: "8.5", FPMService: "php8.5-fpm"},
	)
	wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "php8.4-fpm", Op: "status"}), "")
	wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "php8.3-fpm", Op: "status"}), rpc.CodeInvalidArgs)
	wantCode(t, do(s, rpc.ActionPHPDefault, rpc.PHPVersionArgs{PHP: "8.5"}), "")
	updated, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.PHP) != 2 || updated.PHP[0].Ver != "8.5" {
		t.Fatalf("unexpected PHP order after changing the default: %+v", updated.PHP)
	}
}

func TestPHPInventoryAddedAfterStartup(t *testing.T) {
	f := newIsoFixture(t, true)
	store := state.Store{Root: f.root}
	php83 := f.s.cfg.PHP[0]
	php83.FPMBin = "/usr/sbin/php-fpm8.3"
	php84 := state.PHP{
		Ver:        "8.4",
		FPMService: "custom-php84-fpm",
		FPMBin:     "/usr/local/sbin/php-fpm8.4",
		PoolDir:    filepath.Join(f.root, "etc/php/8.4/fpm/pool.d"),
		SockDir:    "/run/php",
		IniDir:     filepath.Join(f.root, "etc/php/8.4/fpm/conf.d"),
	}
	for _, d := range []string{php84.PoolDir, php84.IniDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Write env.json after Server startup with 8.4 as the new default.
	if err := store.WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: filepath.Join(f.root, "etc/nginx"), WebUser: isolation.WebUser,
		PHP: []state.PHP{php84, php83},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. cronPHPBin("") uses the new default version from env.json.
	bin, err := f.s.cronPHPBin("")
	if err != nil {
		t.Fatalf("cronPHPBin: %v", err)
	}
	if bin != "/usr/bin/php8.4" {
		t.Fatalf("cronPHPBin(\"\") = %q, want /usr/bin/php8.4", bin)
	}

	// 2. siteManager(inv) wires PHP, PHPService, and Labels from env.json.
	inv, err := f.s.loadPHPInventory()
	if err != nil {
		t.Fatalf("loadPHPInventory: %v", err)
	}
	mgr := f.s.siteManager(inv)
	if len(mgr.Env.PHP) != 2 || mgr.Env.PHP[0].Ver != "8.4" {
		t.Fatalf("siteManager Env.PHP = %+v, want 8.4 first", mgr.Env.PHP)
	}
	if got := mgr.Isolation.PHPService("8.4"); got != php84.FPMService {
		t.Fatalf("Isolation.PHPService(8.4) = %q, want %q", got, php84.FPMService)
	}
	if got := mgr.Distro.PHPPoolFile("8.4"); got != filepath.Join(php84.PoolDir, "www.conf") {
		t.Fatalf("Distro.PHPPoolFile(8.4) = %q, want %q", got, filepath.Join(php84.PoolDir, "www.conf"))
	}

	// 3. writePoolStep / EnsureOPcache works for the newly added PHP version.
	ctx := context.Background()
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "example.com"}), "")
	p, step, err := f.s.serving().writePoolStep(ctx, inv, rpc.PoolArgs{
		Domain: "example.com", PHP: "8.4", PM: "dynamic", MaxChildren: 5,
	})
	if err != nil {
		t.Fatalf("writePoolStep(8.4): %v", err)
	}
	if p == nil || p.Ver != "8.4" {
		t.Fatalf("writePoolStep returned %+v, want 8.4", p)
	}
	if _, _, err := step(); err != nil {
		t.Fatalf("pool step: %v", err)
	}
	if _, err := os.Stat(filepath.Join(php84.IniDir, "99-meow-isolation.ini")); err != nil {
		t.Fatalf("EnsureOPcache did not write ini for 8.4: %v", err)
	}
	if !slices.ContainsFunc(f.runner.calls, func(c call) bool {
		return len(c) == 2 && c[0] == php84.FPMBin && c[1] == "-t"
	}) {
		t.Fatalf("EnsureOPcache did not test %s; calls = %v", php84.FPMBin, f.runner.calls)
	}
	if !slices.ContainsFunc(f.runner.calls, func(c call) bool {
		return len(c) == 3 && c[0] == "systemctl" && c[1] == "restart" && c[2] == php84.FPMService
	}) {
		t.Fatalf("EnsureOPcache did not restart %s; calls = %v", php84.FPMService, f.runner.calls)
	}
}
