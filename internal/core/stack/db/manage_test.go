package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

const testPass = "S3cret-Pa55word!"

// mgmt returns a Server with a ledger seeded with shop/shop_db and app@localhost.
func mgmt(t *testing.T, x fix, engine string) (Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	if err := SaveOwned(path, Owned{DBs: []string{"shop", "shop_db"}, Users: []string{"app@localhost", "app@127.0.0.1"}}); err != nil {
		t.Fatal(err)
	}
	l, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	s := x.server(engine)
	s.Ledger = l
	return s, path
}

func sqlFail(f *sys.Fake, num string) {
	f.On("mariadb --batch --skip-column-names --default-character-set=utf8mb4",
		sys.Result{Stderr: []byte("ERROR " + num + " (HY000) at line 1: secret " + testPass)}, errors.New("exit status 1"))
}

func TestManageGoldenSQL(t *testing.T) {
	revoke := "REVOKE ALL PRIVILEGES ON `shop\\_db`.* FROM 'app'@'localhost';\n"
	revokeGO := "REVOKE GRANT OPTION ON `shop\\_db`.* FROM 'app'@'localhost';\n"
	grant := func(mariadb bool, privs string) string {
		g := "GRANT " + privs + " ON `shop\\_db`.* TO 'app'@'localhost';\n"
		if mariadb {
			g = NoAutoCreateUser + g
		}
		return g
	}
	ctx := context.Background()
	for _, engine := range []string{"mariadb", "mysql"} {
		maria := engine == "mariadb"
		cases := []struct {
			name string
			do   func(Server) error
			want []string
		}{
			{"create", func(s Server) error { return s.CreateDB(ctx, "blog", "utf8mb4", "utf8mb4_bin") },
				[]string{"CREATE DATABASE `blog` CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;\n"}},
			{"drop", func(s Server) error { return s.DropDB(ctx, "shop_db") },
				[]string{"DROP DATABASE IF EXISTS `shop_db`;\n"}},
			{"user", func(s Server) error { return s.CreateUser(ctx, "bloguser", "127.0.0.1", testPass) },
				[]string{"CREATE USER 'bloguser'@'127.0.0.1' IDENTIFIED BY '" + testPass + "';\n"}},
			{"passwd", func(s Server) error { return s.SetPassword(ctx, "app", "localhost", testPass) },
				[]string{"ALTER USER 'app'@'localhost' IDENTIFIED BY '" + testPass + "';\n"}},
			{"userdrop", func(s Server) error { return s.DropUser(ctx, "app", "localhost") },
				[]string{"DROP USER IF EXISTS 'app'@'localhost';\n"}},
			{"grant preset", func(s Server) error {
				return s.Grant(ctx, "shop_db", "app", "localhost", Privileges{Preset: "read_only"})
			},
				[]string{revoke, revokeGO, grant(maria, "SELECT, SHOW VIEW")}},
			{"grant all", func(s Server) error { return s.Grant(ctx, "shop_db", "app", "localhost", Privileges{Preset: "all"}) },
				[]string{revoke, revokeGO, grant(maria, "ALL PRIVILEGES")}},
			{"grant list", func(s Server) error {
				p, err := ParsePrivileges("insert, select ,SELECT,create temporary  tables")
				if err != nil {
					return err
				}
				return s.Grant(ctx, "shop_db", "app", "localhost", p)
			}, []string{revoke, revokeGO, grant(maria, "SELECT, INSERT, CREATE TEMPORARY TABLES")}},
			{"revoke", func(s Server) error { return s.Revoke(ctx, "shop_db", "app", "localhost") }, []string{revoke, revokeGO}},
		}
		for _, c := range cases {
			x := newFix(t, false)
			s, _ := mgmt(t, x, engine)
			if err := c.do(s); err != nil {
				t.Fatalf("%s/%s: %v", engine, c.name, err)
			}
			var got []string
			for _, in := range x.f.Stdins() {
				got = append(got, string(in))
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s/%s: stdin\n got %q\nwant %q", engine, c.name, got, c.want)
			}
			for _, l := range x.f.Lines() {
				if l != engine+" --batch --skip-column-names --default-character-set=utf8mb4" {
					t.Errorf("%s/%s: argv %q", engine, c.name, l)
				}
			}
		}
	}
}

