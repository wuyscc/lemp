package panel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/hostdb"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

type fakeDistro struct {
	selinuxProxyCalled bool
}

func (f *fakeDistro) SELinuxProxy(context.Context) error {
	f.selinuxProxyCalled = true
	return nil
}

func (f *fakeDistro) NginxFixLabels(context.Context) error { return nil }
func (f *fakeDistro) PHPFPMBin(string) string              { return "" }
func (f *fakeDistro) PHPFPMService(string) string          { return "" }
func (f *fakeDistro) CertbotInstall(context.Context) error { return nil }
func (f *fakeDistro) CertbotTimer() string                 { return "certbot.timer" }

type testEnv struct {
	root   string
	runner *sys.Fake
	out    *bytes.Buffer
	errOut *bytes.Buffer
	ui     *ui.UI
	distro *fakeDistro
	creds  *secrets.Store
	mgr    *Manager
}

func newTestEnv(t *testing.T, dryRun bool, envMap map[string]string) *testEnv {
	t.Helper()
	root := t.TempDir()
	r := sys.NewFake()
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	u := ui.New(ui.Options{
		Out:    out,
		Err:    errOut,
		DryRun: dryRun,
		Runner: r,
	})
	d := &fakeDistro{}
	layout := nginx.At(root)
	if err := os.MkdirAll(layout.VhostDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if envMap == nil {
		envMap = map[string]string{
			"MEOW_SSL_EMAIL":      "a@example.com",
			"MEOW_REMOVE":         "y",
			"MEOW_YES":            "1",
			"MEOW_PANEL_HTPASSWD": "y",
		}
	}
	p := &ui.Prompter{
		UI:     u,
		Getenv: func(k string) string { return envMap[k] },
	}
	credsPath := filepath.Join(root, "creds")
	creds := &secrets.Store{
		Path:   credsPath,
		Sealer: &secrets.Sealer{Path: filepath.Join(root, "creds.key")},
	}
	svcs := svc.Manager{UI: u, Runner: r}
	tx := txn.New(r, u, d, svcs)
	st := state.Store{Root: root}
	cb := &certbot.Manager{
		Runner:   r,
		UI:       u,
		Prompter: p,
		LookupHost: func(context.Context, string) ([]string, error) {
			return []string{"1.2.3.4"}, nil
		},
		LookPath: func(string) (string, error) { return "/usr/bin/certbot", nil },
		Distro:   d,
		Layout:   layout,
		State:    st,
		Svc:      svcs,
		Email:    "a@example.com",
		Yes:      true,
		Root:     root,
	}
	mgr := &Manager{
		BinPath:   filepath.Join(root, "opt", "meow-panel"),
		DataDir:   filepath.Join(root, "var", "lib", "meow-panel"),
		UnitDir:   filepath.Join(root, "units"),
		Arch:      "x86_64",
		Runner:    r,
		UI:        u,
		Prompter:  p,
		Distro:    d,
		Layout:    layout,
		Vhosts:    site.Vhosts{Dir: layout.VhostDir()},
		Txn:       tx,
		Svc:       svcs,
		Login:     &login.Manager{Layout: layout, Store: creds},
		Certbot:   cb,
		State:     st,
		CredsPath: credsPath,
	}
	r.On(mgr.BinPath+" setup-admin -data "+mgr.DataDir+" -user admin -state-db "+filepath.Join(root, hostdb.Path), sys.Result{Stdout: []byte(`{"created":false}`)}, nil)
	r.On(mgr.BinPath+" setup-admin -data "+mgr.DataDir+" -user meowadmin -state-db "+filepath.Join(root, hostdb.Path), sys.Result{Stdout: []byte(`{"created":true,"username":"meowadmin"}`)}, nil)
	return &testEnv{
		root:   root,
		runner: r,
		out:    out,
		errOut: errOut,
		ui:     u,
		distro: d,
		creds:  creds,
		mgr:    mgr,
	}
}

func writeEnvJSON(t *testing.T, st state.Store) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(st.EnvFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.EnvFile(), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFakeBin(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-bin")
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho fake-panel\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func stubSuccessCommands(r *sys.Fake) {
	r.On("id lemp", sys.Result{}, errors.New("no such user"))
	r.On("nginx -t", sys.Result{}, nil)
}

func TestPanelInstallValidationAndDryRun(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, false, nil)
	fakeBin := writeFakeBin(t, e.root)

	if err := e.mgr.Install(ctx, InstallOptions{Domain: "bad_domain", Binary: fakeBin}); err == nil {
		t.Fatal("expected bad domain rejected")
	}
	if err := e.mgr.Install(ctx, InstallOptions{Binary: fakeBin}); err == nil {
		t.Fatal("expected missing domain rejected")
	}
	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: fakeBin}); err == nil {
		t.Fatal("expected error without env.json")
	}
	writeEnvJSON(t, e.mgr.State)
	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: filepath.Join(e.root, "nope")}); err == nil {
		t.Fatal("expected missing binary file rejected")
	}

	// Foreign vhost not overwritten.
	conf := e.mgr.Layout.Vhost("panel.example.com")
	if err := os.WriteFile(conf, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: fakeBin}); err == nil {
		t.Fatal("expected foreign vhost not overwritten")
	}
	_ = os.Remove(conf)

	// Dry-run writes nothing.
	dry := newTestEnv(t, true, nil)
	writeEnvJSON(t, dry.mgr.State)
	dryBin := writeFakeBin(t, dry.root)
	if err := dry.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: dryBin}); err != nil {
		t.Fatalf("dry-run install failed: %v", err)
	}
	if _, err := os.Stat(dry.mgr.Layout.Vhost("panel.example.com")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write vhost")
	}
	if _, err := os.Stat(dry.mgr.UnitDir); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write units")
	}
}

