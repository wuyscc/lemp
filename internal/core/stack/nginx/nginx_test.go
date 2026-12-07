package nginx

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestLayoutDefault(t *testing.T) {
	l := Layout{}
	got := []string{l.MainConf(), l.VhostDir(), l.Vhost("a.example.com"), l.TuneConf(), l.Snippets(), l.Htpasswd("pma")}
	want := []string{
		"/etc/nginx/nginx.conf", "/etc/nginx/conf.d", "/etc/nginx/conf.d/a.example.com.conf",
		"/etc/nginx/conf.d/00-lemp.conf", "/etc/nginx/conf.d/snippets", "/etc/nginx/.htpasswd-pma",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestLayoutOverride(t *testing.T) {
	l := Layout{Dir: "/tmp/x/ngx"}
	got := []string{l.MainConf(), l.VhostDir(), l.Vhost("a.example.com"), l.TuneConf(), l.Snippets(), l.Htpasswd("panel")}
	want := []string{
		"/tmp/x/ngx/nginx.conf", "/tmp/x/ngx/conf.d", "/tmp/x/ngx/conf.d/a.example.com.conf",
		"/tmp/x/ngx/conf.d/00-lemp.conf", "/tmp/x/ngx/conf.d/snippets", "/tmp/x/ngx/.htpasswd-panel",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// stubDistro runs a marker command per call so the Fake sees the whole order.
type stubDistro struct {
	u *ui.UI
}

func (s stubDistro) mark(ctx context.Context, name string) error {
	return s.u.Run(ctx, name, sys.Cmd{Name: "stub", Args: []string{name}})
}
func (s stubDistro) NginxRepo(ctx context.Context, track string) error {
	if track != "" {
		return s.mark(ctx, "repo:"+track)
	}
	return s.mark(ctx, "repo")
}
func (s stubDistro) NginxFixLabels(ctx context.Context) error { return s.mark(ctx, "fixlabels") }
func (s stubDistro) FirewallOpen(ctx context.Context) error   { return s.mark(ctx, "firewall") }
func (s stubDistro) PkgInstall(ctx context.Context, desc string, pkgs ...string) error {
	return s.u.Run(ctx, desc, sys.Cmd{Name: "pkg", Args: pkgs})
}

func setup(t *testing.T, dry bool) (Installer, *sys.Fake, string, *bytes.Buffer) {
	t.Helper()
	f := sys.NewFake()
	out := &bytes.Buffer{}
	u := ui.New(ui.Options{Out: out, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: f, DryRun: dry})
	root := t.TempDir()
	return Installer{
		D:     stubDistro{u: u},
		S:     svc.Manager{UI: u, Runner: f},
		UI:    u,
		State: state.Store{Root: root, SitesRootEnv: "/srv/sites"},
	}, f, root, out
}

func TestTest(t *testing.T) {
	i, f, _, _ := setup(t, false)
	if err := i.Test(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"nginx -t", "stub fixlabels"}
	if got := f.Lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestTestFailureSkipsFixLabels(t *testing.T) {
	i, f, _, _ := setup(t, false)
	f.On("nginx -t", sys.Result{}, errors.New("boom"))
	if err := i.Test(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if got := f.Lines(); !reflect.DeepEqual(got, []string{"nginx -t"}) {
		t.Fatalf("got %v", got)
	}
}

func TestInstall(t *testing.T) {
	i, f, root, out := setup(t, false)
	stock := At(root).Vhost("default")
	if err := os.MkdirAll(filepath.Dir(stock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stock, []byte("server { listen 80; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := i.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"stub repo",
		"pkg nginx",
		"stub firewall",
		"nginx -t",
		"stub fixlabels",
		"systemctl enable --now nginx",
	}
	if got := f.Lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if _, err := os.Stat(stock); !os.IsNotExist(err) {
		t.Fatalf("stock default.conf should be removed (err=%v)", err)
	}
	b, err := os.ReadFile(At(root).DefaultVhost())
	if err != nil {
		t.Fatalf("default fallback vhost not written: %v", err)
	}
	for _, wantSub := range []string{"listen 80 default_server;", "listen 443 ssl default_server;", "return 444;", "ssl_reject_handshake on;"} {
		if !strings.Contains(string(b), wantSub) {
			t.Errorf("00-default.conf missing %q:\n%s", wantSub, b)
		}
	}
	if fi, err := os.Stat(filepath.Join(root, "/srv/sites")); err != nil || !fi.IsDir() {
		t.Fatalf("sites root not created: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte("nginx")) {
		t.Fatalf("no title in output: %q", out.String())
	}
}

func TestInstallTestFailureDoesNotEnable(t *testing.T) {
	i, f, _, _ := setup(t, false)
	f.On("nginx -t", sys.Result{}, errors.New("boom"))
	err := i.Install(context.Background())
	if err == nil {
		t.Fatal("want error")
	}
	for _, l := range f.Lines() {
		if l == "systemctl enable --now nginx" {
			t.Fatal("nginx enabled despite failing test")
		}
	}
}

func TestInstallDryRun(t *testing.T) {
	i, f, root, _ := setup(t, true)
	stock := At(root).Vhost("default")
	if err := os.MkdirAll(filepath.Dir(stock), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stock, []byte("stock\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := i.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.Lines(); len(got) != 0 {
		t.Fatalf("dry-run ran %v", got)
	}
	if _, err := os.Stat(stock); err != nil {
		t.Fatalf("dry-run removed stock default.conf: %v", err)
	}
	if _, err := os.Stat(At(root).DefaultVhost()); !os.IsNotExist(err) {
		t.Fatalf("dry-run created 00-default.conf (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(root, "/srv/sites")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created dir (err=%v)", err)
	}
}

func TestInstallCancelled(t *testing.T) {
	i, f, _, _ := setup(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := i.Install(ctx); err == nil {
		t.Fatal("want ctx error")
	}
	if len(f.Lines()) != 0 {
		t.Fatalf("ran %v", f.Lines())
	}
}

func TestAtPrefixesRoot(t *testing.T) {
	l := At("/tmp/r")
	if l.Dir != "/tmp/r/etc/nginx" || l.TuneConf() != "/tmp/r/etc/nginx/conf.d/00-lemp.conf" {
		t.Errorf("%+v %s", l, l.TuneConf())
	}
	if At("").Dir != "/etc/nginx" {
		t.Error("At(\"\") must be /etc/nginx")
	}
}

func TestInstallMainlineTrack(t *testing.T) {
	i, f, _, _ := setup(t, false)
	i.Track = "mainline"
	if err := i.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.Lines()[0]; got != "stub repo:mainline" {
		t.Fatalf("first call = %q, want stub repo:mainline", got)
	}
}
