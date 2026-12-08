package helper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func TestPHPInventoryUsesPersistedChanges(t *testing.T) {
	root := t.TempDir()
	store := state.Store{Root: root, SitesRootEnv: "/srv/www"}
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

func TestPHPInventoryFollowsConfiguredEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom-env.json")
	writeEnv := func(phps ...state.PHP) {
		t.Helper()
		data, err := json.Marshal(state.Env{
			Family: "debian", NginxConfDir: "/etc/nginx", SitesRoot: "/srv/www",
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