func TestPanelInstallReinstallPasswdRemove(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	fakeBin := writeFakeBin(t, e.root)
	stubSuccessCommands(e.runner)

	if d, err := e.mgr.Domain(); err != nil || d != "" {
		t.Fatalf("Domain() before install = (%q, %v), want (\"\", nil)", d, err)
	}

	if err := e.mgr.Install(ctx, InstallOptions{Domain: "Panel.Example.com", Binary: fakeBin}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	if d, err := e.mgr.Domain(); err != nil || d != "panel.example.com" {
		t.Fatalf("Domain() = (%q, %v), want panel.example.com", d, err)
	}

	st, err := os.Stat(e.mgr.BinPath)
	if err != nil {
		t.Fatalf("stat binary: %v", err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("binary mode = %o, want 755", st.Mode().Perm())
	}

	for _, unit := range []string{"meow-panel.service", "meow-helper.service"} {
		b, err := os.ReadFile(filepath.Join(e.mgr.UnitDir, unit))
		if err != nil {
			t.Fatalf("read unit %s: %v", unit, err)
		}
		if !strings.Contains(string(b), "ExecStart="+e.mgr.BinPath) {
			t.Fatalf("%s missing ExecStart=%s:\n%s", unit, e.mgr.BinPath, string(b))
		}
	}

	conf := e.mgr.Layout.Vhost("panel.example.com")
	vhostBytes, err := os.ReadFile(conf)
	if err != nil {
		t.Fatalf("read vhost: %v", err)
	}
	vhostStr := string(vhostBytes)
	if !strings.HasPrefix(vhostStr, "# meow-lemp: type=panel php=-\n") {
		t.Fatalf("unexpected vhost header:\n%s", vhostStr)
	}
	ht := e.mgr.Layout.Htpasswd("panel")
	if !strings.Contains(vhostStr, "auth_basic_user_file "+ht+";") {
		t.Fatalf("vhost missing auth_basic_user_file:\n%s", vhostStr)
	}

	ht1, err := os.ReadFile(ht)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(ht1), "panel:") {
		t.Fatalf("unexpected htpasswd content: %q", string(ht1))
	}
	pass1, ok, err := e.creds.Get("panel_htpasswd_password")
	if err != nil || !ok || pass1 == "" {
		t.Fatalf("expected panel_htpasswd_password in creds, got (%q, %v, %v)", pass1, ok, err)
	}
	if !e.distro.selinuxProxyCalled {
		t.Fatal("expected SELinuxProxy to be called")
	}

	// Re-install keeps existing htpasswd.
	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: fakeBin}); err != nil {
		t.Fatalf("re-install failed: %v", err)
	}
	ht2, err := os.ReadFile(ht)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ht1, ht2) {
		t.Fatal("re-install must keep existing htpasswd")
	}

	// Passwd rotates htpasswd and saves a second password.
	newPass, err := e.mgr.Passwd(ctx)
	if err != nil {
		t.Fatalf("Passwd failed: %v", err)
	}
	if newPass == "" {
		t.Fatal("expected non-empty rotated password")
	}
	ht3, err := os.ReadFile(ht)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ht1, ht3) {
		t.Fatal("expected htpasswd to change after Passwd")
	}
	pass2, ok, err := e.creds.Get("panel_htpasswd_password")
	if err != nil || !ok || pass2 != newPass || pass2 == pass1 {
		t.Fatalf("expected rotated password %q != %q in creds, got (%q, %v, %v)", newPass, pass1, pass2, ok, err)
	}

	// Remove fails on bad nginx config and rolls back.
	e.runner.On("nginx -t", sys.Result{}, errors.New("nginx -t failed"))
	if err := e.mgr.Remove(ctx); err == nil {
		t.Fatal("expected Remove to fail when nginx -t fails")
	}
	for _, p := range []string{conf, ht, e.mgr.BinPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %s kept after rollback: %v", p, err)
		}
	}
	for _, line := range e.runner.Lines() {
		if strings.Contains(line, "disable --now") {
			t.Fatalf("services should not be stopped on rollback, got %q", line)
		}
	}

	// Remove succeeds and cleans up.
	e.runner.On("nginx -t", sys.Result{}, nil)
	if err := e.mgr.Remove(ctx); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	for _, p := range []string{
		conf,
		ht,
		e.mgr.BinPath,
		filepath.Join(e.mgr.UnitDir, "meow-panel.service"),
		filepath.Join(e.mgr.UnitDir, "meow-helper.service"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed after Remove", p)
		}
	}
	if _, err := e.mgr.Passwd(ctx); err == nil {
		t.Fatal("expected Passwd after Remove to fail")
	}

	// Install fails on bad nginx config and rolls back new vhost.
	e.runner.On("nginx -t", sys.Result{}, errors.New("nginx -t failed"))
	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: fakeBin}); err == nil {
		t.Fatal("expected Install to fail when nginx -t fails")
	}
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Fatal("expected new vhost rolled back on nginx -t failure")
	}
}

