package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

const testPass = "S3cret-Pa55word!"

var mariadbDB = state.DB{Engine: "mariadb", Service: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"}
var mysqlRHEL = state.DB{Engine: "mysql", Service: "mysqld", Socket: "/var/lib/mysql/mysql.sock", Client: "mysql", DefaultsFile: "/root/.my.cnf"}

// defaultOwned is what most tests pretend the helper created earlier.
var defaultOwned = db.Owned{DBs: []string{"shop", "shop_db"}, Users: []string{"app@localhost", "app@127.0.0.1"}}

// dbServerAt starts a helper whose ownership file is path, seeded with o (nil = no file).
func dbServerAt(t *testing.T, engine state.DB, path string, o *db.Owned) (*Server, *fakeExec) {
	t.Helper()
	if o != nil {
		if err := db.SaveOwned(path, *o); err != nil {
			t.Fatal(err)
		}
	}
	fx := &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	s, err := New(Config{AllowedUIDs: []uint32{uint32(os.Getuid())}, DB: engine, OwnedFile: path, Runner: fx})
	if err != nil {
		t.Fatal(err)
	}
	return s, fx
}

func newDBServer(t *testing.T, db state.DB) (*Server, *fakeExec) {
	t.Helper()
	o := defaultOwned
	return dbServerAt(t, db, filepath.Join(t.TempDir(), "state.db"), &o)
}

func readOwned(t *testing.T, path string) db.Owned {
	t.Helper()
	o, err := db.LoadOwned(path)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// Golden: exact argv and exact SQL fed on stdin per client run, for both
// engines. Only the argv and MariaDB's NO_AUTO_CREATE_USER prefix differ.
func TestDBActionsGolden(t *testing.T) {
	argv := map[string]call{
		"mariadb": {"mariadb", "--protocol=SOCKET", "--socket=/run/mysqld/mysqld.sock", "--user=root",
			"--batch", "--skip-column-names", "--default-character-set=utf8mb4"},
		"mysql": {"mysql", "--defaults-extra-file=/root/.my.cnf", "--protocol=SOCKET", "--socket=/var/lib/mysql/mysql.sock",
			"--user=root", "--batch", "--skip-column-names", "--default-character-set=utf8mb4"},
	}
	revoke := "REVOKE ALL PRIVILEGES ON `shop\\_db`.* FROM 'app'@'localhost';\n"
	revokeGO := "REVOKE GRANT OPTION ON `shop\\_db`.* FROM 'app'@'localhost';\n"
	grant := func(engine, privs string) string {
		g := "GRANT " + privs + " ON `shop\\_db`.* TO 'app'@'localhost';\n"
		if engine == "mariadb" {
			g = "SET SESSION sql_mode = CONCAT_WS(',', NULLIF(@@sql_mode, ''), 'NO_AUTO_CREATE_USER');\n" + g
		}
		return g
	}
	for _, engine := range []string{"mariadb", "mysql"} {
		cases := []struct {
			action string
			args   any
			sql    []string
		}{
			{rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "shop_db", Charset: "utf8mb4", Collation: "utf8mb4_unicode_ci"},
				[]string{"CREATE DATABASE `shop_db` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n"}},
			{rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "legacy", Charset: "latin1", Collation: "latin1_swedish_ci"},
				[]string{"CREATE DATABASE `legacy` CHARACTER SET latin1 COLLATE latin1_swedish_ci;\n"}},
			{rpc.ActionDBDrop, rpc.DBNameArgs{Name: "shop_db"}, []string{"DROP DATABASE IF EXISTS `shop_db`;\n"}},
			{rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "app", Host: "localhost", Password: testPass},
				[]string{"CREATE USER 'app'@'localhost' IDENTIFIED BY '" + testPass + "';\n"}},
			{rpc.ActionDBUserSetPassword, rpc.DBUserArgs{User: "app", Host: "127.0.0.1", Password: testPass},
				[]string{"ALTER USER 'app'@'127.0.0.1' IDENTIFIED BY '" + testPass + "';\n"}},
			{rpc.ActionDBUserDrop, rpc.DBUserRef{User: "app", Host: "localhost"}, []string{"DROP USER IF EXISTS 'app'@'localhost';\n"}},
			{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop_db", User: "app", Host: "localhost", Privileges: "read_only"},
				[]string{revoke, revokeGO, grant(engine, "SELECT, SHOW VIEW")}},
			{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop_db", User: "app", Host: "localhost", Privileges: "read_write"},
				[]string{revoke, revokeGO, grant(engine, "SELECT, INSERT, UPDATE, DELETE, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, SHOW VIEW")}},
			{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop_db", User: "app", Host: "localhost", Privileges: "all"},
				[]string{revoke, revokeGO, grant(engine, "ALL PRIVILEGES")}},
			{rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: "shop_db", User: "app", Host: "localhost"}, []string{revoke, revokeGO}},
		}
		db := map[string]state.DB{"mariadb": mariadbDB, "mysql": mysqlRHEL}[engine]
		for _, c := range cases {
			s, fx := newDBServer(t, db)
			wantCode(t, do(s, c.action, c.args), "")
			for _, a := range fx.calls {
				if !reflect.DeepEqual(a, argv[engine]) {
					t.Fatalf("%s %s argv %v", engine, c.action, a)
				}
				if strings.Contains(strings.Join(a, " "), testPass) {
					t.Fatal("password in argv")
				}
			}
			if !reflect.DeepEqual(fx.stdin, c.sql) {
				t.Errorf("%s %s sql:\n%q\nwant:\n%q", engine, c.action, fx.stdin, c.sql)
			}
		}
	}
}

