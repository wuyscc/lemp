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
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

type fakeDistro struct{}

func (fakeDistro) PHPSock(ver string) string                         { return "/run/php/php" + ver + "-fpm.sock" }
func (fakeDistro) PHPPoolFile(ver string) string                     { return "/etc/php/" + ver + "/fpm/pool.d/www.conf" }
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
		Vhosts:     site.Vhosts{Dir: layout.VhostDir()},
		Txn:        tx,
		Login:      &login.Manager{Layout: layout, Store: store},
		DefaultPHP: "8.3",
		State:      state.Store{Root: dir},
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
	var out bytes.Buffer
	m.UI = ui.New(ui.Options{Out: &out, Err: &out, Runner: runner})
	if err := m.Install(context.Background(), "pma.example.com"); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !strings.Contains(out.String(), "meow ssl pma.example.com\n") {
		t.Errorf("summary does not name the SSL command:\n%s", out.String())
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
	vhostBody, err := os.ReadFile(m.Layout.Vhost("pma.example.com"))
	if err != nil {
		t.Fatalf("expected pma vhost: %v", err)
	}
	vs := string(vhostBody)
	for _, want := range []string{
		"server_name pma.example.com;",
		"auth_basic \"Restricted\";",
		"auth_basic_user_file " + m.Layout.Htpasswd("pma") + ";",
		"location ^~ /.well-known/acme-challenge/ { auth_basic off; root /var/lib/meow-lemp/acme; }",
		"libraries|templates|setup|vendor|sql|\\.git",
		"location ~ /\\.(?!well-known) { deny all; }",
		"fastcgi_pass unix:/run/php/meow-pma.sock;",
	} {
		if !strings.Contains(vs, want) {
			t.Errorf("vhost missing %q:\n%s", want, vs)
		}
	}
	poolFile := filepath.Join(dir, "etc/php/8.3/fpm/pool.d/meow_pma.conf")
	poolBody, err := os.ReadFile(poolFile)
	if err != nil {
		t.Fatalf("expected pool file: %v", err)
	}
	ps := string(poolBody)
	for _, want := range []string{"[meow-pma]", "user = meow-pma", "listen = /run/php/meow-pma.sock", "listen.group = meow-web"} {
		if !strings.Contains(ps, want) {
			t.Errorf("pool missing %q:\n%s", want, ps)
		}
	}
	if got := m.State.Get("pma_domain"); got != "pma.example.com" {
		t.Errorf("pma_domain = %q, want pma.example.com", got)
	}

	// Running install again with another domain moves it.
	if err := m.Install(context.Background(), "pma2.example.com"); err != nil {
		t.Fatalf("second Install (move): %v", err)
	}
	if _, err := os.Stat(m.Layout.Vhost("pma.example.com")); !os.IsNotExist(err) {
		t.Fatal("old pma vhost still exists after move")
	}
	if _, err := os.Stat(m.Layout.Vhost("pma2.example.com")); err != nil {
		t.Fatalf("new pma vhost missing: %v", err)
	}
	if got := m.State.Get("pma_domain"); got != "pma2.example.com" {
		t.Errorf("pma_domain = %q, want pma2.example.com", got)
	}

	// Bad checksum refused
	hc.routes[url+".sha256"] = struct {
		status int
		body   []byte
	}{body: []byte("0000bad\n")}
	m2, _ := setupPMA(t, nil, &fakeRunner{}, hc)
	if err := m2.Install(context.Background(), "pma.example.com"); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got: %v", err)
	}
	if m2.Installed() {
		t.Fatal("expected bad checksum not to install")
	}
}

func TestInstallRefusesExistingVhostOrRegistry(t *testing.T) {
	m, dir := setupPMA(t, nil, &fakeRunner{}, nil)
	if err := m.Vhosts.Write("taken.example.com", "php", "8.3", "", "server {}\n"); err != nil {
		t.Fatal(err)
	}
	before, _ := m.Vhosts.Read("taken.example.com")
	if err := m.Install(context.Background(), "taken.example.com"); err == nil {
		t.Fatal("expected refusal for existing vhost")
	}
	if after, _ := m.Vhosts.Read("taken.example.com"); after != before {
		t.Errorf("vhost modified:\n%s", after)
	}

	if err := isolation.RegistryAt(dir).Put(isolation.Entry{Domain: "reg.example.com", ID: "0123abcd", User: "s_reg", UID: 990, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(context.Background(), "reg.example.com"); err == nil {
		t.Fatal("expected refusal for registered site")
	}
	if _, err := os.Stat(m.Layout.Vhost("reg.example.com")); !os.IsNotExist(err) {
		t.Fatal("vhost written for registered site")
	}
}

func TestRemoveDeletesVhostPoolAndUser(t *testing.T) {
	runner := &fakeRunner{}
	m, dir := setupPMA(t, map[string]string{"MEOW_REMOVE": "y"}, runner, nil)

	pmaDir := filepath.Join(dir, defaultDir)
	_ = os.MkdirAll(pmaDir, 0o755)
	_ = os.WriteFile(filepath.Join(pmaDir, "index.php"), []byte("<?php\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, defaultVarDir), 0o755)
	_ = os.WriteFile(m.Layout.Htpasswd("pma"), []byte("pma:$apr1$x$y\n"), 0o640)
	_ = m.Vhosts.Write("pma.example.com", "pma", "8.3", pmaDir, "server {}\n")
	poolFile := filepath.Join(dir, "etc/php/8.3/fpm/pool.d/meow_pma.conf")
	_ = os.MkdirAll(filepath.Dir(poolFile), 0o755)
	_ = os.WriteFile(poolFile, []byte("[meow-pma]\n"), 0o644)
	_ = m.State.Set("pma_domain", "pma.example.com")

	// Remove rollback on nginx -t failure
	runner.nginxFail = true
	if err := m.Remove(context.Background()); err == nil {
		t.Fatal("expected Remove failure when nginx -t fails")
	}
	if _, err := os.Stat(poolFile); err != nil {
		t.Fatalf("expected pool kept on rollback: %v", err)
	}
	if !m.Installed() {
		t.Fatal("expected pma files kept on rollback")
	}
	runner.nginxFail = false

	// Successful Remove
	if err := m.Remove(context.Background()); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(m.Layout.Vhost("pma.example.com")); !os.IsNotExist(err) {
		t.Fatal("expected pma vhost removed")
	}
	if _, err := os.Stat(poolFile); !os.IsNotExist(err) {
		t.Fatal("expected pma pool removed")
	}
	if _, err := os.Stat(m.Layout.Htpasswd("pma")); !os.IsNotExist(err) {
		t.Fatal("expected htpasswd-pma removed")
	}
	if got := m.State.Get("pma_domain"); got != "" {
		t.Errorf("pma_domain = %q, want empty", got)
	}
	if m.Installed() {
		t.Fatal("expected phpMyAdmin files removed")
	}
	var deletedUser bool
	for _, c := range runner.cmds {
		if c.Name == "userdel" && len(c.Args) > 0 && c.Args[len(c.Args)-1] == "meow-pma" {
			deletedUser = true
		}
	}
	if !deletedUser {
		t.Errorf("expected userdel meow-pma, got %+v", runner.cmds)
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