func makePanelTarGz(t *testing.T, content []byte, names ...string) []byte {
	t.Helper()
	if len(names) == 0 {
		names = []string{"meow-panel"}
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPanelInstallRejectsMalformedRelease(t *testing.T) {
	for _, tt := range []struct {
		name  string
		files []string
		want  string
	}{
		{"duplicate panel", []string{"meow-panel", "nested/meow-panel"}, "duplicate entry for meow-panel"},
		{"unsafe entry after panel", []string{"meow-panel", "../unrelated"}, "unsafe path"},
		{"missing panel", []string{"meow"}, "The tarball has no meow-panel binary."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tgz := makePanelTarGz(t, []byte("panel content"), tt.files...)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/meowlemp-linux-amd64.tar.gz":
					_, _ = w.Write(tgz)
				case "/meowlemp-linux-amd64.tar.gz.sha256":
					_, _ = fmt.Fprintf(w, "%x  meowlemp-linux-amd64.tar.gz\n", sha256.Sum256(tgz))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			e := newTestEnv(t, false, nil)
			writeEnvJSON(t, e.mgr.State)
			e.mgr.PanelURL = srv.URL
			e.mgr.HTTP = srv.Client()
			stubSuccessCommands(e.runner)
			err := e.mgr.Install(context.Background(), InstallOptions{Domain: "panel.example.com"})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Install error = %v, want %q", err, tt.want)
			}
			for _, path := range []string{e.mgr.BinPath, e.mgr.BinPath + ".new"} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("stat %s: %v, want no file", path, err)
				}
			}
		})
	}
}

