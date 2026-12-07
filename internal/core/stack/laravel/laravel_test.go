package laravel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/secrets"
	"meow/internal/core/stack/composer"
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

func (fakeDistro) PHPCLI(ver string) string                            { return "php" + ver }
func (fakeDistro) PHPSock(ver string) string                           { return "/run/php/php" + ver + "-fpm.sock" }
func (fakeDistro) SELinuxPath(context.Context, string, string) error   { return nil }
func (fakeDistro) NginxFixLabels(context.Context) error                { return nil }
func (fakeDistro) PHPFPMBin(ver string) string                         { return "php-fpm" + ver }
func (fakeDistro) PHPFPMService(ver string) string                     { return "php" + ver + "-fpm" }
func (fakeDistro) PHPIniDir(ver string) string                         { return "/etc/php/" + ver + "/fpm/conf.d" }
func (fakeDistro) PHPPoolFile(ver string) string                       { return "/etc/php/" + ver + "/fpm/pool.d/www.conf" }
func (fakeDistro) PkgInstall(context.Context, string, ...string) error { return nil }

type fakeSvc struct{}

func (fakeSvc) Reload(context.Context, string) error  { return nil }
func (fakeSvc) Restart(context.Context, string) error { return nil }

type fakeDB struct{}

func (fakeDB) Provision(_ context.Context, name string) (db.Provisioned, error) {
	short := strings.ReplaceAll(strings.ToLower(name), ".", "_")
	return db.Provisioned{Name: short, User: short, Pass: "secretpw"}, nil
}

type fakeRunner struct {
	cmds []sys.Cmd
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.cmds = append(f.cmds, c)
	if len(c.Args) >= 3 && c.Args[1] == "create-project" {
		base := c.Args[3]
		_ = os.MkdirAll(filepath.Join(base, "public"), 0o755)
		_ = os.WriteFile(filepath.Join(base, ".env"), []byte("# c\nAPP_URL=x\nDB_CONNECTION=sqlite\n# DB_HOST=127.0.0.1\n"), 0o644)
	}
	return sys.Result{}, nil
}

func setupLaravel(t *testing.T, env map[string]string) (*Manager, string) {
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
		Root:         dir,
		SitesRootEnv: filepath.Join(dir, "www"),
	}
	sMgr := &site.Manager{
		Runner:   runner,
		UI:       u,
		Prompter: p,
		Distro:   fakeDistro{},
		Layout:   layout,
		State:    st,
		Txn:      tx,
		Env: state.Env{
			PHP:       []state.PHP{{Ver: "8.3"}},
			DB:        state.DB{Engine: "mariadb"},
			WebUser:   "nginx",
			SitesRoot: filepath.Join(dir, "www"),
		},
		PHPCfg: php.Cfg{Ini: php.Ini{D: fakeDistro{}, Root: dir}, Layout: layout},
		DB:     fakeDB{},
		Creds:  store,
	}

	compBin := filepath.Join(dir, "composer")
	_ = os.WriteFile(compBin, []byte("#!/bin/sh\n"), 0o755)
	compMgr := &composer.Manager{
		Bin:        compBin,
		Runner:     runner,
		UI:         u,
		Distro:     fakeDistro{},
		DefaultPHP: "8.3",
	}

	m := &Manager{
		Root:     dir,
		Runner:   runner,
		UI:       u,
		Prompter: p,
		Distro:   fakeDistro{},
		Composer: compMgr,
		Sites:    sMgr,
		DBEngine: "mariadb",
	}
	return m, dir
}

func TestNewLaravel(t *testing.T) {
	m, dir := setupLaravel(t, map[string]string{"MEOW_YES": "1"})

	res, err := m.New(context.Background(), site.AddOptions{
		Domain: "app.example.com",
		DB:     true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	vhostBytes, err := os.ReadFile(res.Vhost)
	if err != nil {
		t.Fatal(err)
	}
	line1, _, _ := strings.Cut(string(vhostBytes), "\n")
	if line1 != "# meow-lemp: type=laravel php=8.3" {
		t.Fatalf("vhost header = %q", line1)
	}

	envBytes, err := os.ReadFile(filepath.Join(res.Site.Base, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	envStr := string(envBytes)
	for _, want := range []string{
		"APP_URL=http://app.example.com",
		"DB_CONNECTION=mariadb",
		"DB_HOST=127.0.0.1",
		"DB_PORT=3306",
		"DB_DATABASE=app_example_com",
		"DB_USERNAME=app_example_com",
		"DB_PASSWORD=secretpw",
	} {
		if !strings.Contains(envStr, want+"\n") {
			t.Fatalf(".env missing %q:\n%s", want, envStr)
		}
	}

	cronPath := filepath.Join(dir, "etc/cron.d/meow-lemp-app-example-com")
	if _, err := os.Stat(cronPath); !os.IsNotExist(err) {
		t.Fatalf("expected no cron by default")
	}

	// Missing domain rejected
	if _, err := m.New(context.Background(), site.AddOptions{}); err == nil {
		t.Fatal("expected missing domain error")
	}

	// With LARAVEL_CRON=y
	mCron, dirCron := setupLaravel(t, map[string]string{"MEOW_LARAVEL_CRON": "y"})
	if _, err := mCron.New(context.Background(), site.AddOptions{Domain: "cron.example.com"}); err != nil {
		t.Fatalf("New with cron: %v", err)
	}
	cronFile := filepath.Join(dirCron, "etc/cron.d/meow-lemp-cron-example-com")
	cronBytes, err := os.ReadFile(cronFile)
	if err != nil {
		t.Fatalf("expected cron file: %v", err)
	}
	if !strings.Contains(string(cronBytes), "php8.3 artisan schedule:run") {
		t.Fatalf("unexpected cron contents: %q", string(cronBytes))
	}
}
