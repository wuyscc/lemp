package state

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSample(t *testing.T) {
	e, err := Load("../../../testdata/env.json")
	if err != nil {
		t.Fatal(err)
	}
	if e.Family != "debian" || e.NginxConfDir != "/etc/nginx" || e.SitesRoot != "/var/www" || e.WebUser != "www-data" ||
		len(e.PHP) != 1 || e.PHP[0].Ver != "8.3" || e.PHP[0].FPMService != "php8.3-fpm" || e.DB.Engine != "mariadb" || e.DB.Service != "mariadb" {
		t.Errorf("%+v", e)
	}
	want := PHP{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3",
		PoolDir: "/etc/php/8.3/fpm/pool.d", IniDir: "/etc/php/8.3/fpm/conf.d", SockDir: "/run/php"}
	if e.PHP[0] != want {
		t.Errorf("php %+v", e.PHP[0])
	}
}

// Installer-written env.json has no PHP dirs: they default per family (rhel = Remi SCL layout).
func TestLoadDefaultsRHEL(t *testing.T) {
	e, err := Load("../../../testdata/env-rhel.json")
	if err != nil {
		t.Fatal(err)
	}
	want := PHP{Ver: "8.2", FPMService: "php82-php-fpm", FPMBin: "/opt/remi/php82/root/usr/sbin/php-fpm",
		PoolDir: "/etc/opt/remi/php82/php-fpm.d", IniDir: "/etc/opt/remi/php82/php.d", SockDir: "/var/opt/remi/php82/run/php-fpm"}
	if len(e.PHP) != 2 || e.PHP[1] != want {
		t.Errorf("%+v", e.PHP)
	}
}

func TestLoadDefaultsDebian(t *testing.T) {
	p := filepath.Join(t.TempDir(), "e.json")
	os.WriteFile(p, []byte(`{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx",
		"php":[{"ver":"8.1","fpm_service":"php8.1-fpm"}]}`), 0o600)
	e, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := PHP{Ver: "8.1", FPMService: "php8.1-fpm", FPMBin: "/usr/sbin/php-fpm8.1",
		PoolDir: "/etc/php/8.1/fpm/pool.d", IniDir: "/etc/php/8.1/fpm/conf.d", SockDir: "/run/php"}
	if e.PHP[0] != want {
		t.Errorf("%+v", e.PHP[0])
	}
}

func TestLoadRejects(t *testing.T) {
	p := filepath.Join(t.TempDir(), "e.json")
	base := `"nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx"`
	for _, body := range []string{
		`{"family":"bsd",` + base + `}`,
		`{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"var/www","web_user":"nginx"}`,
		`{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"/","web_user":"nginx"}`,
		`{"family":"debian","nginx_conf_dir":"/etc/nginx/","sites_root":"/var/www","web_user":"nginx"}`,
		`{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"ng inx"}`,
		`{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx\nuser=root"}`,
		`{"family":"debian",` + base + `,"php":[{"ver":"8.3;x","fpm_service":"php8.3-fpm"}]}`,
		`{"family":"debian",` + base + `,"php":[{"ver":"8.3","fpm_service":"php8.3-fpm","sock_dir":"run/php"}]}`,
		`{"family":"debian",` + base + `,"php":[{"ver":"8.3","fpm_service":"php8.3-fpm","pool_dir":"/etc/php/../x"}]}`,
		`{"family":"debian",` + base + `,"php":[{"ver":"8.3","fpm_service":"a"},{"ver":"8.3","fpm_service":"b"}]}`,
	} {
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Load(p); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	if _, err := Load(p + "x"); err == nil {
		t.Error("missing file accepted")
	}
}

func loadBody(t *testing.T, body string) (*Env, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "e.json")
	os.WriteFile(p, []byte(body), 0o600)
	return Load(p)
}

// DB client fields are optional and default per family and engine.
func TestLoadDBDefaults(t *testing.T) {
	base := `"nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx"`
	for _, c := range []struct {
		family, db string
		want       DB
	}{
		{"debian", `{"engine":"mariadb","service":"mariadb"}`, DB{"mariadb", "mariadb", "/run/mysqld/mysqld.sock", "mariadb", ""}},
		{"debian", `{"engine":"mysql","service":"mysql"}`, DB{"mysql", "mysql", "/run/mysqld/mysqld.sock", "mysql", ""}},
		{"rhel", `{"engine":"mariadb","service":"mariadb"}`, DB{"mariadb", "mariadb", "/var/lib/mysql/mysql.sock", "mariadb", ""}},
		{"rhel", `{"engine":"mysql","service":"mysqld"}`, DB{"mysql", "mysqld", "/var/lib/mysql/mysql.sock", "mysql", "/root/.my.cnf"}},
		{"debian", `{"engine":"mysql","service":"mysql","socket":"/tmp/m.sock","client":"/usr/local/bin/mysql","defaults_file":"/etc/lemp/my.cnf"}`,
			DB{"mysql", "mysql", "/tmp/m.sock", "/usr/local/bin/mysql", "/etc/lemp/my.cnf"}},
		{"debian", `null`, DB{}},
	} {
		e, err := loadBody(t, `{"family":"`+c.family+`",`+base+`,"db":`+c.db+`}`)
		if err != nil {
			t.Fatalf("%s %s: %v", c.family, c.db, err)
		}
		if e.DB != c.want {
			t.Errorf("%s %s: got %+v", c.family, c.db, e.DB)
		}
	}
	e, err := Load("../../../testdata/env-rhel.json")
	if err != nil || e.DB.Engine != "mysql" || e.DB.DefaultsFile != "/root/.my.cnf" {
		t.Fatalf("%v %+v", err, e)
	}
}

func TestLoadRejectsBadDB(t *testing.T) {
	base := `{"family":"debian","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","web_user":"nginx","db":`
	for _, db := range []string{
		`{"engine":"postgres","service":"postgresql"}`,
		`{"engine":"mysql","service":"mysql","socket":"run/mysqld.sock"}`,
		`{"engine":"mysql","service":"mysql","client":"mysql -e x"}`,
		`{"engine":"mysql","service":"mysql","client":"sh"}`,
		`{"engine":"mysql","service":"mysql","defaults_file":"/root/../etc/shadow"}`,
		`{"engine":"","service":"mysql","client":"mysql"}`,
	} {
		if _, err := loadBody(t, base+db+`}`); err == nil {
			t.Errorf("accepted %s", db)
		}
	}
}