func TestPanelInstallFetchTarball(t *testing.T) {
	ctx := context.Background()
	wantBin := []byte("#!/bin/sh\necho fetched-panel\n")
	tgz := makePanelTarGz(t, wantBin, "nested/meow-panel")
	sum := sha256.Sum256(tgz)
	sumHex := hex.EncodeToString(sum[:])

	badSum := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/custom/meowlemp-linux-amd64.tar.gz":
			http.Redirect(w, r, "/files/panel.tar.gz", http.StatusFound)
		case "/files/panel.tar.gz":
			_, _ = w.Write(tgz)
		case "/custom/meowlemp-linux-amd64.tar.gz.sha256":
			http.Redirect(w, r, "/checksums/panel.sha256", http.StatusFound)
		case "/checksums/panel.sha256":
			if badSum {
				_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  meowlemp-linux-amd64.tar.gz\n"))
				return
			}
			_, _ = fmt.Fprintf(w, "%s  meowlemp-linux-amd64.tar.gz\n", sumHex)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Checksum mismatch fails cleanly.
	badSum = true
	eBad := newTestEnv(t, false, nil)
	writeEnvJSON(t, eBad.mgr.State)
	eBad.mgr.PanelURL = srv.URL + "/custom/"
	eBad.mgr.HTTP = srv.Client()
	stubSuccessCommands(eBad.runner)
	if err := eBad.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com"}); err == nil || !strings.Contains(err.Error(), "Panel checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}

	// Valid checksum downloads, verifies, extracts, and installs.
	badSum = false
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	e.mgr.PanelURL = srv.URL + "/custom/"
	e.mgr.HTTP = srv.Client()
	stubSuccessCommands(e.runner)
	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com"}); err != nil {
		t.Fatalf("Install with fetch failed: %v", err)
	}
	gotBin, err := os.ReadFile(e.mgr.BinPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBin, wantBin) {
		t.Fatalf("installed binary = %q, want %q", gotBin, wantBin)
	}
}

