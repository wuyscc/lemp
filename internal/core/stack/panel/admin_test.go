package panel

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestInitializeAdminHandoffKeepsSecretsOutOfLogs(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(root, "install.log")
	var output bytes.Buffer
	manager := &Manager{
		State: state.Store{Root: root},
		UI:    ui.New(ui.Options{Out: &output, LogPath: logPath}),
		Runner: sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if strings.Contains(cmd.String(), "configured-password") || !strings.Contains(cmd.String(), "setup-admin") {
				return sys.Result{}, fmt.Errorf("unexpected credential command")
			}
			input, err := io.ReadAll(cmd.Stdin)
			if err != nil {
				return sys.Result{}, err
			}
			if len(input) != 0 && string(input) != "configured-password" {
				return sys.Result{}, fmt.Errorf("unexpected stdin")
			}
			result := `{"created":true,"username":"operator"}`
			if len(input) == 0 {
				result = `{"created":true,"username":"operator","password":"generated-password"}`
			}
			return sys.Result{Stdout: []byte(result)}, nil
		}),
	}
	configured, err := manager.initializeAdmin(context.Background(), "operator", "configured-password")
	if err != nil || configured.credentialFile != "" {
		t.Fatalf("configured initialization: %v", err)
	}
	if err := manager.showAdminSetup(configured); err != nil {
		t.Fatal(err)
	}
	setup, err := manager.initializeAdmin(context.Background(), "operator", "")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(setup.credentialFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("generated secret has mode %v", fi.Mode().Perm())
	}
	data, err := os.ReadFile(setup.credentialFile)
	if err != nil || !bytes.Contains(data, []byte("generated-password")) {
		t.Fatal("recovery file does not contain the generated credential")
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"configured-password", "generated-password"} {
		if bytes.Contains(log, []byte(secret)) || strings.Contains(output.String(), secret) {
			t.Fatal("secret leaked to normal output or logs")
		}
	}
}

func TestResetClearsOnlyMatchingInitialCredentials(t *testing.T) {
	manager := &Manager{
		State: state.Store{Root: t.TempDir()},
		Runner: sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
			if strings.Contains(cmd.String(), "new-panel-password") || !strings.Contains(cmd.String(), "reset-password") {
				return sys.Result{}, fmt.Errorf("unexpected reset command")
			}
			input, err := io.ReadAll(cmd.Stdin)
			if err != nil || string(input) != "new-panel-password" {
				t.Error("reset did not supply password over stdin")
			}
			return sys.Result{}, nil
		}),
	}
	path := manager.adminCredentialFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("Panel admin username: operator\nPanel admin password: generated-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.ResetPassword(context.Background(), "other-user", "new-panel-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("reset removed another account's file")
	}
	if err := manager.ResetPassword(context.Background(), "operator", "new-panel-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale generated credentials survived the reset")
	}
}
