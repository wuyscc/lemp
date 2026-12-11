package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/sys"
)

type dbFix struct {
	f      *sys.Fake
	h      Host
	creds  *secrets.Store
	ledger string
}

// withDB points the db commands at a fake runner, a temp root with env.json,
// a ledger holding shop/app, and a credentials store via Host.
func withDB(t *testing.T) *dbFix {
	t.Helper()
	dir := t.TempDir()
	envPath := filepath.Join(dir, "etc/lemp/env.json")
	if err := os.MkdirAll(filepath.Dir(envPath), 0o755); err != nil {
		t.Fatal(err)
	}
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": "/etc/nginx",
		"sites_root":     "/var/www",
		"web_user":       "www-data",
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	if err := os.WriteFile(envPath, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	x := &dbFix{
		f:      sys.NewFake(),
		creds:  openCredsStore(dir),
		ledger: filepath.Join(dir, db.OwnedFile),
	}
	if err := os.MkdirAll(filepath.Dir(x.ledger), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOwned(x.ledger, db.Owned{DBs: []string{"shop"}, Users: []string{"app@localhost"}}); err != nil {
		t.Fatal(err)
	}
	x.h = TestEnvOptions{Root: dir, Runner: x.f}.Host()
	return x
}

func (x *dbFix) run(stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	root := NewRootWith(&out, &errb, x.h)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"db"}, args...))
	if _, err := root.ExecuteC(); err != nil {
		return 1, out.String(), err.Error()
	}
	return 0, out.String(), errb.String()
}

func (x *dbFix) stdins() []string {
	var s []string
	for _, b := range x.f.Stdins() {
		s = append(s, string(b))
	}
	return s
}

const revokeShop = "REVOKE ALL PRIVILEGES ON `shop`.* FROM 'app'@'localhost';\n"
const revokeShopGO = "REVOKE GRANT OPTION ON `shop`.* FROM 'app'@'localhost';\n"
const maria = db.NoAutoCreateUser

func TestDBCommandsRunTheRightSQL(t *testing.T) {
	cases := []struct {
		args  []string
		stdin string
		want  []string
	}{
		{[]string{"create", "blog"}, "", []string{"CREATE DATABASE `blog` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n"}},
		{[]string{"create", "blog", "--charset", "latin1"}, "", []string{"CREATE DATABASE `blog` CHARACTER SET latin1 COLLATE latin1_swedish_ci;\n"}},
		{[]string{"drop", "shop"}, "", []string{"DROP DATABASE IF EXISTS `shop`;\n"}},
		{[]string{"user", "passwd", "app", "--password-stdin"}, "Sup3rSecret!\n", []string{"ALTER USER 'app'@'localhost' IDENTIFIED BY 'Sup3rSecret!';\n"}},
		{[]string{"user", "drop", "app"}, "", []string{"DROP USER IF EXISTS 'app'@'localhost';\n"}},
		{[]string{"grant", "app", "shop", "--priv", "read_only"}, "", []string{revokeShop, revokeShopGO, maria + "GRANT SELECT, SHOW VIEW ON `shop`.* TO 'app'@'localhost';\n"}},
		{[]string{"grant", "app", "shop", "--priv", "insert,select"}, "", []string{revokeShop, revokeShopGO, maria + "GRANT SELECT, INSERT ON `shop`.* TO 'app'@'localhost';\n"}},
		{[]string{"revoke", "app", "shop"}, "", []string{revokeShop, revokeShopGO}},
		{[]string{"user", "add", "bloguser", "--password-stdin", "--host", "127.0.0.1"}, "Sup3rSecret!\n", []string{"CREATE USER 'bloguser'@'127.0.0.1' IDENTIFIED BY 'Sup3rSecret!';\n"}},
	}
	for _, c := range cases {
		x := withDB(t)
		code, out, errs := x.run(c.stdin, c.args...)
		if code != 0 {
			t.Errorf("%v: code %d %s %s", c.args, code, out, errs)
			continue
		}
		if got := x.stdins(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v:\n got %q\nwant %q", c.args, got, c.want)
		}
		for _, l := range x.f.Lines() {
			if strings.Contains(l, "Sup3rSecret") || strings.Contains(l, "CREATE") || strings.Contains(l, "GRANT") {
				t.Errorf("%v: secret or SQL in argv %q", c.args, l)
			}
		}
		if strings.Contains(out, "Sup3rSecret") {
			t.Errorf("%v: supplied password echoed: %q", c.args, out)
		}
	}
}