func TestDBActionsNeedEngine(t *testing.T) {
	s, fx := newDBServer(t, state.DB{})
	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "shop", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), rpc.CodeInvalidArgs)
	if len(fx.calls) != 0 {
		t.Fatal(fx.calls)
	}
}

var hostileIdents = []string{
	"", "a'b", "a`b", "a\"b", "a;b", "a b", "a\nb", "a\rb", "a\x00b", "a--b", "a/*b", "a\\b", "a.b", "a-b", "a%b", "a@b",
	"x'; DROP DATABASE mysql; --", "db`; DROP USER root; --", "Shop", "1shop", "_shop", "shöp", "shop\u200b", "ｓhop",
	strings.Repeat("a", 33), "mysql", "information_schema", "performance_schema", "sys", "root", "mariadb.sys", "debian-sys-maint",
}

var hostilePasswords = []string{
	"", "short", strings.Repeat("a", 129), "pass'word12", "pass\\word12", "pass\"word12", "pass`word12", "pass word12",
	"pass\nword12", "pass\x00word12", "pässwörd123", "password12 ", "pa'); DROP USER root; --",
}

// Hostile input is rejected before any exec.
func TestDBActionsRejectHostileInput(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB)
	type tc struct {
		action string
		args   any
	}
	var cases []tc
	for _, id := range hostileIdents {
		cases = append(cases,
			tc{rpc.ActionDBCreate, rpc.DBCreateArgs{Name: id, Charset: "utf8mb4", Collation: "utf8mb4_bin"}},
			tc{rpc.ActionDBDrop, rpc.DBNameArgs{Name: id}},
			tc{rpc.ActionDBUserCreate, rpc.DBUserArgs{User: id, Host: "localhost", Password: testPass}},
			tc{rpc.ActionDBUserSetPassword, rpc.DBUserArgs{User: id, Host: "localhost", Password: testPass}},
			tc{rpc.ActionDBUserDrop, rpc.DBUserRef{User: id, Host: "localhost"}},
			tc{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: id, User: "app", Host: "localhost", Privileges: "all"}},
			tc{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: id, Host: "localhost", Privileges: "all"}},
			tc{rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: id, User: "app", Host: "localhost"}},
			tc{rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: "shop", User: id, Host: "localhost"}},
		)
	}
	for _, pw := range hostilePasswords {
		cases = append(cases,
			tc{rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "app", Host: "localhost", Password: pw}},
			tc{rpc.ActionDBUserSetPassword, rpc.DBUserArgs{User: "app", Host: "localhost", Password: pw}})
	}
	for _, h := range []string{"", "%", "10.0.0.%", "localhost'", "localhost\n", "-localhost", "::1%eth0", "example_com"} {
		cases = append(cases,
			tc{rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "app", Host: h, Password: testPass}},
			tc{rpc.ActionDBUserDrop, rpc.DBUserRef{User: "app", Host: h}},
			tc{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: "app", Host: h, Privileges: "all"}})
	}
	for _, p := range []string{"", "ALL", "all privileges", "SUPER", "all, GRANT OPTION", "read_only;", "grant"} {
		cases = append(cases, tc{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: "app", Host: "localhost", Privileges: p}})
	}
	for _, cs := range [][2]string{{"", ""}, {"utf8mb4", ""}, {"utf8mb4", "latin1_bin"}, {"utf8", "utf8_general_ci"},
		{"utf8mb4", "utf8mb4_bin; DROP"}, {"binary", "binary"}} {
		cases = append(cases, tc{rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "shop", Charset: cs[0], Collation: cs[1]}})
	}
	// unknown fields (raw SQL, privileges as list, global scope) are refused by strict decoding
	for _, raw := range []map[string]any{
		{"name": "shop", "charset": "utf8mb4", "collation": "utf8mb4_bin", "sql": "DROP DATABASE mysql"},
		{"db": "shop", "user": "app", "host": "localhost", "privileges": "all", "scope": "*.*"},
		{"db": "shop", "user": "app", "host": "localhost", "privileges": []string{"SUPER"}},
	} {
		action := rpc.ActionDBCreate
		if _, ok := raw["db"]; ok {
			action = rpc.ActionDBGrantSet
		}
		cases = append(cases, tc{action, raw})
	}
	for _, c := range cases {
		r := do(s, c.action, c.args)
		if r.OK || r.Error == nil || r.Error.Code != rpc.CodeInvalidArgs {
			t.Errorf("%s %#v: accepted (%+v)", c.action, c.args, r.Error)
		}
		if r.Error != nil && strings.Contains(r.Error.Message, testPass) {
			t.Errorf("password in error")
		}
	}
	if len(fx.calls) != 0 {
		t.Fatalf("exec ran for hostile input: %v", fx.calls)
	}
}