func TestPanelInstallReplacesLegacyMeowBinAndRestartsActive(t *testing.T) {
	ctx := context.Background()
	wantBin := []byte("#!/bin/sh\necho new-go-panel\n")
	tgz := makePanelTarGz(t, wantBin)
	sum := sha256.Sum256(tgz)
	sumHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meowlemp-linux-amd64.tar.gz":
			_, _ = w.Write(tgz)
		case "/meowlemp-linux-amd64.tar.gz.sha256":
			_, _ = fmt.Fprintf(w, "%s  meowlemp-linux-amd64.tar.gz\n", sumHex)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	e.mgr.PanelURL = srv.URL
	e.mgr.HTTP = srv.Client()
	stubSuccessCommands(e.runner)

	// Pre-populate BinPath with a relocated legacy -meow-bin panel binary.
	if err := os.MkdirAll(filepath.Dir(e.mgr.BinPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.mgr.BinPath, []byte("#!/bin/sh\necho -meow-bin\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com"}); err != nil {
		t.Fatalf("Install over legacy -meow-bin failed: %v", err)
	}
	gotBin, err := os.ReadFile(e.mgr.BinPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBin, wantBin) {
		t.Fatalf("installed binary = %q, want %q", gotBin, wantBin)
	}

	lines := strings.Join(e.runner.Lines(), "\n")
	for _, want := range []string{"systemctl restart meow-helper", "systemctl restart meow-panel"} {
		if !strings.Contains(lines, want) {
			t.Errorf("expected %q in runner calls:\n%s", want, lines)
		}
	}
}

func TestInstallContinuesOnCertbotFailure(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	ctx := context.Background()
	fakeBin := filepath.Join(e.root, "src-meow-panel")
	if err := os.WriteFile(fakeBin, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	stubSuccessCommands(e.runner)
	e.runner.On("certbot --nginx -d panel.example.com --redirect --non-interactive --agree-tos -m a@example.com",
		sys.Result{ExitCode: 1}, errors.New("403 unauthorized"))

	access, err := e.mgr.InstallWithResult(ctx, InstallOptions{Domain: "panel.example.com", Binary: fakeBin})
	if err != nil {
		t.Fatalf("Install should succeed with warning when certbot fails, got: %v", err)
	}
	if access.URL() != "" || access.RetryHTTPS() != "sudo meow ssl panel.example.com" {
		t.Fatalf("unexpected pending HTTPS outcome: %+v", access)
	}
	if !strings.Contains(e.errOut.String(), "HTTPS certificate could not be issued") ||
		!strings.Contains(e.errOut.String(), "meow ssl panel.example.com") {
		t.Fatalf("expected certbot warning with 'meow ssl' hint, got err:\n%s", e.errOut.String())
	}
	if strings.Contains(e.out.String(), "http://panel.example.com/") || !strings.Contains(e.out.String(), "HTTPS needs attention") {
		t.Fatalf("expected pending HTTPS in Panel summary, got out:\n%s", e.out.String())
	}
	vhost, err := e.mgr.Vhosts.Read("panel.example.com")
	if err != nil || !strings.Contains(vhost, `if ($scheme = http) { return 503; }`) {
		t.Fatalf("expected a gated panel vhost, got %v", err)
	}
}

func TestPanelInstallCustomAuthAndNoHTPasswd(t *testing.T) {
	e := newTestEnv(t, false, map[string]string{
		"MEOW_SSL_EMAIL":        "a@example.com",
		"MEOW_YES":              "1",
		"MEOW_PANEL_HTPASSWD":   "0",
		"MEOW_PANEL_ADMIN_USER": "meowadmin",
		"MEOW_PANEL_ADMIN_PASS": "supersecret123",
	})
	writeEnvJSON(t, e.mgr.State)
	ctx := context.Background()
	fakeBin := writeFakeBin(t, e.root)
	stubSuccessCommands(e.runner)

	if err := e.mgr.Install(ctx, InstallOptions{Domain: "panel.example.com", Binary: fakeBin}); err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if _, err := os.Stat(e.mgr.Layout.Htpasswd("panel")); !os.IsNotExist(err) {
		t.Fatalf("expected no htpasswd file when MEOW_PANEL_HTPASSWD=0")
	}
	vhost, err := os.ReadFile(e.mgr.Layout.Vhost("panel.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(vhost), "auth_basic") {
		t.Fatalf("expected no auth_basic in vhost when htpasswd disabled, got:\n%s", string(vhost))
	}
	lines := strings.Join(e.runner.Lines(), "\n")
	if !strings.Contains(lines, "useradd --system --user-group --home-dir "+e.mgr.DataDir+" --no-create-home --shell /usr/sbin/nologin lemp") {
		t.Fatalf("expected lemp user creation, got:\n%s", lines)
	}
	if !strings.Contains(lines, "setup-admin -data "+e.mgr.DataDir+" -user meowadmin") || strings.Contains(lines, "supersecret123") {
		t.Fatalf("expected a setup-admin call with the custom username and no secret in argv")
	}
}

func TestInstallExplicitHTTP(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	stubSuccessCommands(e.runner)
	opts := InstallOptions{Domain: "panel.example.com", Binary: writeFakeBin(t, e.root), HTTP: true}
	access, err := e.mgr.InstallWithResult(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if access.URL() != "http://panel.example.com/" || access.RetryHTTPS() != "" {
		t.Fatalf("unexpected HTTP outcome: %+v", access)
	}
	vhost, err := e.mgr.Vhosts.Read(opts.Domain)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(vhost, "Strict-Transport-Security") || strings.Contains(vhost, "return 503") ||
		!strings.Contains(vhost, "proxy_pass http://127.0.0.1:8443;") {
		t.Fatalf("unexpected HTTP vhost:\n%s", vhost)
	}
	if !strings.Contains(e.out.String(), "http://panel.example.com/") || !strings.Contains(e.errOut.String(), "plaintext") {
		t.Fatal("missing explicit HTTP result or plaintext notice")
	}
	for _, call := range e.runner.Calls() {
		if call.Name == "certbot" {
			t.Fatal("Certbot ran in explicit HTTP mode")
		}
	}
}

func TestInstallPreservesTLSVhost(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	stubSuccessCommands(e.runner)
	opts := InstallOptions{Domain: "panel.example.com", Binary: writeFakeBin(t, e.root)}
	if err := e.mgr.Vhosts.Write(opts.Domain, "panel", "", "", "server {\n    listen 443 ssl;\n    server_name panel.example.com;\n}\n"); err != nil {
		t.Fatal(err)
	}
	before, err := e.mgr.Vhosts.Read(opts.Domain)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.mgr.Install(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	after, err := e.mgr.Vhosts.Read(opts.Domain)
	if err != nil || after != before {
		t.Fatalf("working TLS vhost overwritten: %v", err)
	}
	if !strings.Contains(e.out.String(), "https://panel.example.com/") {
		t.Fatal("missing HTTPS URL")
	}
	for _, call := range e.runner.Calls() {
		if call.Name == "certbot" {
			t.Fatal("reinstall requested another certificate")
		}
	}
}

func TestInstallUsesPreparedACMEContact(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	stubSuccessCommands(e.runner)
	opts := InstallOptions{
		Domain: "panel.example.com", Binary: writeFakeBin(t, e.root),
		ACMEmail: "prepared@example.com",
	}
	access, err := e.mgr.InstallWithResult(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if access.URL() != "https://panel.example.com/" || access.RetryHTTPS() != "" || !access.RenewalActive {
		t.Fatalf("unexpected HTTPS outcome: %+v", access)
	}
	calls := strings.Join(e.runner.Lines(), "\n")
	if !strings.Contains(calls, "certbot --nginx -d panel.example.com --redirect --non-interactive --agree-tos -m prepared@example.com") {
		t.Fatal("Certbot did not receive the contact collected during planning")
	}
	if !strings.Contains(e.out.String(), "https://panel.example.com/") ||
		!strings.Contains(e.out.String(), "Automatic renewal") || !strings.Contains(e.out.String(), "Active") {
		t.Fatal("summary did not report HTTPS access and active renewal")
	}
}

func TestInstallDoesNotPrintBasicAuthPassword(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	stubSuccessCommands(e.runner)
	const password = "provided-basic-auth-secret"
	enabled := true
	opts := InstallOptions{
		Domain: "panel.example.com", Binary: writeFakeBin(t, e.root),
		HTTP: true, HTPasswd: &enabled, HTPasswdPass: password,
	}
	if err := e.mgr.Install(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.out.String()+e.errOut.String(), password) {
		t.Fatal("Basic Auth password was printed during panel installation")
	}
	stored, ok, err := e.creds.Get("panel_htpasswd_password")
	if err != nil || !ok || stored != password {
		t.Fatal("provided Basic Auth password was not saved")
	}
	if !strings.Contains(e.out.String(), e.mgr.credsPath()) {
		t.Fatal("panel summary did not identify the credential store")
	}
}

func TestInstallShowsHTTPSWhenRenewalSetupFails(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	stubSuccessCommands(e.runner)
	e.mgr.Certbot.HookPath = filepath.Join(writeFakeBin(t, e.root), "deploy.sh")
	opts := InstallOptions{
		Domain: "panel.example.com", Binary: writeFakeBin(t, e.root), ACMEmail: "prepared@example.com",
	}
	access, err := e.mgr.InstallWithResult(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if access.URL() != "https://panel.example.com/" || access.RetryHTTPS() != "" || access.RenewalStatus() != "Not verified" {
		t.Fatalf("unexpected HTTPS outcome: %+v", access)
	}
	if !strings.Contains(e.errOut.String(), "renewal setup incomplete") || strings.Contains(e.errOut.String(), "certificate could not be issued") {
		t.Fatal("warning did not distinguish successful issuance from renewal setup failure")
	}
}
