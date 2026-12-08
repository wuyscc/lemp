package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

func setupServiceRoot(t *testing.T, root string, extraPHP bool) {
	t.Helper()
	setupInstalledRoot(t, root)
	phps := []map[string]any{{"ver": "8.3", "fpm_service": "php8.3-fpm"}}
	if extraPHP {
		phps = append(phps, map[string]any{"ver": "8.2", "fpm_service": "php8.2-fpm"})
	}
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
		"php":            phps,
		"db":             map[string]any{"engine": "mariadb", "service": "mariadb"},
	})
	if err := os.WriteFile(filepath.Join(root, "etc/lemp/env.json"), envJSON, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestServiceStatusAllAndAliases(t *testing.T) {
	root := t.TempDir()
	setupServiceRoot(t, root, true)

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			line := cmdLine(c)
			if line == "systemctl is-active --quiet php8.2-fpm" {
				return sys.Result{}, errors.New("inactive")
			}
			if line == "systemctl is-enabled --quiet php8.2-fpm" {
				return sys.Result{}, errors.New("disabled")
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, nil, false, fr)

	// 1. No args: shows nginx, mariadb, php8.3-fpm, php8.2-fpm
	code, out, errs := runWith(h, "service", "status")
	if code != 0 {
		t.Fatalf("service status: code=%d err=%q", code, errs)
	}
	for _, want := range []string{"nginx", "mariadb", "php8.3-fpm", "php8.2-fpm", "active", "inactive", "enabled", "disabled"} {
		if !strings.Contains(out, want) {
			t.Errorf("service status output missing %q:\n%s", want, out)
		}
	}

	// 2. Alias: db -> mariadb
	code, out, errs = runWith(h, "service", "status", "db")
	if code != 0 || !strings.Contains(out, "mariadb") || strings.Contains(out, "nginx") {
		t.Fatalf("service status db: code=%d out=%q err=%q", code, out, errs)
	}

	// 3. Alias: php -> all php-fpm units
	code, out, errs = runWith(h, "service", "status", "php")
	if code != 0 || !strings.Contains(out, "php8.3-fpm") || !strings.Contains(out, "php8.2-fpm") || strings.Contains(out, "nginx") {
		t.Fatalf("service status php: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestServiceActionsAndDryRun(t *testing.T) {
	root := t.TempDir()
	setupServiceRoot(t, root, false)

	var cmds []string
	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			cmds = append(cmds, cmdLine(c))
			return sys.Result{}, nil
		},
	}
	h := testHost(root, nil, false, fr)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"service", "start", "nginx"}, "systemctl start nginx"},
		{[]string{"service", "stop", "db"}, "systemctl stop mariadb"},
		{[]string{"service", "restart", "php"}, "systemctl restart php8.3-fpm"},
		{[]string{"service", "reload", "php8.3-fpm"}, "systemctl reload php8.3-fpm"},
	} {
		cmds = nil
		code, _, errs := runWith(h, tc.args...)
		if code != 0 {
			t.Fatalf("%v: code=%d err=%q", tc.args, code, errs)
		}
		found := false
		for _, c := range cmds {
			if c == tc.want {
				found = true
			}
		}
		if !found {
			t.Errorf("%v: expected %q in %v", tc.args, tc.want, cmds)
		}
	}

	// Dry-run does not invoke systemctl start/stop/restart/reload
	cmds = nil
	code, _, errs := runWith(h, "service", "restart", "nginx", "--dry-run")
	if code != 0 {
		t.Fatalf("dry-run: code=%d err=%q", code, errs)
	}
	for _, c := range cmds {
		if strings.HasPrefix(c, "systemctl restart") {
			t.Errorf("dry-run should not run %q", c)
		}
	}

	// Invalid unit name
	if code, _, _ := runWith(h, "service", "restart", "bad unit"); code != 1 {
		t.Errorf("invalid unit: code=%d, want 1", code)
	}
}

func TestPanelInstallDomainPrompt(t *testing.T) {
	root := t.TempDir()
	setupServiceRoot(t, root, false)

	// Non-TTY without --domain or MEOW_PANEL_DOMAIN fails with required error.
	h := testHost(root, nil, false, &fakeRunner{})
	code, _, errs := runWith(h, "panel", "install", "--dry-run")
	if code != 1 || !strings.Contains(errs, "--domain is required (or set MEOW_PANEL_DOMAIN)") {
		t.Fatalf("non-tty panel install: code=%d err=%q", code, errs)
	}

	// TTY prompts for PANEL_DOMAIN and proceeds with --dry-run.
	hTTY := testHost(root, nil, true, &fakeRunner{})
	var outBuf, errBuf bytes.Buffer
	cmd := NewRootWith(&outBuf, &errBuf, hTTY)
	cmd.SetIn(strings.NewReader("panel.example.com\n1\nadmin@example.com\n\n1\ny\ngate\nprivate-gate-password\n"))
	cmd.SetArgs([]string{"panel", "install", "--dry-run"})
	if _, err := cmd.ExecuteC(); err != nil {
		t.Fatalf("tty panel install: err=%v out=%q errbuf=%q", err, outBuf.String(), errBuf.String())
	}
	if got := outBuf.String(); !strings.Contains(got, "Panel Basic Auth: gate (use supplied password)") ||
		strings.Contains(got, "private-gate-password") {
		t.Fatalf("expected Basic Auth review without the password: %q", got)
	}
	if !strings.Contains(outBuf.String(), "Panel domain") {
		t.Errorf("expected domain prompt in output, got: %q", outBuf.String())
	}
}

func TestPreparedPanelRejectsAccessChangedAfterReview(t *testing.T) {
	root := t.TempDir()
	setupServiceRoot(t, root, false)
	layout := nginx.At(root)
	runner := sys.NewFake()
	manager := &panel.Manager{Layout: layout, Vhosts: site.In(layout), State: state.Store{Root: root}, Runner: runner}
	opts := panel.InstallOptions{Domain: "panel.example.com"}
	if err := os.MkdirAll(layout.VhostDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := manager.Vhosts.Write(opts.Domain, "panel", "", "", "server {\n    listen 443 ssl;\n}\n"); err != nil {
		t.Fatal(err)
	}
	access, err := manager.PlanAccess(opts)
	if err != nil || !access.RetainsHTTPS() {
		t.Fatalf("review should retain HTTPS: %v", err)
	}
	if err := os.Remove(layout.Vhost(opts.Domain)); err != nil {
		t.Fatal(err)
	}
	prepared := preparedPanel{InstallOptions: opts, access: access}
	_, err = prepared.install(context.Background(), manager, nil)
	if err == nil || !strings.Contains(err.Error(), "panel access changed after review") || len(runner.Calls()) != 0 {
		t.Fatalf("stale setup reached apply: err=%v, calls=%v", err, runner.Lines())
	}
}