func TestDBValidators(t *testing.T) {
	for _, ok := range []string{"a", "shop", "shop_db", "wp_2", "a" + strings.Repeat("b", 31)} {
		if !db.ValidName(ok) || !db.ValidUser(ok) {
			t.Errorf("rejected %q", ok)
		}
	}
	for _, bad := range hostileIdents {
		if db.ValidName(bad) || db.ValidUser(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, ok := range []string{"abcdefgh", testPass, "a!#$%&()*+,./:;<=>?@[]^_{|}~-0", strings.Repeat("x", 128)} {
		if !db.ValidPassword(ok) {
			t.Errorf("rejected %q", ok)
		}
	}
	for _, bad := range hostilePasswords {
		if db.ValidPassword(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

// Client failures surface only "ERROR <n> (<state>)": never the client's
// output (which can quote the statement and so the password).
func TestDBErrorsHidePassword(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	s, fx := newDBServer(t, mariadbDB)
	key := strings.Join(append([]string{"mariadb"}, s.dbArgv()...), " ")
	fx.out[key] = []byte("ERROR 1064 (42000) at line 1: You have an error in your SQL syntax near '" + testPass + "'")
	fx.fail[key] = errors.New("exit status 1")
	c := &rpc.Client{Socket: startServer(t, s)}
	for _, action := range []string{rpc.ActionDBUserCreate, rpc.ActionDBUserSetPassword} {
		err := c.Call(ctx5(t), action, rpc.DBUserArgs{User: "app", Host: "localhost", Password: testPass}, nil)
		var he *rpc.Error
		if !errors.As(err, &he) || he.Code != rpc.CodeDBFailed || he.Message != "db client failed: ERROR 1064 (42000)" {
			t.Fatalf("%s: %v", action, err)
		}
	}
	// no parsable error line: only the exit status
	fx.out[key] = []byte("garbage " + testPass)
	r := do(s, rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "app", Host: "localhost", Password: testPass})
	if r.Error == nil || r.Error.Code != rpc.CodeDBFailed || strings.Contains(r.Error.Message, testPass) || strings.Contains(r.Error.Message, "garbage") {
		t.Fatalf("%+v", r.Error)
	}
	if strings.Contains(logs.String(), testPass) {
		t.Fatalf("password logged: %s", logs.String())
	}
}

func TestDBExistsCodes(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB)
	key := strings.Join(append([]string{"mariadb"}, s.dbArgv()...), " ")
	fx.fail[key] = errors.New("exit status 1")
	fx.out[key] = []byte("ERROR 1007 (HY000) at line 1: Can't create database 'shop'; database exists")
	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "shop", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), rpc.CodeDBExists)
	fx.out[key] = []byte("ERROR 1396 (HY000) at line 1: Operation CREATE USER failed for 'app'@'localhost'")
	wantCode(t, do(s, rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "app", Host: "localhost", Password: testPass}), rpc.CodeDBExists)
	// 1396 on ALTER USER means the user is missing, not a duplicate
	wantCode(t, do(s, rpc.ActionDBUserSetPassword, rpc.DBUserArgs{User: "app", Host: "localhost", Password: testPass}), rpc.CodeDBFailed)
}

