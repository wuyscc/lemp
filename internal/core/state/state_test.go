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

func testPHP() PHP {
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
	if err := s.Set("acme_email", "a@example.com"); err != nil {
		t.Fatal(err)
	}
	if s.Get("acme_email") != "a@example.com" {
		t.Fatal("append")
	}
	if err := s.Set("acme_email", "b@example.com"); err != nil {
		t.Fatal(err)
	}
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
		WebUser: "nginx", DBEngine: "mariadb", DBService: "mariadb", PHP: []PHP{testPHP()}}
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
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, s.EnvFile()), `"db":{"engine":"mariadb","service":"mariadb"}`) {
		t.Fatal("service default")
	}
	// no php, no db
	if err := s.WriteEnv(EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/e", WebUser: "nginx"}); err != nil {
		t.Fatal(err)
	}
	want = `{"family":"debian","os":"debian 12","nginx_conf_dir":"/e","sites_root":"/srv/x","web_user":"nginx","php":[],"db":null}` + "\n"
	if got := read(t, s.EnvFile()); got != want {
		t.Fatalf("empty: %s", got)
	}
}

func writeRaw(t *testing.T, s Store, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.EnvFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.EnvFile(), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSetSitesRootMirrors(t *testing.T) {
	s := newStore(t)
	in := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/e", WebUser: "nginx", PHP: []PHP{testPHP()}}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("sites_root", "/srv/a-b"); err != nil {
		t.Fatal(err)
	}
	p := `{"ver":"8.3","fpm_service":"php8.3-fpm","fpm_bin":"/usr/sbin/php-fpm8.3","pool_dir":"/etc/php/8.3/fpm/pool.d","ini_dir":"/etc/php/8.3/fpm/conf.d","sock_dir":"/run/php"}`
	want := `{"family":"debian","os":"debian 12","nginx_conf_dir":"/e","sites_root":"/srv/a-b","web_user":"nginx","php":[` + p + `],"db":null}` + "\n"
	if got := read(t, s.EnvFile()); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if err := s.Set("acme_email", "c@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, s.EnvFile()); got != want {
		t.Fatal("other keys changed env.json")
	}
}

func TestSetSitesRootPrettyPrinted(t *testing.T) {
	s := newStore(t)
	writeRaw(t, s, "{\n  \"family\": \"debian\",\n  \"sites_root\" :   \"/var/www\" ,\n  \"web_user\": \"nginx\"\n}\n")
	if err := s.Set("sites_root", "/srv/x"); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"family\": \"debian\",\n  \"sites_root\" :   \"/srv/x\" ,\n  \"web_user\": \"nginx\"\n}\n"
	if got := read(t, s.EnvFile()); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestSetSitesRootMissingKey(t *testing.T) {
	s := newStore(t)
	writeRaw(t, s, "{\n  \"family\": \"debian\"\n}\n")
	if err := s.Set("sites_root", "/srv/x"); err != nil {
		t.Fatal(err)
	}
	if got, want := read(t, s.EnvFile()), "{\n  \"family\": \"debian\",\"sites_root\":\"/srv/x\"\n}\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	writeRaw(t, s, "{}")
	if err := s.Set("sites_root", "/a"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, s.EnvFile()); got != `{"sites_root":"/a"}` {
		t.Fatalf("got %q", got)
	}
	writeRaw(t, s, "not json")
	if err := s.Set("sites_root", "/a"); err == nil {
		t.Fatal("want error for invalid env.json")
	}
}

func TestSetSitesRootEqualToOtherField(t *testing.T) {
	s := newStore(t)
	in := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/e", WebUser: "nginx", PHP: []PHP{testPHP()}}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"/nginx", "/8.3", "/debian"} {
		if err := s.Set("sites_root", v); err != nil {
			t.Fatal(err)
		}
		e := read(t, s.EnvFile())
		if !strings.Contains(e, `"sites_root":"`+v+`","web_user":"nginx","php":[{"ver":"8.3"`) || !strings.HasPrefix(e, `{"family":"debian","os":"debian 12"`) {
			t.Fatalf("v=%s corrupted: %s", v, e)
		}
	}
}

func TestWriteEnvNoHTMLEscape(t *testing.T) {
	s := newStore(t)
	in := EnvInput{Family: "debian", OSID: "d&<>", OSVersion: "é12", NginxDir: "/etc/nginx", WebUser: "nginx"}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	want := `{"family":"debian","os":"d&<> é12","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx","php":[],"db":null}` + "\n"
	if got := read(t, s.EnvFile()); got != want {
		t.Fatalf("got %s", got)
	}
}

