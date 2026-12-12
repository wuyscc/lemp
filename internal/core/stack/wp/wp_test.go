package wp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

type fakeDistro struct{}

func (fakeDistro) PHPCLI(ver string) string                          { return "php" + ver }
func (fakeDistro) PHPSock(ver string) string                         { return "/run/php/php" + ver + "-fpm.sock" }
func (fakeDistro) SELinuxPath(context.Context, string, string) error { return nil }
func (fakeDistro) NginxFixLabels(context.Context) error              { return nil }
func (fakeDistro) PHPFPMBin(ver string) string                       { return "php-fpm" + ver }
func (fakeDistro) PHPFPMService(ver string) string                   { return "php" + ver + "-fpm" }
func (fakeDistro) PHPIniDir(ver string) string                       { return "/etc/php/" + ver + "/fpm/conf.d" }
func (fakeDistro) PHPPoolFile(ver string) string                     { return "/etc/php/" + ver + "/fpm/pool.d/www.conf" }

type fakeSvc struct{}

func (fakeSvc) Reload(context.Context, string) error  { return nil }
func (fakeSvc) Restart(context.Context, string) error { return nil }

type fakeDB struct{}

func (fakeDB) Provision(_ context.Context, name string, _ ...db.SiteOptions) (db.Provisioned, error) {
	short := strings.ReplaceAll(strings.ToLower(name), ".", "_")
	return db.Provisioned{Name: short, User: short, Pass: "secretpw"}, nil
}

func (fakeDB) DropSite(context.Context, string, string) (db.Provisioned, bool, error) {
	return db.Provisioned{}, false, nil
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
	cmds []sys.Cmd
	uids map[string]bool
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.cmds = append(f.cmds, c)
	if f.uids == nil {
		f.uids = map[string]bool{}
	}
	switch c.Name {
	case "id", "getent":
		if len(c.Args) > 0 && !f.uids[c.Args[len(c.Args)-1]] {
			return sys.Result{}, &sys.ExitError{Cmd: c, Code: 1}
		}
	case "useradd", "meow":
		if len(c.Args) > 0 {
			f.uids[c.Args[len(c.Args)-1]] = true
		}
	}
	if c.Name == "tar" {
		dest := c.Dir
		for i := 0; i < len(c.Args)-1; i++ {
			if c.Args[i] == "-C" {
				dest = c.Args[i+1]
				break
			}
		}
		if dest != "" {
			_ = os.WriteFile(filepath.Join(dest, "index.php"), []byte("<?php // wp\n"), 0o644)
		}
	}
	return sys.Result{}, nil
}