func TestNewRejectsBadDBConfig(t *testing.T) {
	for _, db := range []state.DB{
		{Engine: "postgres", Socket: "/run/x.sock", Client: "psql"},
		{Engine: "mysql", Socket: "run/mysqld.sock", Client: "mysql"},
		{Engine: "mysql", Socket: "/run/mysqld.sock", Client: "-e"},
		{Engine: "mysql", Socket: "/run/mysqld.sock", Client: "mysql --init-command=x"},
		{Engine: "mysql", Socket: "/run/mysqld.sock", Client: "mysql", DefaultsFile: "/root/../x"},
		{Engine: "mysql", Socket: "", Client: "mysql"},
		{Engine: "mysql", Socket: "/run/mysqld.sock", Client: "mysql"}, // no OwnedFile
	} {
		if _, err := New(Config{DB: db, Runner: &fakeExec{}}); err == nil {
			t.Errorf("accepted %+v", db)
		}
	}
}

// Legacy mysql.db seeds `test\_%` rows open to all accounts.
func TestDBNameTestPrefixReserved(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB)
	for _, n := range []string{"test", "test_", "test_shop", "test_1"} {
		if db.ValidName(n) {
			t.Errorf("accepted %q", n)
		}
		wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: n, Charset: "utf8mb4", Collation: "utf8mb4_bin"}), rpc.CodeInvalidArgs)
		wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: n, User: "app", Host: "localhost", Privileges: "all"}), rpc.CodeInvalidArgs)
	}
	for _, n := range []string{"tests", "testshop", "mytest_x"} {
		if !db.ValidName(n) {
			t.Errorf("rejected %q", n)
		}
	}
	if !db.ValidUser("test_user") {
		t.Error("prefix applies to databases only")
	}
	if len(fx.calls) != 0 {
		t.Fatal(fx.calls)
	}
}

func sqlFail(code string) ([]byte, error) {
	return []byte("ERROR " + code + " (42000) at line 1: x"), errors.New("exit status 1")
}