func TestEnvFileModePreserved(t *testing.T) {
	s := newStore(t)
	writeRaw(t, s, `{"sites_root":"/a"}`)
	if err := os.Chmod(s.EnvFile(), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("sites_root", "/b"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(s.EnvFile()); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode().Perm())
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
	p := testPHP()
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

func TestWriteEnvRejectsWhatLoadRejects(t *testing.T) {
	good := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/etc/nginx", WebUser: "www-data", PHP: []PHP{testPHP()}}
	cases := map[string]func(*Store, *EnvInput){
		"trailing slash": func(_ *Store, in *EnvInput) { in.NginxDir = "/etc/nginx/" },
		"space in sites": func(s *Store, _ *EnvInput) { s.SitesRootEnv = "/srv/my sites" },
		"duplicate php":  func(_ *Store, in *EnvInput) { in.PHP = []PHP{testPHP(), testPHP()} },
		"bad family":     func(_ *Store, in *EnvInput) { in.Family = "arch" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			if err := s.WriteEnv(good); err != nil {
				t.Fatal(err)
			}
			before := read(t, s.EnvFile())
			in := good
			mut(&s, &in)
			if err := s.WriteEnv(in); err == nil {
				t.Fatal("expected error")
			}
			if read(t, s.EnvFile()) != before {
				t.Fatal("env.json changed")
			}
		})
	}
}

func TestWriteEnvRealisticRoundTrips(t *testing.T) {
	ins := []EnvInput{
		{Family: "debian", OSID: "ubuntu", OSVersion: "24.04", NginxDir: "/etc/nginx", WebUser: "www-data", DBEngine: "mariadb", PHP: []PHP{testPHP()}},
		{Family: "rhel", OSID: "rocky", OSVersion: "9.4", NginxDir: "/etc/nginx", WebUser: "nginx", DBEngine: "mysql", DBService: "mysqld",
			PHP: []PHP{{Ver: "8.3", FPMService: "php83-php-fpm", FPMBin: "/opt/remi/php83/root/usr/sbin/php-fpm", PoolDir: "/etc/opt/remi/php83/php-fpm.d", IniDir: "/etc/opt/remi/php83/php.d", SockDir: "/var/opt/remi/php83/run/php-fpm"}}},
	}
	for _, in := range ins {
		s := newStore(t)
		if err := s.WriteEnv(in); err != nil {
			t.Fatal(err)
		}
		if _, err := s.LoadEnv(); err != nil {
			t.Fatalf("%s: %v", in.Family, err)
		}
	}
}

func TestSetSitesRootRejectsInvalidWithoutWriting(t *testing.T) {
	s := newStore(t)
	in := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/e", WebUser: "nginx", PHP: []PHP{testPHP()}}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("sites_root", "/srv/ok"); err != nil {
		t.Fatal(err)
	}
	st, env := read(t, s.File()), read(t, s.EnvFile())
	for _, v := range []string{`/srv/a "b"`, "/srv/my sites", "/srv/x/", "rel", ""} {
		if err := s.Set("sites_root", v); err == nil {
			t.Fatalf("%q accepted", v)
		}
		if read(t, s.File()) != st || read(t, s.EnvFile()) != env {
			t.Fatalf("files changed for %q", v)
		}
	}
}

func TestToInputAndUpdatePHP(t *testing.T) {
	s := newStore(t)
	s.SitesRootEnv = "/srv/sites"
	in := EnvInput{
		Family:    "debian",
		OSID:      "ubuntu",
		OSVersion: "24.04",
		NginxDir:  "/etc/nginx",
		WebUser:   "nginx",
		DBEngine:  "mariadb",
		DBService: "mariadb",
		PHP:       []PHP{testPHP()},
	}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	s.SitesRootEnv = "" // verify UpdatePHP preserves env.SitesRoot even without SitesRootEnv
	env, err := s.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	gotIn := env.ToInput()
	if gotIn.OSID != "ubuntu" || gotIn.OSVersion != "24.04" || gotIn.Family != "debian" || gotIn.DBEngine != "mariadb" || len(gotIn.PHP) != 1 {
		t.Fatalf("ToInput() = %+v", gotIn)
	}

	php82 := PHP{Ver: "8.2", FPMService: "php8.2-fpm", FPMBin: "/usr/sbin/php-fpm8.2",
		PoolDir: "/etc/php/8.2/fpm/pool.d", IniDir: "/etc/php/8.2/fpm/conf.d", SockDir: "/run/php"}
	if err := s.UpdatePHP(env, []PHP{php82, testPHP()}); err != nil {
		t.Fatal(err)
	}
	if len(env.PHP) != 2 || env.PHP[0].Ver != "8.2" || env.PHP[1].Ver != "8.3" {
		t.Fatalf("env.PHP = %+v", env.PHP)
	}
	reloaded, err := s.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.PHP) != 2 || reloaded.PHP[0].Ver != "8.2" || reloaded.SitesRoot != "/srv/sites" {
		t.Fatalf("reloaded = %+v", reloaded)
	}

	// Duplicate PHP version must be rejected without modifying env.json
	before := read(t, s.EnvFile())
	if err := s.UpdatePHP(env, []PHP{php82, php82}); err == nil {
		t.Fatal("expected error for duplicate PHP version")
	}
	if read(t, s.EnvFile()) != before {
		t.Fatal("env.json modified on failed UpdatePHP")
	}
	if err := s.UpdatePHP(nil, nil); err == nil {
		t.Fatal("expected error for nil env")
	}
}