func TestManageNoSecretInArgvOrErrors(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	if err := s.CreateUser(ctx, "bloguser", "localhost", testPass); err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, x.f, testPass)

	sqlFail(x.f, "1044") // the client echoes the password in its message
	for _, err := range []error{
		s.CreateUser(ctx, "other", "localhost", testPass),
		s.SetPassword(ctx, "app", "localhost", testPass),
	} {
		var ce *ClientError
		if !errors.As(err, &ce) || ce.Num != "1044" || strings.Contains(err.Error(), testPass) {
			t.Fatalf("error %v", err)
		}
		if err.Error() != "db client failed: ERROR 1044 (HY000)" {
			t.Errorf("message %q", err.Error())
		}
	}
	assertNoSecret(t, x.f, testPass)
}

func TestManageOwnershipAndTolerance(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, path := mgmt(t, x, "mariadb")

	// unmanaged objects are refused before any exec
	for _, err := range []error{
		s.DropDB(ctx, "wordpress"), s.DropUser(ctx, "wp", "localhost"), s.SetPassword(ctx, "wp", "localhost", testPass),
		s.Grant(ctx, "wordpress", "app", "localhost", Privileges{Preset: "all"}),
		s.Grant(ctx, "shop", "wp", "localhost", Privileges{Preset: "all"}),
		s.Revoke(ctx, "shop", "app", "10.0.0.1"),
		s.DropUser(ctx, "app", "127.0.0.1x"),
	} {
		if err == nil {
			t.Fatal("accepted")
		}
	}
	if !errors.Is(s.DropDB(ctx, "wordpress"), ErrNotManaged) {
		t.Fatal("unmanaged drop not refused as ErrNotManaged")
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("exec ran: %v", x.f.Lines())
	}
	// a server without a ledger manages nothing
	bare := x.server("mariadb")
	if !errors.Is(bare.DropDB(ctx, "shop"), ErrNotManaged) {
		t.Fatal("bare server dropped a database")
	}

	// already exists
	sqlFail(x.f, "1007")
	if err := s.CreateDB(ctx, "shop", "utf8mb4", "utf8mb4_bin"); !errors.Is(err, ErrExists) {
		t.Fatalf("%v", err)
	}
	sqlFail(x.f, "1396")
	if err := s.CreateUser(ctx, "app", "localhost", testPass); !errors.Is(err, ErrExists) {
		t.Fatalf("%v", err)
	}
	// 1141 (no such grant) is tolerated on revoke only
	sqlFail(x.f, "1141")
	if err := s.Revoke(ctx, "shop", "app", "localhost"); err != nil {
		t.Fatalf("1141 on revoke: %v", err)
	}
	if err := s.DropDB(ctx, "shop"); err == nil {
		t.Fatal("1141 tolerated on drop")
	}
	// a failed create is not recorded
	sqlFail(x.f, "1044")
	if err := s.CreateDB(ctx, "other", "utf8mb4", "utf8mb4_bin"); err == nil {
		t.Fatal("accepted")
	}
	o, _ := LoadOwned(path)
	if !reflect.DeepEqual(o.DBs, []string{"shop", "shop_db"}) {
		t.Fatalf("%+v", o)
	}
}