func makeWPTarGz(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	content := []byte("<?php // wp\n")
	if err := tw.WriteHeader(&tar.Header{
		Name: "wordpress/index.php",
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
	sum := sha1.Sum(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func setupWP(t *testing.T, env map[string]string) (*Manager, *fakeHTTP, *fakeRunner, string) {
	t.Helper()
	dir := t.TempDir()
	layout := nginx.Layout{Dir: filepath.Join(dir, "etc/nginx")}
	store := &secrets.Store{
		Path:   filepath.Join(dir, "creds.enc"),
		Sealer: &secrets.Sealer{Path: filepath.Join(dir, "key")},
	}
	runner := &fakeRunner{}
	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, Runner: runner})
	tx := txn.New(runner, u, fakeDistro{}, fakeSvc{})
	p := &ui.Prompter{
		UI:     u,
		Getenv: func(k string) string { return env[k] },
	}
	st := state.Store{
		Root: dir,
	}

	ini := "/etc/php/8.3/fpm/conf.d"
	_ = os.MkdirAll(filepath.Join(dir, ini), 0o755)
	_ = os.MkdirAll(layout.VhostDir(), 0o755)
	_ = os.WriteFile(layout.MainConf(), []byte("user meow-web;\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout.VhostDir(), "00-meow-isolation.conf"), []byte("disable_symlinks if_not_owner;\n"), 0o644)

	sMgr := &site.Manager{
		Runner: runner,
		UI:     u,
		Distro: fakeDistro{},
		Layout: layout,
		State:  st,
		Txn:    tx,
		Env: state.Env{
			PHP:     []state.PHP{{Ver: "8.3"}},
			DB:      state.DB{Engine: "mariadb"},
			WebUser: "nginx",
		},
		PHPCfg: php.Cfg{Ini: php.Ini{D: fakeDistro{}, Root: dir}, Layout: layout},
		DB:     fakeDB{},
		Creds:  store,
		Lookup: func(u string) (int, int, error) {
			if runner.uids[u] {
				return 1000, 1000, nil
			}
			return 0, 0, os.ErrNotExist
		},
		Isolation: &isolation.Host{
			Runner:     runner,
			Root:       dir,
			Layout:     layout,
			Txn:        tx,
			PHP:        []state.PHP{{Ver: "8.3", IniDir: ini}},
			PHPService: fakeDistro{}.PHPFPMService,
		},
	}
	sMgr.Resolver = resolver.AllResolve()

	wpTgz, wpSha1 := makeWPTarGz(t)
	phar := []byte("wp-cli-phar\n")
	pharSum := sha512.Sum512(phar)

	hc := &fakeHTTP{routes: map[string][]byte{
		wpTarURL:                wpTgz,
		wpTarURL + ".sha1":      []byte(wpSha1 + "\n"),
		wpCLIBinURL:             phar,
		wpCLIBinURL + ".sha512": []byte(hex.EncodeToString(pharSum[:]) + "\n"),
		wpSaltURL:               []byte("define('AUTH_KEY', 'x');\n"),
	}}

	m := &Manager{
		WPCLIBin: filepath.Join(dir, "wp"),
		HTTP:     hc,
		Runner:   runner,
		UI:       u,
		Prompter: p,
		Distro:   fakeDistro{},
		Store:    store,
		Sites:    sMgr,
		Getenv:   func(k string) string { return env[k] },
	}
	return m, hc, runner, dir
}

func TestInstallWordPress(t *testing.T) {
	env := map[string]string{
		"MEOW_YES":               "1",
		"MEOW_WP_ADMIN_USER":     "boss",
		"MEOW_WP_ADMIN_EMAIL":    "b@example.com",
		"MEOW_WP_ADMIN_PASSWORD": "pw123",
	}
	m, hc, runner, dir := setupWP(t, env)

	res, err := m.Install(context.Background(), site.AddOptions{Domain: "blog.example.com"})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	docroot := filepath.Join(dir, "meow/blog.example.com/public_html")
	if res.Site.DocRoot != docroot {
		t.Fatalf("DocRoot = %q, want %q", res.Site.DocRoot, docroot)
	}
	if _, err := os.Stat(filepath.Join(docroot, "index.php")); err != nil {
		t.Fatalf("missing index.php: %v", err)
	}
	cfgBytes, err := os.ReadFile(filepath.Join(docroot, "wp-config.php"))
	if err != nil {
		t.Fatalf("missing wp-config.php: %v", err)
	}
	cfg := string(cfgBytes)
	if !strings.Contains(cfg, "DB_NAME', 'blog_example_com'") {
		t.Fatalf("wp-config missing DB_NAME:\n%s", cfg)
	}
	if !strings.Contains(cfg, "AUTH_KEY") {
		t.Fatalf("wp-config missing salts:\n%s", cfg)
	}
	if _, err := os.Stat(m.wpCLIBin()); err != nil {
		t.Fatalf("wp-cli not installed: %v", err)
	}

	foundCoreInstall := false
	for _, c := range runner.cmds {
		if c.Name == "php8.3" && strings.Contains(strings.Join(c.Args, " "), "core install --url=http://blog.example.com --title=blog.example.com --admin_user=boss --prompt=admin_password") {
			foundCoreInstall = true
			break
		}
	}
	if !foundCoreInstall {
		t.Fatalf("expected wp core install command, got: %+v", runner.cmds)
	}

	vhostBytes, err := os.ReadFile(res.Vhost)
	if err != nil {
		t.Fatal(err)
	}
	line1, _, _ := strings.Cut(string(vhostBytes), "\n")
	if line1 != "# meow-lemp: type=wordpress php=8.3" {
		t.Fatalf("vhost header = %q", line1)
	}

	// Bad checksum refused, no vhost written
	hc.routes[wpTarURL+".sha1"] = []byte("bad\n")
	if _, err := m.Install(context.Background(), site.AddOptions{Domain: "bad.example.com"}); err == nil {
		t.Fatal("expected bad checksum error")
	}
	if _, err := os.Stat(m.Sites.Layout.Vhost("bad.example.com")); !os.IsNotExist(err) {
		t.Fatal("expected no vhost after bad checksum")
	}

	// Missing domain rejected
	if _, err := m.Install(context.Background(), site.AddOptions{}); err == nil {
		t.Fatal("expected missing domain error")
	}
}

func TestInstallWordPressStructuredAdminAndSkip(t *testing.T) {
	m, _, runner, _ := setupWP(t, nil)
	m.Prompter = nil
	m.Getenv = nil
	m.Admin = &AdminOptions{
		User:     "chief",
		Email:    "chief@example.com",
		Password: "secret-password",
		Title:    "Chief Blog",
	}
	if _, err := m.Install(context.Background(), site.AddOptions{Domain: "structured.example.com"}); err != nil {
		t.Fatalf("Install with AdminOptions: %v", err)
	}
	found := false
	for _, c := range runner.cmds {
		if c.Name == "php8.3" && strings.Contains(strings.Join(c.Args, " "), "core install --url=http://structured.example.com --title=Chief Blog --admin_user=chief --prompt=admin_password --admin_email=chief@example.com") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected structured wp core install command, got: %+v", runner.cmds)
	}

	m2, _, runner2, _ := setupWP(t, nil)
	m2.Prompter = nil
	m2.Getenv = nil
	m2.SkipCoreInstall = true
	if _, err := m2.Install(context.Background(), site.AddOptions{Domain: "skip.example.com"}); err != nil {
		t.Fatalf("Install with SkipCoreInstall: %v", err)
	}
	for _, c := range runner2.cmds {
		if c.Name == "php8.3" && strings.Contains(strings.Join(c.Args, " "), "core install") {
			t.Fatalf("unexpected wp core install with SkipCoreInstall: %+v", c)
		}
	}
}
