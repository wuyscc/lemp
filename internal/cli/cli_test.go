package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"meow/internal/core/sys"
)

func run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

type fakeRunner struct {
	calls []sys.Cmd
	fn    func(c sys.Cmd) (sys.Result, error)
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.calls = append(f.calls, c)
	if f.fn != nil {
		return f.fn(c)
	}
	return sys.Result{}, nil
}

func withTestEnv(t *testing.T, root string, envMap map[string]string, tty bool, r sys.Runner) {
	t.Helper()
	origOpen := openEnv
	origEuid := geteuid
	t.Cleanup(func() {
		openEnv = origOpen
		geteuid = origEuid
	})
	geteuid = func() int { return 0 }
	getenv := func(k string) string { return envMap[k] }
	openEnv = func(cmd *cobra.Command, needRoot bool) (*cliEnv, error) {
		e, err := newCLIEnv(cmd, root, getenv)
		if err != nil {
			return nil, err
		}
		e.isTTY = func() bool { return tty }
		e.numCPU = func() int { return 2 }
		if r != nil {
			e.runner = r
			e.svc.Runner = r
		}
		return e, nil
	}
}

func setupInstalledRoot(t *testing.T, root string) {
	t.Helper()
	etcOS := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(etcOS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(etcOS, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stateFile := filepath.Join(root, "etc/meow-lemp/state")
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, []byte("installed=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	envFile := filepath.Join(root, "etc/lemp/env.json")
	if err := os.MkdirAll(filepath.Dir(envFile), 0o755); err != nil {
		t.Fatal(err)
	}
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
		"php": []map[string]any{{
			"ver":         "8.3",
			"fpm_service": "php8.3-fpm",
		}},
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVersion(t *testing.T) {
	for _, a := range []string{"version", "--version"} {
		code, out, _ := run(a)
		if code != 0 || out != "meow dev\n" {
			t.Errorf("%s: code=%d out=%q", a, code, out)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		code, out, _ := run(args...)
		if code != 0 || !strings.Contains(out, "Usage:") {
			t.Errorf("%v: code=%d out=%q", args, code, out)
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	code, out, errs := run("bogus")
	if code != 1 || out != "" || !strings.Contains(errs, "Usage:") {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestHelpListsGroupsAndCommands(t *testing.T) {
	_, out, _ := run("help")
	for _, want := range []string{
		"Setup", "Sites", "Apps", "Databases", "Info",
		"install", "tune", "php", "site", "pma", "composer",
		"wp", "laravel", "ssl", "panel", "db", "secret",
		"versions", "update", "verify", "status", "version",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("help is missing %q:\n%s", want, out)
		}
	}
}

func TestVersionRejectsArgs(t *testing.T) {
	if code, _, _ := run("version", "extra"); code != 1 {
		t.Errorf("code=%d, want 1", code)
	}
}

func TestNoStubsRemain(t *testing.T) {
	var out, errb bytes.Buffer
	root := NewRoot(&out, &errb)
	for _, c := range root.Commands() {
		if c.Run == nil && c.RunE == nil && !c.HasSubCommands() {
			t.Errorf("command %q has neither Run/RunE nor subcommands", c.Name())
		}
	}
	// Ensure previously stubbed commands no longer return "not yet implemented".
	origEuid := geteuid
	t.Cleanup(func() { geteuid = origEuid })
	geteuid = func() int { return 1000 }
	for _, args := range [][]string{
		{"install"}, {"tune"}, {"php", "show"}, {"site", "list"},
		{"pma", "install"}, {"composer", "install"}, {"wp", "install", "x.com"},
		{"laravel", "new", "x.com"}, {"ssl", "x.com"}, {"panel", "remove"},
		{"versions"}, {"update"}, {"verify"}, {"status"}, {"secret", "list"},
	} {
		_, _, errs := run(args...)
		if strings.Contains(errs, "not yet implemented") {
			t.Errorf("%v still reports not yet implemented: %q", args, errs)
		}
	}
}

func TestRootCheck(t *testing.T) {
	origEuid := geteuid
	t.Cleanup(func() { geteuid = origEuid })
	geteuid = func() int { return 1000 }

	// Allowed non-root
	for _, args := range [][]string{{"version"}, {"--version"}, {"help"}, {"-h"}, {"--help"}} {
		code, _, errs := run(args...)
		if code != 0 {
			t.Errorf("non-root %v failed: code=%d err=%q", args, code, errs)
		}
	}

	// Denied non-root
	for _, args := range [][]string{{}, {"status"}, {"install"}, {"tune"}, {"site", "list"}, {"secret", "list"}} {
		code, _, errs := run(args...)
		if code != 1 || !strings.Contains(errs, "root") {
			t.Errorf("non-root %v: code=%d err=%q, want root error", args, code, errs)
		}
	}
}

func TestFlagOverEnvPrecedence(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("domain", "", "")
	getenv := func(k string) string {
		if k == "MEOW_PANEL_DOMAIN" {
			return "env.example.com"
		}
		return ""
	}

	// Default when neither flag nor env is set
	if got := flagOrEnv(cmd, "domain", "MEOW_PANEL_DOMAIN", "def.example.com", func(string) string { return "" }); got != "def.example.com" {
		t.Errorf("default: got %q", got)
	}
	// Env overrides default
	if got := flagOrEnv(cmd, "domain", "MEOW_PANEL_DOMAIN", "def.example.com", getenv); got != "env.example.com" {
		t.Errorf("env: got %q", got)
	}
	// Explicit flag overrides env
	if err := cmd.Flags().Set("domain", "flag.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := flagOrEnv(cmd, "domain", "MEOW_PANEL_DOMAIN", "def.example.com", getenv); got != "flag.example.com" {
		t.Errorf("flag: got %q", got)
	}
}

func TestPHPSetHasNoDryRun(t *testing.T) {
	var out, errb bytes.Buffer
	root := NewRoot(&out, &errb)
	phpCmd, _, err := root.Find([]string{"php", "set"})
	if err != nil {
		t.Fatalf("find php set: %v", err)
	}
	if phpCmd.Flags().Lookup("dry-run") != nil {
		t.Fatal("php set must not offer --dry-run")
	}
	code, _, errs := run("php", "set", "--dry-run", "memory_limit=256M")
	if code != 1 || !strings.Contains(errs, "unknown flag: --dry-run") {
		t.Errorf("code=%d err=%q, want unknown flag --dry-run", code, errs)
	}
}

func TestTuneShowAndShowOnlyEnv(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	meminfo := filepath.Join(root, "proc/meminfo")
	if err := os.MkdirAll(filepath.Dir(meminfo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{}
	withTestEnv(t, root, map[string]string{"MEOW_ROLE": "shared"}, false, fr)

	assertReadOnly := func(calls []sys.Cmd) {
		t.Helper()
		for _, c := range calls {
			if c.Name == "uname" || (c.Name == "systemctl" && len(c.Args) == 1 && c.Args[0] == "--version") {
				continue
			}
			t.Errorf("tune --show ran unexpected command %q %v", c.Name, c.Args)
		}
	}

	code, out, errs := run("tune", "--show")
	if code != 0 {
		t.Fatalf("tune --show failed: code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, "buffer pool") || !strings.Contains(out, "PHP-FPM") {
		t.Errorf("tune --show output unexpected:\n%s", out)
	}
	assertReadOnly(fr.calls)

	// MEOW_SHOW_ONLY=1 without --show flag
	fr.calls = nil
	withTestEnv(t, root, map[string]string{"MEOW_ROLE": "web", "MEOW_SHOW_ONLY": "1"}, false, fr)
	code, out, errs = run("tune")
	if code != 0 {
		t.Fatalf("tune with MEOW_SHOW_ONLY=1 failed: code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, "PHP-FPM") || !strings.Contains(out, "worker_connections") {
		t.Errorf("tune MEOW_SHOW_ONLY=1 output unexpected:\n%s", out)
	}
	assertReadOnly(fr.calls)
}

func TestSecretListShowExportAndLegacyImport(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "root/.meow-lemp/credentials")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("db_pass=s3cr3t\npma_htpasswd_password=pma123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Non-TTY: list and show work, export refuses.
	withTestEnv(t, root, map[string]string{}, false, nil)
	code, out, errs := run("secret", "list")
	if code != 0 || out != "db_pass\npma_htpasswd_password\n" {
		t.Fatalf("secret list: code=%d out=%q err=%q", code, out, errs)
	}

	code, out, errs = run("secret", "show", "db_pass")
	if code != 0 || out != "s3cr3t\n" {
		t.Fatalf("secret show: code=%d out=%q err=%q", code, out, errs)
	}

	code, out, errs = run("secret", "export")
	if code != 1 || out != "" || !strings.Contains(errs, "non-TTY") {
		t.Fatalf("secret export non-TTY: code=%d out=%q err=%q", code, out, errs)
	}

	// TTY: export succeeds.
	withTestEnv(t, root, map[string]string{}, true, nil)
	code, out, errs = run("secret", "export")
	if code != 0 || !strings.Contains(out, "db_pass=s3cr3t\n") || !strings.Contains(out, "pma_htpasswd_password=pma123\n") {
		t.Fatalf("secret export TTY: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestBareMeowWelcomeVsStatus(t *testing.T) {
	// 1. Not installed -> welcome prompt (non-TTY prints Next: meow install)
	root := t.TempDir()
	withTestEnv(t, root, map[string]string{}, false, nil)
	code, out, errs := run()
	if code != 0 || !strings.Contains(out, "Next: meow install") {
		t.Fatalf("bare meow welcome (non-TTY): code=%d out=%q err=%q", code, out, errs)
	}

	// Welcome prompt with MEOW_START_INSTALL=n
	withTestEnv(t, root, map[string]string{"MEOW_START_INSTALL": "n"}, true, nil)
	code, out, errs = run()
	if code != 0 || !strings.Contains(out, "Run 'meow install' when you are ready") {
		t.Fatalf("bare meow welcome (decline): code=%d out=%q err=%q", code, out, errs)
	}

	// 2. Installed -> status
	setupInstalledRoot(t, root)
	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && c.Args[0] == "is-active" {
				return sys.Result{Stdout: []byte("active\n")}, nil
			}
			return sys.Result{}, nil
		},
	}
	withTestEnv(t, root, map[string]string{}, false, fr)
	code, out, errs = run()
	if code != 0 {
		t.Fatalf("bare meow status: code=%d out=%q err=%q", code, out, errs)
	}
	if !strings.Contains(out, "ubuntu 24.04") || !strings.Contains(out, "nginx") {
		t.Errorf("bare meow status output unexpected:\n%s", out)
	}
}