func TestManageLedgerLifecycleAndCompensation(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, path := mgmt(t, x, "mariadb")
	if err := s.CreateDB(ctx, "blog", "utf8mb4", "utf8mb4_bin"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser(ctx, "bloguser", "localhost", testPass); err != nil {
		t.Fatal(err)
	}
	o, _ := LoadOwned(path)
	if !reflect.DeepEqual(o.DBs, []string{"shop", "shop_db", "blog"}) || o.Users[len(o.Users)-1] != "bloguser@localhost" {
		t.Fatalf("%+v", o)
	}
	if err := s.DropDB(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if err := s.DropUser(ctx, "bloguser", "localhost"); err != nil {
		t.Fatal(err)
	}
	o, _ = LoadOwned(path)
	if !reflect.DeepEqual(o.DBs, []string{"shop", "shop_db"}) || len(o.Users) != 2 {
		t.Fatalf("%+v", o)
	}

	// the ownership file becomes unwritable: the object is dropped again
	if os.Geteuid() == 0 {
		return
	}
	dir := filepath.Dir(path)
	n := len(x.f.Stdins())
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	err := s.CreateDB(ctx, "blog", "utf8mb4", "utf8mb4_bin")
	var ow *OwnedWriteError
	if !errors.As(err, &ow) {
		t.Fatalf("%v", err)
	}
	var got []string
	for _, in := range x.f.Stdins()[n:] {
		got = append(got, string(in))
	}
	want := []string{"CREATE DATABASE `blog` CHARACTER SET utf8mb4 COLLATE utf8mb4_bin;\n", "DROP DATABASE IF EXISTS `blog`;\n"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestManageDryRunRunsNothing(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, true)
	s, path := mgmt(t, x, "mariadb")
	s.Ledger = NewDryLedger(s.Ledger.(*Ledger))
	before, _ := os.ReadFile(path)
	for _, err := range []error{
		s.CreateDB(ctx, "blog", "utf8mb4", "utf8mb4_bin"),
		s.CreateUser(ctx, "bloguser", "localhost", testPass),
		s.SetPassword(ctx, "app", "localhost", testPass),
		s.Grant(ctx, "shop", "app", "localhost", Privileges{Preset: "all"}),
		s.Revoke(ctx, "shop", "app", "localhost"),
		s.DropDB(ctx, "shop"),
		s.DropUser(ctx, "app", "localhost"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("dry-run ran %v", x.f.Lines())
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("ledger changed in dry-run: %s", after)
	}
	// validation still applies in dry-run
	if err := s.CreateDB(ctx, "Bad;Name", "utf8mb4", "utf8mb4_bin"); err == nil {
		t.Fatal("hostile name accepted in dry-run")
	}
}

var hostileIdents = []string{"", "Shop", "1shop", "_shop", "sh op", "shop-db", "shop`", "shop'", "shop\"", "shop;", "shop\n", "shop\x00",
	"shop/*", "shop--", "shop\\", "sh%op", "shöp", strings.Repeat("a", 33), "mysql", "root", "test", "information_schema", "sys"}

var hostilePasswords = []string{"", "short", "has space 12345", "quote'12345678", "dq\"12345678", "back`tick1234", "back\\slash1234",
	"nl\n12345678", "nul\x0012345678", "ünïcödé12345", strings.Repeat("a", 129), "x'; DROP USER 'root'@'localhost'; --"}

func TestManageRejectsHostileInput(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	var errs []error
	for _, id := range hostileIdents {
		errs = append(errs,
			s.CreateDB(ctx, id, "utf8mb4", "utf8mb4_bin"), s.DropDB(ctx, id),
			s.CreateUser(ctx, id, "localhost", testPass), s.SetPassword(ctx, id, "localhost", testPass), s.DropUser(ctx, id, "localhost"),
			s.Grant(ctx, id, "app", "localhost", Privileges{Preset: "all"}), s.Grant(ctx, "shop", id, "localhost", Privileges{Preset: "all"}),
			s.Revoke(ctx, id, "app", "localhost"), s.Revoke(ctx, "shop", id, "localhost"))
	}
	// test_ is reserved for database names only
	errs = append(errs, s.CreateDB(ctx, "test_x", "utf8mb4", "utf8mb4_bin"), s.DropDB(ctx, "test_x"))
	for _, pw := range hostilePasswords {
		errs = append(errs, s.CreateUser(ctx, "app", "localhost", pw), s.SetPassword(ctx, "app", "localhost", pw))
	}
	for _, h := range []string{"", "%", "10.0.0.%", "localhost'", "localhost\n", "-localhost", "::1%eth0"} {
		errs = append(errs, s.CreateUser(ctx, "app", h, testPass), s.DropUser(ctx, "app", h),
			s.Grant(ctx, "shop", "app", h, Privileges{Preset: "all"}))
	}
	for _, cs := range [][2]string{{"", ""}, {"utf8mb4", ""}, {"utf8mb4", "latin1_bin"}, {"utf8", "utf8_general_ci"}, {"utf8mb4", "utf8mb4_bin; DROP"}} {
		errs = append(errs, s.CreateDB(ctx, "blog", cs[0], cs[1]))
	}
	for _, p := range []Privileges{{}, {Preset: "ALL"}, {Preset: "SUPER"}, {Preset: "read_only;"}, {Preset: "all", List: []string{"SELECT"}},
		{List: []string{"ALL PRIVILEGES"}}, {List: []string{"GRANT OPTION"}}, {List: []string{"SELECT", "SUPER"}}, {List: []string{"FILE"}},
		{List: []string{"select"}}, {List: []string{"SELECT ON *.* TO 'root'@'%' --"}}, {List: []string{"PROCESS"}}} {
		errs = append(errs, s.Grant(ctx, "shop", "app", "localhost", p))
	}
	for i, err := range errs {
		var inv *InvalidError
		if !errors.As(err, &inv) {
			t.Errorf("case %d: not rejected as invalid: %v", i, err)
		}
		if err != nil && strings.Contains(err.Error(), testPass) {
			t.Errorf("password in error")
		}
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("exec ran for hostile input: %v", x.f.Lines())
	}
}

func TestParsePrivileges(t *testing.T) {
	for _, bad := range []string{"", ",", "ALL", "all privileges", "SUPER", "GRANT OPTION", "SELECT;DROP", "SELECT,,INSERT", "read_only,SELECT", "*.*"} {
		if _, err := ParsePrivileges(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	p, err := ParsePrivileges("alter routine,create view")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := p.sql(); got != "CREATE VIEW, ALTER ROUTINE" {
		t.Errorf("%q", got)
	}
	for _, name := range PrivilegeList {
		if _, err := ParsePrivileges(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestList(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	x.f.On("mariadb --batch --skip-column-names --default-character-set=utf8mb4", sys.Result{Stdout: []byte(
		"D\tinformation_schema\tutf8\tutf8_general_ci\n" +
			"D\tshop_db\tutf8mb4\tutf8mb4_bin\n" +
			"D\twordpress\tutf8mb4\tutf8mb4_unicode_ci\n" +
			"U\t'app'@'localhost'\t\t\n" +
			"U\t'wp'@'localhost'\t\t\n" +
			// What the real clients print in --batch mode: the stored
			// pattern `shop\_db` with its backslash escaped again.
			"G\t'app'@'localhost'\tshop\\\\_db\tSELECT\n" +
			"G\t'app'@'localhost'\tshop\\\\_db\tINSERT\n" +
			"G\t'wp'@'localhost'\twordpress\tALL PRIVILEGES\n")}, nil)
	l, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantDB := []DatabaseInfo{{"information_schema", "utf8", "utf8_general_ci", false}, {"shop_db", "utf8mb4", "utf8mb4_bin", true},
		{"wordpress", "utf8mb4", "utf8mb4_unicode_ci", false}}
	wantU := []UserInfo{{"app", "localhost", true}, {"wp", "localhost", false}}
	wantG := []GrantInfo{{"shop_db", "app", "localhost", []string{"SELECT", "INSERT"}}, {"wordpress", "wp", "localhost", []string{"ALL PRIVILEGES"}}}
	if !reflect.DeepEqual(l.Databases, wantDB) || !reflect.DeepEqual(l.Users, wantU) || !reflect.DeepEqual(l.Grants, wantG) {
		t.Fatalf("%+v", l)
	}
	if got := string(x.f.Stdins()[0]); got != listSQL {
		t.Errorf("sql %q", got)
	}
	if strings.Contains(strings.Join(x.f.Lines(), " "), "SELECT") {
		t.Error("SQL in argv")
	}
	// read-only: runs in dry-run too
	xd := newFix(t, true)
	sd, _ := mgmt(t, xd, "mariadb")
	if _, err := sd.List(ctx); err != nil || len(xd.f.Lines()) != 1 {
		t.Fatalf("%v %v", err, xd.f.Lines())
	}
	sqlFail(x.f, "1045")
	if _, err := s.List(ctx); err == nil || err.Error() != "db client failed: ERROR 1045 (HY000)" {
		t.Fatalf("%v", err)
	}
}

func TestProvisionRecordsAndValidates(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, path := mgmt(t, x, "mariadb")
	p, err := s.Provision(ctx, "My-Site.example.com")
	if err != nil || p.Name != siteDBName("my-site.example.com", 0) {
		t.Fatalf("%+v %v", p, err)
	}
	o, _ := LoadOwned(path)
	if !slices.Contains(o.DBs, p.Name) || !slices.Contains(o.Users, p.User+"@localhost") {
		t.Fatalf("%+v", o)
	}
	if !ValidPassword(p.Pass) {
		t.Errorf("generated password fails the shared rule")
	}
	n := len(x.f.Lines())
	for _, bad := range []string{".", ""} {
		if _, err := s.Provision(ctx, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(x.f.Lines()) != n {
		t.Error("exec ran for a rejected name")
	}
	for input, want := range map[string]string{
		"test.example": "db_test_example",
		"1site.com":    "db_1site_com",
		"mysql":        "db_mysql",
	} {
		p, err := s.Provision(ctx, input)
		if err != nil || !strings.HasPrefix(p.Name, want+"_") || p.User != p.Name {
			t.Errorf("Provision(%q) = %+v, %v; want %q", input, p, err, want)
		}
	}
}

func TestAdopt(t *testing.T) {
	ctx := context.Background()
	const listing = "D\tinformation_schema\tutf8\tutf8_general_ci\nD\tmysql\tlatin1\tlatin1_swedish_ci\nD\twordpress\tutf8mb4\tutf8mb4_bin\n" +
		"U\t'wp'@'localhost'\t\t\nU\t'mysql'@'localhost'\t\t\n"
	x := newFix(t, false)
	s, path := mgmt(t, x, "mariadb")
	x.f.On("mariadb --batch --skip-column-names --default-character-set=utf8mb4", sys.Result{Stdout: []byte(listing)}, nil)
	if err := s.AdoptDB(ctx, "wordpress"); err != nil {
		t.Fatal(err)
	}
	if err := s.AdoptDB(ctx, "wordpress"); err != nil { // idempotent
		t.Fatal(err)
	}
	if err := s.AdoptUser(ctx, "wp", "localhost"); err != nil {
		t.Fatal(err)
	}
	o, _ := LoadOwned(path)
	if !reflect.DeepEqual(o.DBs, []string{"shop", "shop_db", "wordpress"}) || !slices.Contains(o.Users, "wp@localhost") {
		t.Fatalf("%+v", o)
	}
	// refused before any client run: reserved/system, invalid, bad host
	before := len(x.f.Lines())
	for _, n := range []string{"mysql", "sys", "information_schema", "performance_schema", "test_x", "Bad", "a`b", ""} {
		var inv *InvalidError
		if err := s.AdoptDB(ctx, n); !errors.As(err, &inv) {
			t.Errorf("AdoptDB(%q) = %v", n, err)
		}
	}
	for _, u := range [][2]string{{"mysql", "localhost"}, {"sys", "localhost"}, {"wp", "%"}, {"wp", "10.0.0.1/24"}, {"x'", "localhost"}} {
		var inv *InvalidError
		if err := s.AdoptUser(ctx, u[0], u[1]); !errors.As(err, &inv) {
			t.Errorf("AdoptUser(%v) = %v", u, err)
		}
	}
	if len(x.f.Lines()) != before {
		t.Error("validation must precede any client run")
	}
	// valid but not on the server
	if err := s.AdoptDB(ctx, "ghost"); !errors.Is(err, ErrNotOnServer) {
		t.Fatal(err)
	}
	if err := s.AdoptUser(ctx, "ghost", "localhost"); !errors.Is(err, ErrNotOnServer) {
		t.Fatal(err)
	}
	if o2, _ := LoadOwned(path); !reflect.DeepEqual(o, o2) {
		t.Fatalf("%+v", o2)
	}
	for _, in := range x.f.Stdins() { // only the read-only listing ever ran
		if string(in) != listSQL {
			t.Fatalf("%q", in)
		}
	}
}

func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{"read_only": "read_only", "insert, select": "SELECT, INSERT"} {
		p, err := ParsePrivileges(in)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := p.Canonical(); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
	for _, bad := range []string{"", "ALL", "SELECT,GRANT OPTION", "read_only,SELECT", "ALL PRIVILEGES", "SELECT;DROP"} {
		if _, err := ParsePrivileges(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// In one dry run a later step sees what an earlier one pretended to create:
// create user then grant previews cleanly, with nothing written.
func TestManageDryRunChainsThroughDryLedger(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, true)
	s, path := mgmt(t, x, "mariadb")
	before, _ := os.ReadFile(path)
	if err := s.Grant(ctx, "shop", "newbie", "localhost", Privileges{Preset: "all"}); !errors.Is(err, ErrNotManaged) {
		t.Fatalf("grant to an unknown user must be refused, got %v", err)
	}
	s.Ledger = NewDryLedger(s.Ledger.(*Ledger))
	if err := s.CreateUser(ctx, "newbie", "localhost", testPass); err != nil {
		t.Fatal(err)
	}
	if err := s.Grant(ctx, "shop", "newbie", "localhost", Privileges{Preset: "all"}); err != nil {
		t.Fatalf("chained grant did not preview: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("ledger changed in dry-run: %s", after)
	}
}

func TestManageDryRunRefusesPersistedLedger(t *testing.T) {
	x := newFix(t, true)
	s, _ := mgmt(t, x, "mariadb")
	if err := s.CreateUser(context.Background(), "newbie", "localhost", testPass); err == nil {
		t.Fatal("dry-run with a persisted Ledger must fail loudly")
	}
}
