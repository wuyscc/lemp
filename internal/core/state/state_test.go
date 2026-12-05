package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) Store {
	t.Helper()
	return Store{
		Root:    t.TempDir(),
		Version: "test",
		Now:     func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC) },
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func testPHP(root string) PHP {
	return PHP{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3",
		PoolDir: "/etc/php/8.3/fpm/pool.d", IniDir: "/etc/php/8.3/fpm/conf.d", SockDir: "/run/php"}
}

func TestPaths(t *testing.T) {
	s := newStore(t)
	if s.File() != s.Root+"/etc/meow-lemp/state" || s.EnvFile() != s.Root+"/etc/lemp/env.json" {
		t.Fatalf("paths: %s %s", s.File(), s.EnvFile())
	}
	if (Store{}).File() != "/etc/meow-lemp/state" {
		t.Fatal("empty root")
	}
}

func TestGetWithoutFile(t *testing.T) {
	if v := newStore(t).Get("sites_root"); v != "" {
		t.Fatalf("got %q", v)
	}
}

func TestSitesRootDefault(t *testing.T) {
	if v := newStore(t).SitesRoot(); v != "/var/www" {
		t.Fatalf("got %q", v)
	}
}

func TestWriteInstalled(t *testing.T) {
	s := newStore(t)
	if err := s.WriteInstalled(true); err != nil {
		t.Fatal(err)
	}
	if exists(s.File()) {
		t.Fatal("dry run wrote file")
	}
	s.SitesRootEnv = "/srv/sites"
	if err := s.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	want := "installed=2026-12-05\nversion=test\nsites_root=/srv/sites\n"
	if got := read(t, s.File()); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if s.Get("sites_root") != "/srv/sites" || s.Get("version") != "test" {
		t.Fatal("get")
	}
}

func TestSet(t *testing.T) {
	s := newStore(t)
	s.SitesRootEnv = "/srv/sites"
	if err := s.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	s.SitesRootEnv = ""
	s.Set("acme_email", "a@example.com")
	if s.Get("acme_email") != "a@example.com" {
		t.Fatal("append")
	}
	s.Set("acme_email", "b@example.com")
	if n := strings.Count(read(t, s.File()), "acme_email="); n != 1 || s.Get("acme_email") != "b@example.com" {
		t.Fatalf("replace: %d", n)
	}
	if s.Get("version") != "test" {
		t.Fatal("other keys kept")
	}
	if s.SitesRoot() != "/srv/sites" {
		t.Fatal("sites root from state")
	}
	s.SitesRootEnv = "/env"
	if s.SitesRoot() != "/env" {
		t.Fatal("env override")
	}
	if err := s.Set("sites_root", "/srv/x"); err != nil {
		t.Fatal(err)
	}
	if exists(s.EnvFile()) {
		t.Fatal("env.json created")
	}
}

func TestWriteEnvExact(t *testing.T) {
	s := newStore(t)
	s.SitesRootEnv = "/srv/x"
	in := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: s.Root + "/nginx",
		WebUser: "nginx", DBEngine: "mariadb", DBService: "mariadb", PHP: []PHP{testPHP(s.Root)}}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	p := `{"ver":"8.3","fpm_service":"php8.3-fpm","fpm_bin":"/usr/sbin/php-fpm8.3","pool_dir":"/etc/php/8.3/fpm/pool.d","ini_dir":"/etc/php/8.3/fpm/conf.d","sock_dir":"/run/php"}`
	want := `{"family":"debian","os":"debian 12","nginx_conf_dir":"` + s.Root + `/nginx","sites_root":"/srv/x","web_user":"nginx","php":[` + p + `],"db":{"engine":"mariadb","service":"mariadb"}}`
	if got := strings.TrimSuffix(read(t, s.EnvFile()), "\n"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// service defaults to engine
	in.DBService = ""
	s.WriteEnv(in)
	if !strings.Contains(read(t, s.EnvFile()), `"db":{"engine":"mariadb","service":"mariadb"}`) {
		t.Fatal("service default")
	}
	// no php, no db
	s.WriteEnv(EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/e", WebUser: "nginx"})
	got := read(t, s.EnvFile())
	if !strings.Contains(got, `"php":[],"db":null}`) {
		t.Fatalf("empty: %s", got)
	}
}

func TestSetSitesRootMirrors(t *testing.T) {
	s := newStore(t)
	s.WriteEnv(EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/e", WebUser: "nginx", PHP: []PHP{testPHP("")}})
	if err := s.Set("sites_root", `/srv/a "b"`); err != nil {
		t.Fatal(err)
	}
	got := read(t, s.EnvFile())
	if !strings.Contains(got, `"sites_root":"/srv/a \"b\"","web_user":"nginx"`) {
		t.Fatalf("got %s", got)
	}
	s.Set("acme_email", "c@example.com")
	if strings.Contains(read(t, s.EnvFile()), "acme_email") {
		t.Fatal("mirrored")
	}
}

func TestLoadEnv(t *testing.T) {
	s := newStore(t)
	if _, err := s.LoadEnv(); err == nil || err.Error() != "No "+s.EnvFile()+" - run 'meow install' first." {
		t.Fatalf("missing: %v", err)
	}
	os.MkdirAll(filepath.Dir(s.EnvFile()), 0o755)
	os.WriteFile(s.EnvFile(), []byte(`{"family":"debian","os":"debian 12","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx","php":[{"ver":"8.3"},{"ver":"8.2"}],"db":{"engine":"mysql","service":"mysql"}}`+"\n"), 0o644)
	e, err := s.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if e.DB.Engine != "mysql" || e.DB.Service != "mysql" || len(e.PHP) != 2 || e.PHP[0].Ver != "8.3" || e.PHP[1].Ver != "8.2" {
		t.Fatalf("%+v", e)
	}
	p := testPHP("")
	p.Ver = "8.4"
	if err := s.WriteEnv(EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/etc/nginx", WebUser: "nginx", PHP: []PHP{p}}); err != nil {
		t.Fatal(err)
	}
	e, err = s.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if e.DB.Engine != "" || len(e.PHP) != 1 || e.PHP[0].Ver != "8.4" {
		t.Fatalf("%+v", e)
	}
}

func TestStateFileMode(t *testing.T) {
	s := newStore(t)
	if err := s.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(s.File())
	di, _ := os.Stat(filepath.Dir(s.File()))
	if fi.Mode().Perm() != 0o644 || di.Mode().Perm() != 0o755 {
		t.Fatalf("modes %v %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	s.WriteEnv(EnvInput{Family: "debian", OSID: "d", OSVersion: "1", NginxDir: "/e", WebUser: "u"})
	fi, _ = os.Stat(s.EnvFile())
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("env mode %v", fi.Mode().Perm())
	}
}
