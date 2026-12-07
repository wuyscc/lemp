package composer

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type fakeDistro struct {
	pkgInstalled []string
}

func (f *fakeDistro) PHPCLI(ver string) string { return "php" + ver }
func (f *fakeDistro) PkgInstall(_ context.Context, _ string, pkgs ...string) error {
	f.pkgInstalled = append(f.pkgInstalled, pkgs...)
	return nil
}

type fakeHTTP struct {
	routes map[string][]byte
}

func (f *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	b, ok := f.routes[req.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(b))}, nil
}

type fakeRunner struct {
	cmds    []sys.Cmd
	onSetup func(bin string)
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.cmds = append(f.cmds, c)
	if f.onSetup != nil && len(c.Args) > 0 && strings.HasSuffix(c.Args[0], "setup.php") {
		var dir, name string
		for _, a := range c.Args {
			if v, ok := strings.CutPrefix(a, "--install-dir="); ok {
				dir = v
			}
			if v, ok := strings.CutPrefix(a, "--filename="); ok {
				name = v
			}
		}
		if dir != "" && name != "" {
			f.onSetup(filepath.Join(dir, name))
		}
	}
	return sys.Result{}, nil
}

func TestInstallAndRun(t *testing.T) {
	setupBytes := []byte("<?php // composer-installer\n")
	sum := sha512.Sum384(setupBytes)
	sig := hex.EncodeToString(sum[:])

	hc := &fakeHTTP{routes: map[string][]byte{
		sigURL:       []byte(sig + "\n"),
		installerURL: setupBytes,
	}}
	dir := t.TempDir()
	bin := filepath.Join(dir, "composer")
	runner := &fakeRunner{
		onSetup: func(p string) {
			_ = os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)
		},
	}
	d := &fakeDistro{}
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, Runner: runner})
	m := &Manager{
		Bin:        bin,
		HTTP:       hc,
		Runner:     runner,
		UI:         u,
		Distro:     d,
		DefaultPHP: "8.3",
		LookPath:   func(string) (string, error) { return "", errors.New("not found") },
	}

	if err := m.Install(context.Background(), ""); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("composer binary not placed: %v", err)
	}
	if len(d.pkgInstalled) != 1 || d.pkgInstalled[0] != "unzip" {
		t.Fatalf("expected unzip installed, got %v", d.pkgInstalled)
	}

	installer := runner.cmds[len(runner.cmds)-1]
	home := "COMPOSER_HOME=" + filepath.Dir(installer.Args[0])
	if !slices.Contains(installer.Env, home) || slices.Contains(installer.Args, "--quiet") {
		t.Fatal("installer must have a private Composer home and visible diagnostics")
	}

	// Already installed -> keeps it without re-running
	before := len(runner.cmds)
	if err := m.Install(context.Background(), "8.3"); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if len(runner.cmds) != before {
		t.Fatalf("expected no runner calls when already installed")
	}

	// Bad signature refused
	_ = os.Remove(bin)
	hc.routes[sigURL] = []byte("bad\n")
	if err := m.Install(context.Background(), "8.3"); err == nil {
		t.Fatal("expected bad signature error")
	}
	if _, err := os.Stat(bin); !os.IsNotExist(err) {
		t.Fatal("expected composer not installed on bad sig")
	}

	// Run
	if err := m.Run(context.Background(), "8.3", "create-project", "laravel/laravel"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	last := runner.cmds[len(runner.cmds)-1]
	if last.Name != "php8.3" || len(last.Args) < 2 || last.Args[0] != bin || last.Args[1] != "create-project" {
		t.Fatalf("unexpected Run cmd: %+v", last)
	}
	if len(last.Env) == 0 || last.Env[0] != "COMPOSER_ALLOW_SUPERUSER=1" {
		t.Fatalf("expected COMPOSER_ALLOW_SUPERUSER=1, got %v", last.Env)
	}
}