func TestDBCreateRecordsAndDropRefusesUnmanaged(t *testing.T) {
	x := withDB(t)
	if code, _, e := x.run("", "create", "blog"); code != 0 {
		t.Fatal(e)
	}
	o, _ := db.LoadOwned(x.ledger)
	if !reflect.DeepEqual(o.DBs, []string{"shop", "blog"}) {
		t.Fatalf("%+v", o)
	}
	n := len(x.f.Lines())
	code, _, e := x.run("", "drop", "wordpress")
	if code != 1 || !strings.Contains(e, "not created by meow") {
		t.Fatalf("%d %q", code, e)
	}
	if len(x.f.Lines()) != n {
		t.Fatal("exec ran")
	}
	if code, _, e := x.run("", "create", "Bad;Name"); code != 1 || !strings.Contains(e, "invalid or reserved database name") {
		t.Fatalf("%d %q", code, e)
	}
}

func TestDBUserAddGeneratesStoresAndPrintsOnce(t *testing.T) {
	x := withDB(t)
	code, out, e := x.run("", "user", "add", "bloguser", "--db", "shop", "--priv", "read_only")
	if code != 0 {
		t.Fatal(e)
	}
	sql := x.stdins()
	if len(sql) != 4 || !strings.HasPrefix(sql[0], "CREATE USER 'bloguser'@'localhost' IDENTIFIED BY '") {
		t.Fatalf("%q", sql)
	}
	pw := strings.TrimSuffix(sql[0][strings.LastIndex(sql[0][:len(sql[0])-3], "'")+1:], "';\n")
	if len(pw) != 24 || !db.ValidPassword(pw) {
		t.Fatalf("password %q", pw)
	}
	if strings.Count(out, pw) != 1 {
		t.Fatalf("password must be printed exactly once:\n%s", out)
	}
	if v, ok, _ := x.creds.Get("bloguser_db_password"); !ok || v != pw {
		t.Fatalf("stored %q %v", v, ok)
	}
	if v, _, _ := x.creds.Get("bloguser_db_user"); v != "bloguser" {
		t.Fatalf("user %q", v)
	}
	for _, l := range x.f.Lines() {
		if strings.Contains(l, pw) {
			t.Fatalf("password in argv: %q", l)
		}
	}
	// and the user is now managed
	o, _ := db.LoadOwned(x.ledger)
	if !reflect.DeepEqual(o.Users, []string{"app@localhost", "bloguser@localhost"}) {
		t.Fatalf("%+v", o)
	}
}

func TestDBPasswdGeneratedIsStored(t *testing.T) {
	x := withDB(t)
	code, out, e := x.run("", "user", "passwd", "app")
	if code != 0 {
		t.Fatal(e)
	}
	v, ok, _ := x.creds.Get("app_db_password")
	if !ok || strings.Count(out, v) != 1 || !strings.Contains(x.stdins()[0], "IDENTIFIED BY '"+v+"'") {
		t.Fatalf("%q %v\n%s", v, ok, out)
	}
}

func TestDBDryRun(t *testing.T) {
	for _, args := range [][]string{
		{"create", "blog"}, {"drop", "shop"}, {"user", "add", "bloguser", "--db", "shop"}, {"user", "passwd", "app"},
		{"user", "drop", "app"}, {"grant", "app", "shop", "--priv", "all"}, {"revoke", "app", "shop"},
	} {
		x := withDB(t)
		before, _ := db.LoadOwned(x.ledger)
		code, out, e := x.run("", append([]string{"--dry-run"}, args...)...)
		if code != 0 {
			t.Errorf("%v: %s", args, e)
			continue
		}
		if len(x.f.Lines()) != 0 {
			t.Errorf("%v: ran %v", args, x.f.Lines())
		}
		if after, _ := db.LoadOwned(x.ledger); !reflect.DeepEqual(before, after) {
			t.Errorf("%v: ledger changed", args)
		}
		if names, _ := x.creds.List(); len(names) != 0 {
			t.Errorf("%v: stored %v", args, names)
		}
		if !strings.Contains(out, "[dry-run]") || strings.Contains(out, "password:") {
			t.Errorf("%v: out %q", args, out)
		}
	}
}

