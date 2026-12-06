package php

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/distro"
	"meow/internal/core/osinfo"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

// stubDistro marks each distro step as a command so the Fake sees the order.
type stubDistro struct {
	distro.Distro
	u      *ui.UI
	exists bool
}

func (s stubDistro) mark(ctx context.Context, name string) error {
	return s.u.Run(ctx, name, sys.Cmd{Name: "stub", Args: []string{name}})
}
func (s stubDistro) Info() osinfo.Info {
	return osinfo.Info{ID: "debian", Version: "12", Family: "debian"}
}
func (s stubDistro) PHPRepo(ctx context.Context) error { return s.mark(ctx, "repo") }
func (s stubDistro) PkgExists(ctx context.Context, p string) bool {
	s.mark(ctx, "exists "+p)
	return s.exists
}
func (s stubDistro) PHPInstall(ctx context.Context, v string) error { return s.mark(ctx, "install "+v) }
func (s stubDistro) PHPPost(ctx context.Context, v string) error    { return s.mark(ctx, "post "+v) }
func (s stubDistro) PHPFPMService(v string) string                  { return "php" + v + "-fpm" }
func (s stubDistro) PHPFPMBin(v string) string                      { return "/usr/sbin/php-fpm" + v }
func (s stubDistro) PHPPoolFile(v string) string                    { return "/etc/php/" + v + "/fpm/pool.d/www.conf" }
func (s stubDistro) PHPIniDir(v string) string                      { return "/etc/php/" + v + "/fpm/conf.d" }
func (s stubDistro) NginxFixLabels(ctx context.Context) error       { return nil }

type env struct {
	f    *sys.Fake
	u    *ui.UI
	d    stubDistro
	root string
	ini  Ini
	cfg  Cfg
	inst Installer
}

func newEnv(t *testing.T, dry bool) *env {
	t.Helper()
	f := sys.NewFake()
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: f, DryRun: dry})
	root := t.TempDir()
	d := stubDistro{u: u, exists: true}
	s := svc.Manager{UI: u, Runner: f}
	ini := Ini{D: d, Root: root}
	return &env{
		f: f, u: u, d: d, root: root, ini: ini,
		cfg:  Cfg{Ini: ini, Layout: nginx.Layout{Dir: filepath.Join(root, "etc/nginx")}, Txn: txn.New(f, u, distro.Host{D: d, S: s}), D: d, S: s, Root: root},
		inst: Installer{D: d, S: s, UI: u, Runner: f, Ini: ini, Root: root},
	}
}

func (e *env) path(p string) string { return filepath.Join(e.root, p) }

func (e *env) write(t *testing.T, p, s string, mode os.FileMode) string {
	t.Helper()
	full := e.path(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
	return full
}

func (e *env) read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(e.path(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *env) exists(p string) bool {
	_, err := os.Stat(e.path(p))
	return err == nil
}

func eq(t *testing.T, name string, got, want any) {
	t.Helper()
	if !equal(got, want) {
		t.Errorf("%s:\n got %#v\nwant %#v", name, got, want)
	}
}
