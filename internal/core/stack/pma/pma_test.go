package pma

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

type fakeDistro struct{}

func (fakeDistro) PHPSock(ver string) string                         { return "/run/php/php" + ver + "-fpm.sock" }
func (fakeDistro) SELinuxPath(context.Context, string, string) error { return nil }
func (fakeDistro) NginxFixLabels(context.Context) error              { return nil }
func (fakeDistro) PHPFPMBin(ver string) string                       { return "php-fpm" + ver }
func (fakeDistro) PHPFPMService(ver string) string                   { return "php" + ver + "-fpm" }

type fakeSvc struct{ reloaded []string }

func (f *fakeSvc) Reload(_ context.Context, s string) error {
	f.reloaded = append(f.reloaded, s)
	return nil
}
func (f *fakeSvc) Restart(_ context.Context, s string) error { return nil }

type fakeHTTP struct {
	routes map[string]struct {
		status int
		body   []byte
	}
}

func (f *fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	r, ok := f.routes[req.URL.String()]
	if !ok {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("not found")),
		}, nil
	}
	st := r.status
	if st == 0 {
		st = http.StatusOK
	}
	return &http.Response{
		StatusCode: st,
		Body:       io.NopCloser(bytes.NewReader(r.body)),
	}, nil
}

type fakeRunner struct {
	nginxFail bool
	cmds      []sys.Cmd
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.cmds = append(f.cmds, c)
	if c.Name == "nginx" && len(c.Args) > 0 && c.Args[0] == "-t" && f.nginxFail {
		return sys.Result{ExitCode: 1}, errors.New("nginx -t failed")
	}
	if c.Name == "tar" {
		// Unpack test archive minimally by creating index.php and setup/
		var dest string
		for i := 0; i < len(c.Args)-1; i++ {
			if c.Args[i] == "-C" {
				dest = c.Args[i+1]
				break
			}
		}
		if dest != "" {
			_ = os.MkdirAll(filepath.Join(dest, "setup"), 0o755)
			_ = os.WriteFile(filepath.Join(dest, "index.php"), []byte("<?php // pma\n"), 0o644)
		}
	}
	return sys.Result{}, nil
}

func makeTarGz(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	content := []byte("<?php // pma\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: "phpMyAdmin-5.2.1-all-languages/index.php",
		Mode: 0o644,
		Size: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gw.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func setupPMA(t *testing.T, env map[string]string, runner *fakeRunner, httpClient HTTPDoer) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	layout := nginx.Layout{Dir: filepath.Join(dir, "etc/nginx")}
	store := &secrets.Store{
		Path:   filepath.Join(dir, "creds.enc"),
		Sealer: &secrets.Sealer{Path: filepath.Join(dir, "key")},
	}
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, Runner: runner})
	svc := &fakeSvc{}
	tx := txn.New(runner, u, fakeDistro{}, svc)
	p := &ui.Prompter{
		UI: u,
		Getenv: func(k string) string {
			return env[k]
		},
	}
	m := &Manager{
		Root:       dir,
		HTTP:       httpClient,
		Runner:     runner,
		UI:         u,
		Prompter:   p,
		Distro:     fakeDistro{},
		Layout:     layout,
		Vhosts:     site.Vhosts{Dir: layout.VhostDir(), SitesRoot: filepath.Join(dir, "var/www")},
		Txn:        tx,
		Login:      &login.Manager{Layout: layout, Store: store},
		DefaultPHP: "8.3",
		Rand:       bytes.NewReader(bytes.Repeat([]byte{0xab}, 32)),
	}
	return m, dir
}