func TestDBRejectsBadInput(t *testing.T) {
	x := withDB(t)
	for _, args := range [][]string{
		{"user", "add", "root"}, {"user", "add", "app", "--host", "%"}, {"user", "add", "bloguser", "--db", "shop", "--priv", "ALL PRIVILEGES"},
		{"grant", "app", "shop"}, {"grant", "app", "shop", "--priv", "SUPER"}, {"grant", "app", "shop", "--priv", "GRANT OPTION"},
		{"grant", "app", "*.*", "--priv", "all"}, {"user", "passwd", "app", "--password-stdin"}, // empty stdin
		{"create", "mysql"}, {"create", "blog", "--charset", "utf8"}, {"user", "drop", "nobody"},
	} {
		if code, _, _ := x.run("", args...); code != 1 {
			t.Errorf("%v accepted", args)
		}
	}
	if code, _, _ := x.run("short\n", "user", "passwd", "app", "--password-stdin"); code != 1 {
		t.Error("short password accepted")
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("exec ran: %v", x.f.Lines())
	}
}

func TestDBServerErrorDoesNotLeakPassword(t *testing.T) {
	x := withDB(t)
	x.f.On("mariadb --batch --skip-column-names --default-character-set=utf8mb4",
		sys.Result{Stderr: []byte("ERROR 1064 (42000): near 'Sup3rSecret!'")}, errors.New("exit status 1"))
	code, out, e := x.run("Sup3rSecret!\n", "user", "passwd", "app", "--password-stdin")
	if code != 1 || strings.Contains(out+e, "Sup3rSecret") || !strings.Contains(e, "ERROR 1064 (42000)") {
		t.Fatalf("%d %q %q", code, out, e)
	}
}

func TestDBList(t *testing.T) {
	x := withDB(t)
	x.f.On("mariadb --batch --skip-column-names --default-character-set=utf8mb4", sys.Result{Stdout: []byte(
		"D\tshop\tutf8mb4\tutf8mb4_bin\nD\twordpress\tutf8mb4\tutf8mb4_unicode_ci\n" +
			"U\t'app'@'localhost'\t\t\nU\t'wp'@'localhost'\t\t\n" +
			"G\t'app'@'localhost'\tshop\tSELECT\nG\t'wp'@'localhost'\twordpress\tALL PRIVILEGES\n")}, nil)
	code, out, e := x.run("", "list")
	if code != 0 {
		t.Fatal(e)
	}
	for _, want := range []string{"shop", "yes", "wordpress", "app", "wp@localhost", "ALL PRIVILEGES"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "wordpress") && strings.Contains(l, "yes") {
			t.Errorf("wordpress flagged managed: %q", l)
		}
	}
}

func TestDBHelpAndRootOnly(t *testing.T) {
	_, out, _ := run("help")
	if !strings.Contains(out, "Databases") || !strings.Contains(out, "db ") {
		t.Errorf("help:\n%s", out)
	}
	// the real openEnv refuses non-root before touching anything
	if code, _, e := runWith(Host{Geteuid: func() int { return 1000 }}, "db", "list"); code == 0 || e == "" {
		t.Errorf("db list as non-root: %d %q", code, e)
	}
}

// meow db user passwd waits for the site database lock that provisioning and
// secret rotate hold, so the account and the stored password change together.
func TestDBPasswdWaitsForTheSiteDBLock(t *testing.T) {
	x := withDB(t)
	_, release, err := db.LockSiteCredentials(hostlock.WithOp(context.Background(), "meow site add a.com"), x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		code   int
		out, e string
	}
	done := make(chan result, 1)
	go func() {
		code, out, e := x.run("", "user", "passwd", "app")
		done <- result{code, out, e}
	}()
	select {
	case r := <-done:
		release()
		t.Fatalf("passwd ran while the lock was held: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	if len(x.f.Lines()) != 0 {
		release()
		t.Fatalf("ALTER USER ran while the lock was held: %v", x.f.Lines())
	}
	release()
	select {
	case r := <-done:
		if r.code != 0 {
			t.Fatalf("passwd after release: %s", r.e)
		}
		v, ok, _ := x.creds.Get("app_db_password")
		if !ok || !strings.Contains(x.stdins()[0], "IDENTIFIED BY '"+v+"'") {
			t.Fatalf("stored %q %v, stdin %q", v, ok, x.stdins())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("passwd did not run after the lock was released")
	}
}
