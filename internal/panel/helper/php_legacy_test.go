package helper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func TestPHPInstallLegacyRequiresConsentBeforePackages(t *testing.T) {
	root := t.TempDir()
	env := filepath.Join(root, "env.json")
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "os-release"), []byte("ID=debian\nVERSION_ID=13\nVERSION_CODENAME=trixie\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env, []byte(`{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newToolFix(t, func(cfg *Config) {
		cfg.Root = root
		cfg.EnvFile = env
	})
	f.exec.out["uname -m"] = []byte("x86_64\n")

	response := do(f.s, rpc.ActionPHPInstall, rpc.PHPInstallArgs{PHP: "5.6"})
	wantCode(t, response, "")
	var job rpc.ToolRunResult
	if err := json.Unmarshal(response.Data, &job); err != nil {
		t.Fatal(err)
	}
	result := f.wait(t, job.Job)
	if result.State != rpc.ToolFailed || !strings.Contains(result.Output, "legacy opt-in") {
		t.Fatalf("unacknowledged legacy install got %+v", result)
	}
	for _, call := range f.exec.calls {
		if !slices.Equal(call, []string{"uname", "-m"}) && !slices.Equal(call, []string{"systemctl", "--version"}) {
			t.Fatalf("unexpected command before acknowledgement: %v", call)
		}
	}
}

func TestPHPLegacyReturnsOnlyVerifiedUninstalledVersions(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "var", "cache", "meow-lemp")
	for _, dir := range []string{filepath.Join(root, "etc"), cache} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "os-release"), []byte("ID=debian\nVERSION_ID=13\nVERSION_CODENAME=trixie\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rows := "7.2|false|2019-11-30|2017-11-30|y\n7.1|false|true|2016-12-01|y\n7.0|false|2019-01-10|2015-12-03|n\n5.6|false|2018-12-31|2014-08-28|y\n"
	if err := os.WriteFile(filepath.Join(cache, "php-legacy-x86_64-trixie.debian13.rows"), []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newToolFix(t, func(cfg *Config) {
		cfg.Root = root
		cfg.EnvFile = filepath.Join(root, "env.json")
		cfg.PHP = []state.PHP{{Ver: "5.6"}}
	})
	f.exec.out["uname -m"] = []byte("x86_64\n")
	resp := do(f.s, rpc.ActionPHPLegacy, struct{}{})
	wantCode(t, resp, "")
	var got rpc.PHPLegacyResult
	if err := json.Unmarshal(resp.Data, &got); err != nil {
		t.Fatal(err)
	}
	want := []rpc.PHPLegacyVersion{{Version: "7.2", EOL: "2019-11-30"}, {Version: "7.1"}}
	if !slices.Equal(got.Versions, want) {
		t.Fatalf("got %+v, want %+v", got.Versions, want)
	}
}