func TestInstallAndChecksum(t *testing.T) {
	tgz, sum := makeTarGz(t)
	url := "https://files.phpmyadmin.net/phpMyAdmin/5.2.1/phpMyAdmin-5.2.1-all-languages.tar.gz"
	hc := &fakeHTTP{routes: map[string]struct {
		status int
		body   []byte
	}{
		versionURL:      {body: []byte(`{"version":"5.2.1"}`)},
		url:             {body: tgz},
		url + ".sha256": {body: []byte(sum + "  phpMyAdmin-5.2.1-all-languages.tar.gz\n")},
	}}

	runner := &fakeRunner{}
	m, dir := setupPMA(t, nil, runner, hc)

	if m.Installed() {
		t.Fatal("expected not installed initially")
	}
	if err := m.Install(context.Background()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !m.Installed() {
		t.Fatal("expected Installed() == true")
	}

	pmaDir := filepath.Join(dir, defaultDir)
	if _, err := os.Stat(filepath.Join(pmaDir, "setup")); !os.IsNotExist(err) {
		t.Fatal("expected setup directory removed")
	}
	cfg, err := os.ReadFile(filepath.Join(pmaDir, "config.inc.php"))
	if err != nil {
		t.Fatalf("read config.inc.php: %v", err)
	}
	if !strings.Contains(string(cfg), strings.Repeat("ab", 16)) {
		t.Fatalf("expected deterministic blowfish secret in config.inc.php, got:\n%s", cfg)
	}
	if _, err := os.Stat(m.Layout.Htpasswd("pma")); err != nil {
		t.Fatalf("expected htpasswd-pma: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.Layout.Snippets(), "pma.conf")); err != nil {
		t.Fatalf("expected pma.conf snippet: %v", err)
	}

	// Idempotent re-install keeps existing install
	if err := m.Install(context.Background()); err != nil {
		t.Fatalf("second Install: %v", err)
	}

	// Bad checksum refused
	hc.routes[url+".sha256"] = struct {
		status int
		body   []byte
	}{body: []byte("0000bad\n")}
	m2, _ := setupPMA(t, nil, &fakeRunner{}, hc)
	if err := m2.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got: %v", err)
	}
	if m2.Installed() {
		t.Fatal("expected bad checksum not to install")
	}
}

// phpMyAdmin on an isolated site's domain would share its origin with the
// site's own code.
func TestAttachRefusesAnIsolatedSite(t *testing.T) {
	m, dir := setupPMA(t, nil, &fakeRunner{}, nil)
	pmaDir := filepath.Join(dir, defaultDir)
	_ = os.MkdirAll(pmaDir, 0o755)
	_ = os.WriteFile(filepath.Join(pmaDir, "index.php"), []byte("<?php\n"), 0o644)
	const d = "iso.example.com"
	paths, err := isolation.PathsFor(dir, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Vhosts.Write(d, "php", "8.3", paths.Code, "server {\n    server_name iso.example.com;\n}\n"); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Vhosts.Read(d)
	if err := isolation.RegistryAt(dir).Put(isolation.Entry{Domain: d, ID: "0123abcd", User: "s_iso", UID: 990, GID: 990, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}
	err = m.Attach(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "isolated") || !strings.Contains(err.Error(), "origin") {
		t.Fatalf("err = %v", err)
	}
	if after, _ := m.Vhosts.Read(d); after != before {
		t.Errorf("vhost changed:\n%s", after)
	}
}

func TestAttachAndRemoveWithRollback(t *testing.T) {
	runner := &fakeRunner{}
	m, dir := setupPMA(t, map[string]string{"MEOW_REMOVE": "y"}, runner, nil)

	// Fake installed pma
	pmaDir := filepath.Join(dir, defaultDir)
	_ = os.MkdirAll(pmaDir, 0o755)
	_ = os.WriteFile(filepath.Join(pmaDir, "index.php"), []byte("<?php\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, defaultVarDir), 0o755)
	_ = os.WriteFile(m.Layout.Htpasswd("pma"), []byte("pma:$apr1$x$y\n"), 0o640)

	// Create vhosts: s.example.com (php 8.2), p.example.com (php 8.3), pn.example.com (no php), foreign.example.com
	vhostBody := "server {\n    listen 80;\n    server_name s.example.com www.s.example.com;\n}\n"
	if err := m.Vhosts.Write("s.example.com", "static", "8.2", "", vhostBody); err != nil {
		t.Fatal(err)
	}
	if err := m.Vhosts.Write("p.example.com", "php", "8.3", "", strings.ReplaceAll(vhostBody, "s.example.com", "p.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := m.Vhosts.Write("pn.example.com", "panel", "-", "", "server {\n    server_name pn.example.com;\n}\n"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(m.Layout.Vhost("foreign.example.com"), []byte("# foreign\n"), 0o644)

	// Rejection cases
	if err := m.Attach(context.Background(), "bad_domain"); err == nil {
		t.Fatal("expected invalid domain error")
	}
	if err := m.Attach(context.Background(), "missing.example.com"); err == nil {
		t.Fatal("expected missing site error")
	}
	if err := m.Attach(context.Background(), "foreign.example.com"); err == nil {
		t.Fatal("expected foreign vhost error")
	}
	if err := m.Attach(context.Background(), "pn.example.com"); err == nil {
		t.Fatal("expected no-PHP error")
	}

	// Attach to s.example.com (8.2 -> pma-8.2.conf)
	if err := m.Attach(context.Background(), "s.example.com"); err != nil {
		t.Fatalf("Attach s.example.com: %v", err)
	}
	snip82 := filepath.Join(m.Layout.Snippets(), "pma-8.2.conf")
	if !m.Vhosts.IncludeHas("s.example.com", snip82) {
		t.Fatalf("expected include %s in s.example.com", snip82)
	}
	snipBytes, err := os.ReadFile(snip82)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snipBytes), "php8.2-fpm.sock") {
		t.Fatalf("expected php8.2-fpm.sock in snippet, got:\n%s", snipBytes)
	}
	if !strings.Contains(string(snipBytes), "auth_basic_user_file "+m.Layout.Htpasswd("pma")+";") {
		t.Fatalf("expected htpasswd path in snippet, got:\n%s", snipBytes)
	}

	// Idempotent attach
	if err := m.Attach(context.Background(), "s.example.com"); err != nil {
		t.Fatalf("idempotent Attach: %v", err)
	}
	sConf, _ := m.Vhosts.Read("s.example.com")
	if strings.Count(sConf, "snippets/pma-8.2.conf") != 1 {
		t.Fatalf("expected single include, got:\n%s", sConf)
	}

	// Attach rollback on nginx -t failure
	runner.nginxFail = true
	if err := m.Attach(context.Background(), "p.example.com"); err == nil {
		t.Fatal("expected attach failure when nginx -t fails")
	}
	snip83 := filepath.Join(m.Layout.Snippets(), "pma.conf")
	if m.Vhosts.IncludeHas("p.example.com", snip83) {
		t.Fatal("expected p.example.com include rolled back")
	}
	runner.nginxFail = false

	// Attach p.example.com successfully
	if err := m.Attach(context.Background(), "p.example.com"); err != nil {
		t.Fatalf("Attach p.example.com: %v", err)
	}

	// Remove rollback on nginx -t failure
	runner.nginxFail = true
	if err := m.Remove(context.Background()); err == nil {
		t.Fatal("expected Remove failure when nginx -t fails")
	}
	if !m.Vhosts.IncludeHas("p.example.com", snip83) {
		t.Fatal("expected p.example.com include kept on rollback")
	}
	if _, err := os.Stat(snip83); err != nil {
		t.Fatalf("expected snippet kept on rollback: %v", err)
	}
	if !m.Installed() {
		t.Fatal("expected pma files kept on rollback")
	}
	runner.nginxFail = false

	// Successful Remove
	if err := m.Remove(context.Background()); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if m.Vhosts.IncludeHas("s.example.com", snip82) || m.Vhosts.IncludeHas("p.example.com", snip83) {
		t.Fatal("expected includes stripped after Remove")
	}
	if matches, _ := filepath.Glob(filepath.Join(m.Layout.Snippets(), "pma*.conf")); len(matches) != 0 {
		t.Fatalf("expected pma snippets removed, got: %v", matches)
	}
	if _, err := os.Stat(m.Layout.Htpasswd("pma")); !os.IsNotExist(err) {
		t.Fatal("expected htpasswd-pma removed")
	}
	if m.Installed() {
		t.Fatal("expected phpMyAdmin files removed")
	}
	for _, dir := range []string{m.dir(), m.varDir()} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("expected empty install directory %s: %v", dir, err)
		}
	}
}

func TestRemoveConfirmWithoutPrompter(t *testing.T) {
	runner := &fakeRunner{}
	m, dir := setupPMA(t, nil, runner, nil)
	m.Prompter = nil
	m.ConfirmRemove = true

	pmaDir := filepath.Join(dir, defaultDir)
	_ = os.MkdirAll(pmaDir, 0o755)
	_ = os.WriteFile(filepath.Join(pmaDir, "index.php"), []byte("<?php\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, defaultVarDir), 0o755)

	if err := m.Remove(context.Background()); err != nil {
		t.Fatalf("Remove with ConfirmRemove: %v", err)
	}
	if m.Installed() {
		t.Fatal("expected phpMyAdmin files removed")
	}
	for _, dir := range []string{m.dir(), m.varDir()} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("expected empty install directory %s: %v", dir, err)
		}
	}
}