// Each REVOKE (all privileges, then grant option) runs alone and never
// GRANTs, so it cannot create an account; only ERROR 1141 (no such grant) is
// tolerated.
func TestRevokeNeverGrants(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB)
	fx.fn = func(in string) ([]byte, error) { return sqlFail("1141") }
	wantCode(t, do(s, rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: "shop", User: "app", Host: "localhost"}), "")
	if len(fx.stdin) != 2 {
		t.Fatalf("%q", fx.stdin)
	}
	for _, in := range fx.stdin {
		if strings.Contains(in, "GRANT ") && !strings.HasPrefix(in, "REVOKE GRANT OPTION ") || strings.Count(in, ";") != 1 ||
			!strings.HasPrefix(in, "REVOKE ") {
			t.Fatalf("%q", fx.stdin)
		}
	}
	for _, code := range []string{"1044", "1045", "1133", "1396"} {
		fx.fn = func(in string) ([]byte, error) { return sqlFail(code) }
		wantCode(t, do(s, rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: "shop", User: "app", Host: "localhost"}), rpc.CodeDBFailed)
	}
	// 1141 in a GRANT run is not tolerated
	fx.fn = func(in string) ([]byte, error) {
		if strings.HasPrefix(in, "REVOKE") {
			return nil, nil
		}
		return sqlFail("1141")
	}
	wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: "app", Host: "localhost", Privileges: "all"}), rpc.CodeDBFailed)
}

func TestGrantSetRevokeThenGrant(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB)
	// never granted before: 1141 on revoke, then the grant runs
	fx.fn = func(in string) ([]byte, error) {
		if strings.HasPrefix(in, "REVOKE") {
			return sqlFail("1141")
		}
		return nil, nil
	}
	wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: "app", Host: "localhost", Privileges: "read_only"}), "")
	if len(fx.stdin) != 3 || !strings.HasPrefix(fx.stdin[2], db.NoAutoCreateUser) {
		t.Fatalf("%q", fx.stdin)
	}
	// any other revoke failure stops before the grant
	fx.stdin = nil
	fx.fn = func(in string) ([]byte, error) { return sqlFail("1044") }
	wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: "app", Host: "localhost", Privileges: "all"}), rpc.CodeDBFailed)
	if len(fx.stdin) != 1 {
		t.Fatalf("%q", fx.stdin)
	}
}

// The helper refuses objects it did not create, before any exec.
func TestDBOwnershipEnforced(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB) // owns shop, shop_db, app@localhost, app@127.0.0.1
	for _, c := range []struct {
		action string
		args   any
	}{
		{rpc.ActionDBDrop, rpc.DBNameArgs{Name: "wordpress"}},
		{rpc.ActionDBUserDrop, rpc.DBUserRef{User: "wp", Host: "localhost"}},
		{rpc.ActionDBUserSetPassword, rpc.DBUserArgs{User: "wp", Host: "localhost", Password: testPass}},
		{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "wordpress", User: "app", Host: "localhost", Privileges: "all"}},
		{rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop", User: "wp", Host: "localhost", Privileges: "all"}},
		{rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: "wordpress", User: "app", Host: "localhost"}},
		{rpc.ActionDBGrantRevoke, rpc.DBGrantRef{DB: "shop", User: "wp", Host: "localhost"}},
	} {
		r := do(s, c.action, c.args)
		wantCode(t, r, rpc.CodeInvalidArgs)
		if r.Error.Message != "object not managed by the panel" {
			t.Errorf("%s: %q", c.action, r.Error.Message)
		}
	}
	if len(fx.calls) != 0 {
		t.Fatal(fx.calls)
	}
	// a known name with a different host is a different account
	s2, _ := dbServerAt(t, mariadbDB, filepath.Join(t.TempDir(), "state.db"), &db.Owned{DBs: []string{"shop"}, Users: []string{"app@localhost"}})
	wantCode(t, do(s2, rpc.ActionDBUserDrop, rpc.DBUserRef{User: "app", Host: "127.0.0.1"}), rpc.CodeInvalidArgs)
}

