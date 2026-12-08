package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/state"
)

func TestInstallCLIProvidesVerifiedRecoveryPath(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"etc/os-release": "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		"proc/meminfo":   "MemTotal:        2097152 kB\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store := state.Store{Root: root}
	env := state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04", NginxDir: filepath.Join(root, "etc/nginx"), WebUser: "www-data",
	}
	plan, err := json.Marshal(stack.InstallPlan{DBEngine: "none", TuneRole: "web"})
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	h := testHost(root, nil, false, runner)
	if err := store.WriteEnv(env); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runWith(h, "install")
	if code == 0 || strings.Contains(stderr, "--resume") {
		t.Fatalf("ordinary environment should block fresh setup without a resume hint: code=%d, stderr=%s", code, stderr)
	}
	if err := store.WriteInstallEnv(env, plan); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runWith(h, "install")
	if code == 0 || !strings.Contains(stderr, "--resume") {
		t.Fatalf("verified checkpoint should offer resume: code=%d, stderr=%s", code, stderr)
	}
	code, out, stderr := runWith(h, "install", "--resume", "--dry-run")
	if code != 0 || !strings.Contains(out, "Resume preview complete") {
		t.Fatalf("resume preview failed: code=%d, stdout=%s, stderr=%s", code, out, stderr)
	}
	if _, err := os.Stat(store.File()); !os.IsNotExist(err) {
		t.Fatalf("resume preview changed the installed marker: %v", err)
	}
}
