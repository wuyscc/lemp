package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// TestInstallTerminalDriver runs only from the Unix PTY harness. Host commands
// and repository discovery use local fixtures, even when the plan applies.
func TestInstallTerminalDriver(t *testing.T) {
	mode := os.Getenv("MEOW_TEST_INSTALL_TRANSCRIPT")
	if mode == "" {
		t.Skip("run with tests/installer_pty.py")
	}
	root := t.TempDir()
	for name, body := range map[string]string{
		"etc/os-release":                        "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		"var/cache/meow-lemp/php.ubuntu24.rows": "8.4|false|2030-12-31|2024-11-21|y\n8.3|false|2030-12-31|2023-11-23|y\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runner := &fakeRunner{fn: func(cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name == "systemctl" && len(cmd.Args) == 1 && cmd.Args[0] == "--version" {
			return sys.Result{}, nil
		}
		if cmd.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		return sys.Result{}, fmt.Errorf("unexpected host command: %s", cmd.Name)
	}}
	host := testHost(root, map[string]string{
		"MEOW_DB_ENGINE": "none", "MEOW_EDITION": os.Getenv("MEOW_EDITION"), "MEOW_NGINX_TRACK": "stable",
		"MEOW_UPGRADE_PACKAGES": "skip", "MEOW_INSTALL_OPTIONAL_APPS": "skip", "TERM": os.Getenv("TERM"), "NO_COLOR": os.Getenv("NO_COLOR"),
	}, true, runner)
	cmd := NewRootWith(os.Stdout, os.Stderr, host)
	cmd.SetIn(os.Stdin)
	env, err := newCLIEnvWithHost(cmd, host)
	if err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "setup":
		if _, err := env.stack.EnsureDistro(); err != nil {
			t.Fatal(err)
		}
		_, err := env.installPlain("Set up this server", false)
		if !errors.Is(err, ui.ErrPromptCancelled) {
			t.Fatalf("expected cancellation before applying, got %v", err)
		}
		fmt.Fprintln(os.Stdout, "Installation cancelled")
	case "secret":
		password, err := env.prompter.AskSecret("TEST_PASSWORD", "Panel password")
		if err != nil || password == "" {
			t.Fatal("password was not read")
		}
		_, err = env.prompter.AskSecret("TEST_CONFIRM_PASSWORD", "Confirm password")
		if !errors.Is(err, ui.ErrPromptCancelled) {
			t.Fatalf("expected cancellation while confirming the password, got %v", err)
		}
		fmt.Fprintln(os.Stdout, "Password entry cancelled")
	case "progress":
		finished := env.runInstallProgress("Setting up this server", 0, func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
			report(stack.InstallProgress{ID: "core", Name: "Finalizing the core stack", State: stack.InstallDone})
			report(stack.InstallProgress{ID: "extra:panel", Name: "Installing the control panel", Next: "Install Certbot", State: stack.InstallRunning})
			env.ui.Info("Starting panel services")
			report(stack.InstallProgress{ID: "extra:panel", Name: "Installing the control panel", Detail: "Waiting for the certificate", State: stack.InstallRunning})
			<-ctx.Done()
			report(stack.InstallProgress{ID: "extra:panel", Name: "Installing the control panel", State: stack.InstallStopped})
			return installProgressResult{err: ctx.Err()}
		})
		if !errors.Is(finished.err, context.Canceled) {
			t.Fatalf("expected worker cancellation, got %v", finished.err)
		}
		fmt.Fprintln(os.Stdout, "Worker stopped")
	default:
		t.Fatal("unexpected test mode", mode)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/lemp/env.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("test driver changed host state: %v", err)
	}
}