// Names are listed only after the SQL succeeded, and unlisted after a drop.
func TestDBOwnershipLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, fx := dbServerAt(t, mariadbDB, path, nil) // no file yet: empty
	listedDuringExec := false
	fx.fn = func(in string) ([]byte, error) {
		o, _ := db.LoadOwned(path)
		listedDuringExec = listedDuringExec || (strings.Contains(in, "`blog`") && slices.Contains(o.DBs, "blog")) ||
			(strings.Contains(in, "'bloguser'") && slices.Contains(o.Users, "bloguser@localhost"))
		return nil, nil
	}
	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "blog", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), "")
	wantCode(t, do(s, rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "bloguser", Host: "localhost", Password: testPass}), "")
	if listedDuringExec {
		t.Fatal("listed before the SQL ran")
	}
	if o := readOwned(t, path); !reflect.DeepEqual(o, db.Owned{DBs: []string{"blog"}, Users: []string{"bloguser@localhost"}}) {
		t.Fatalf("%+v", o)
	}
	wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "blog", User: "bloguser", Host: "localhost", Privileges: "all"}), "")

	// failed create does not list; failed drop keeps the listing
	fx.fn = func(string) ([]byte, error) { return sqlFail("1044") }
	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "other", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), rpc.CodeDBFailed)
	wantCode(t, do(s, rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "otheruser", Host: "localhost", Password: testPass}), rpc.CodeDBFailed)
	wantCode(t, do(s, rpc.ActionDBDrop, rpc.DBNameArgs{Name: "blog"}), rpc.CodeDBFailed)
	if o := readOwned(t, path); !reflect.DeepEqual(o, db.Owned{DBs: []string{"blog"}, Users: []string{"bloguser@localhost"}}) {
		t.Fatalf("%+v", o)
	}

	fx.fn = func(string) ([]byte, error) { return sqlFail("2013") }
	wantCode(t, do(s, rpc.ActionDBDrop, rpc.DBNameArgs{Name: "blog"}), rpc.CodeDBDropUnknown)
	wantCode(t, do(s, rpc.ActionDBUserDrop, rpc.DBUserRef{User: "bloguser", Host: "localhost"}), rpc.CodeDBDropUnknown)

	fx.fn = nil
	wantCode(t, do(s, rpc.ActionDBDrop, rpc.DBNameArgs{Name: "blog"}), "")
	wantCode(t, do(s, rpc.ActionDBUserDrop, rpc.DBUserRef{User: "bloguser", Host: "localhost"}), "")
	if o := readOwned(t, path); len(o.DBs)+len(o.Users) != 0 {
		t.Fatalf("%+v", o)
	}
	wantCode(t, do(s, rpc.ActionDBDrop, rpc.DBNameArgs{Name: "blog"}), rpc.CodeInvalidArgs)

	// the list survives a restart
	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "kept", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), "")
	s2, _ := dbServerAt(t, mariadbDB, path, nil)
	wantCode(t, do(s2, rpc.ActionDBDrop, rpc.DBNameArgs{Name: "kept"}), "")
}

// The ledger persists atomically in a private SQLite file.
func TestOwnedFileAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	s, _ := dbServerAt(t, mariadbDB, path, nil)
	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "blog", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), "")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", err, fi)
	}
	if owned := readOwned(t, path); !slices.Equal(owned.DBs, []string{"blog"}) || len(owned.Users) != 0 {
		t.Fatalf("%+v", owned)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("leftovers: %v", ents)
	}
}

func TestOwnedFileRefusesStart(t *testing.T) {
	dir := t.TempDir()
	start := func(path string) error {
		_, err := New(Config{DB: mariadbDB, OwnedFile: path, Runner: &fakeExec{}})
		return err
	}
	for name, body := range map[string]string{
		"corrupt": `{"dbs":["a"`, "unknown": `{"dbs":[],"users":[],"grants":[]}`, "null": `{"dbs":null,"users":[]}`,
		"trailing": `{"dbs":[],"users":[]} {}`, "array": `[]`, "empty": ``,
	} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(body), 0o600)
		if start(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	good := filepath.Join(dir, "good")
	if err := db.SaveOwned(good, db.Owned{}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644, 0o660} {
		if err := os.Chmod(good, mode); err != nil {
			t.Fatal(err)
		}
		if start(good) == nil {
			t.Errorf("mode %o accepted", mode)
		}
	}
	if err := os.Chmod(good, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	os.Symlink(good, link)
	if start(link) == nil {
		t.Error("symlink accepted")
	}
	if start(dir) == nil {
		t.Error("directory accepted")
	}
	if start("") == nil || start("relative.json") == nil {
		t.Error("missing/relative OwnedFile accepted with an engine")
	}
	if start(good) != nil || start(filepath.Join(dir, "missing.db")) != nil {
		t.Error("good or missing file refused")
	}
}

// If the ownership write fails after a create, the object is dropped again.
func TestOwnedWriteFailureCompensates(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := filepath.Join(t.TempDir(), "lemp")
	os.Mkdir(dir, 0o700)
	path := filepath.Join(dir, "state.db")
	s, fx := dbServerAt(t, mariadbDB, path, nil)
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	wantCode(t, do(s, rpc.ActionDBCreate, rpc.DBCreateArgs{Name: "blog", Charset: "utf8mb4", Collation: "utf8mb4_bin"}), rpc.CodeIO)
	wantCode(t, do(s, rpc.ActionDBUserCreate, rpc.DBUserArgs{User: "bloguser", Host: "localhost", Password: testPass}), rpc.CodeIO)
	want := []string{
		"CREATE DATABASE `blog` CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;\n", "DROP DATABASE IF EXISTS `blog`;\n",
		"CREATE USER 'bloguser'@'localhost' IDENTIFIED BY '" + testPass + "';\n", "DROP USER IF EXISTS 'bloguser'@'localhost';\n",
	}
	if !reflect.DeepEqual(fx.stdin, want) {
		t.Fatalf("%q", fx.stdin)
	}
	// still not owned
	wantCode(t, do(s, rpc.ActionDBDrop, rpc.DBNameArgs{Name: "blog"}), rpc.CodeInvalidArgs)
}

const liveListing = "D\tinformation_schema\tutf8\tutf8_general_ci\nD\tshop_db\tutf8mb4\tutf8mb4_bin\nD\twordpress\tutf8mb4\tutf8mb4_unicode_ci\n" +
	"U\t'app'@'localhost'\t\t\nU\t'wp'@'localhost'\t\t\n" +
	"G\t'wp'@'localhost'\twordpress\tALL PRIVILEGES\nG\t'app'@'localhost'\tshop\\_db\tSELECT\n"

func TestDBListAction(t *testing.T) {
	s, fx := newDBServer(t, mariadbDB)
	fx.fn = func(string) ([]byte, error) { return []byte(liveListing), nil }
	r := do(s, rpc.ActionDBList, struct{}{})
	wantCode(t, r, "")
	var got rpc.DBListResult
	if err := json.Unmarshal(r.Data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Databases) != 3 || got.Databases[1].Name != "shop_db" || !got.Databases[1].Managed || got.Databases[2].Managed ||
		got.Users[0].User != "app" || !got.Users[0].Managed || got.Users[1].Managed ||
		len(got.Grants) != 2 || got.Grants[1].DB != "wordpress" || got.Grants[1].Privileges[0] != "ALL PRIVILEGES" {
		t.Fatalf("%+v", got)
	}
	if len(fx.stdin) != 1 || strings.Contains(fx.stdin[0], "GRANT ") || strings.Contains(fx.stdin[0], "CREATE ") || strings.Contains(fx.stdin[0], "DROP ") {
		t.Fatalf("list must be read-only: %q", fx.stdin)
	}
	fx.fn = func(string) ([]byte, error) { return sqlFail("1045") }
	wantCode(t, do(s, rpc.ActionDBList, struct{}{}), rpc.CodeDBFailed)
	s2, _ := newDBServer(t, state.DB{})
	wantCode(t, do(s2, rpc.ActionDBList, struct{}{}), rpc.CodeInvalidArgs)
}

func TestDBAdoptAction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, fx := dbServerAt(t, mariadbDB, path, &db.Owned{DBs: []string{}, Users: []string{}})
	fx.fn = func(string) ([]byte, error) { return []byte(liveListing), nil }
	wantCode(t, do(s, rpc.ActionDBAdopt, rpc.DBAdoptArgs{DB: "wordpress"}), "")
	wantCode(t, do(s, rpc.ActionDBAdopt, rpc.DBAdoptArgs{User: "wp", Host: "localhost"}), "")
	if o := readOwned(t, path); !reflect.DeepEqual(o, db.Owned{DBs: []string{"wordpress"}, Users: []string{"wp@localhost"}}) {
		t.Fatalf("%+v", o)
	}
	// the adopted objects are now manageable
	fx.fn = nil
	wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "wordpress", User: "wp", Host: "localhost", Privileges: "read_only"}), "")

	n := len(fx.calls)
	for _, a := range []rpc.DBAdoptArgs{{DB: "mysql"}, {DB: "sys"}, {DB: "information_schema"}, {DB: "performance_schema"},
		{DB: "test_x"}, {DB: "Bad-Name"}, {DB: "a`b"}, {User: "mysql", Host: "localhost"}, {User: "wp", Host: "%"},
		{User: "wp", Host: "10.0.0.1/24"}, {User: "wp'--", Host: "localhost"}, {}, {DB: "wordpress", User: "wp", Host: "localhost"}} {
		wantCode(t, do(s, rpc.ActionDBAdopt, a), rpc.CodeInvalidArgs)
	}
	if len(fx.calls) != n {
		t.Fatalf("rejected adopt ran the client: %v", fx.calls[n:])
	}
	// valid name that is not on the server
	fx.fn = func(string) ([]byte, error) { return []byte(liveListing), nil }
	wantCode(t, do(s, rpc.ActionDBAdopt, rpc.DBAdoptArgs{DB: "ghost"}), rpc.CodeInvalidArgs)
	if o := readOwned(t, path); len(o.DBs) != 1 || len(o.Users) != 1 {
		t.Fatalf("%+v", o)
	}
}

func TestDBGrantCustomPrivileges(t *testing.T) {
	maria := "SET SESSION sql_mode = CONCAT_WS(',', NULLIF(@@sql_mode, ''), 'NO_AUTO_CREATE_USER');\n"
	s, fx := newDBServer(t, mariadbDB)
	wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop_db", User: "app", Host: "localhost", Privileges: "insert, select, create temporary tables"}), "")
	want := maria + "GRANT SELECT, INSERT, CREATE TEMPORARY TABLES ON `shop\\_db`.* TO 'app'@'localhost';\n"
	if len(fx.stdin) != 3 || fx.stdin[2] != want {
		t.Fatalf("%q", fx.stdin)
	}
	for _, p := range []string{"", "ALL PRIVILEGES", "ALL", "SELECT,GRANT OPTION", "SELECT, FILE", "SELECT;DROP USER x", "read_only,SELECT", "SUPER"} {
		s, fx := newDBServer(t, mariadbDB)
		wantCode(t, do(s, rpc.ActionDBGrantSet, rpc.DBGrantArgs{DB: "shop_db", User: "app", Host: "localhost", Privileges: p}), rpc.CodeInvalidArgs)
		if len(fx.calls) != 0 {
			t.Errorf("%q ran the client", p)
		}
	}
}
