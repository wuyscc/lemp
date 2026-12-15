package db

// Real-server checks of the management methods. They run only with
// MEOW_REAL_DB=mariadb|mysql and that client on PATH, connect as root over
// the local socket (no password, as meow's install leaves it) and create and
// drop databases and accounts named mv_*, so run them only against a
// throwaway server: tests/real/run.sh starts one per engine in a container.
// `go test ./...` skips them.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"meow/internal/core/secrets"
	"meow/internal/core/sys"
)

// realPass uses every class of the password alphabet, including the
// characters that matter to a SQL literal or a client (; # $ ! @ % ...).
const realPass = "Mv1!#$%&()*+,./:;<=>?@[]^_{|}~-x"

var realDBs = []string{"mv_shop_a", "mv_shopxa", "mv_adopt", "mv_ledger", "mv_site_db"}
var realUsers = []string{"mv_u1", "mv_u2", "mv_ghost", "mv_adoptu", "mv_wide", "mv_site_user"}

func realDB(t *testing.T) Server {
	t.Helper()
	eng := os.Getenv("MEOW_REAL_DB")
	if eng == "" {
		t.Skip("set MEOW_REAL_DB=mariadb|mysql (against a throwaway server) to run against a real database")
	}
	if eng != "mariadb" && eng != "mysql" {
		t.Fatalf("MEOW_REAL_DB=%q", eng)
	}
	s := Server{Engine: eng, Runner: sys.Exec{}}
	if _, err := exec.LookPath(s.Client()); err != nil {
		t.Skip(s.Client() + " not on PATH")
	}
	l, err := NewLedger(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.Ledger = l
	cleanReal(t, s)
	t.Cleanup(func() { cleanReal(t, s) })
	t.Logf("server: %s", rootSQL(t, s, "SELECT VERSION();"))
	return s
}

func cleanReal(t *testing.T, s Server) {
	var b strings.Builder
	for _, d := range realDBs {
		b.WriteString("DROP DATABASE IF EXISTS `" + d + "`;\n")
	}
	for _, u := range realUsers {
		for _, h := range Hosts {
			b.WriteString("DROP USER IF EXISTS " + Account(u, h) + ";\n")
		}
	}
	rootSQL(t, s, b.String())
}

// rootSQL runs sql as root with raw (unescaped) batch output.
func rootSQL(t *testing.T, s Server, sql string) string {
	t.Helper()
	res, err := sys.Exec{}.Run(context.Background(), sys.Cmd{Name: s.Client(),
		Args: []string{"--batch", "--skip-column-names", "--raw"}, Stdin: strings.NewReader(sql)})
	if err != nil {
		t.Fatalf("root %q: %v: %s", sql, err, res.Stderr)
	}
	return strings.TrimSpace(string(res.Stdout))
}

// asUser runs sql as user (password in a 0600 option file, never argv) and
// returns the client's error output on failure.
func asUser(t *testing.T, s Server, user, pass, sql string) error {
	t.Helper()
	f := filepath.Join(t.TempDir(), "my.cnf")
	if err := os.WriteFile(f, []byte("[client]\nuser="+user+"\npassword=\""+pass+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := sys.Exec{}.Run(context.Background(), sys.Cmd{Name: s.Client(),
		Args: []string{"--defaults-extra-file=" + f, "--batch"}, Stdin: strings.NewReader(sql)})
	if err != nil {
		return fmt.Errorf("%v: %s", err, bytes.TrimSpace(res.Stderr))
	}
	return nil
}

// showGrants is SHOW GRANTS for an account, one grant per line, with the
// engines' quoting of the grantee (`u`@`h` vs 'u'@'h') made the same.
func showGrants(t *testing.T, s Server, user, host string) string {
	t.Helper()
	return strings.ReplaceAll(rootSQL(t, s, "SHOW GRANTS FOR "+Account(user, host)+";"), "`"+user+"`@`"+host+"`", Account(user, host))
}

func grantOf(l Listing, db, user, host string) *GrantInfo {
	for i, g := range l.Grants {
		if g.DB == db && g.User == user && g.Host == host {
			return &l.Grants[i]
		}
	}
	return nil
}

func mustList(t *testing.T, s Server) Listing {
	t.Helper()
	l, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestRealDBLifecycle(t *testing.T) {
	s := realDB(t)
	ctx := t.Context()
	const u, h = "mv_u1", "localhost"

	if err := s.CreateDB(ctx, "mv_shop_a", "utf8mb4", "utf8mb4_unicode_ci"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDB(ctx, "mv_shop_a", "utf8mb4", "utf8mb4_unicode_ci"); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v (want ErrExists from ERROR 1007)", err)
	}
	// The LIKE trap: a database that "mv_shop_a" matches when '_' is a wildcard.
	rootSQL(t, s, "CREATE DATABASE `mv_shopxa`;")
	if err := s.CreateUser(ctx, u, h, realPass); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateUser(ctx, u, h, realPass); !errors.Is(err, ErrExists) {
		t.Fatalf("second create user: %v (want ErrExists from ERROR 1396)", err)
	}
	if err := asUser(t, s, u, realPass, "SELECT 1;"); err != nil {
		t.Fatalf("login with the full-alphabet password: %v", err)
	}

	l := mustList(t, s)
	if !slices.ContainsFunc(l.Databases, func(d DatabaseInfo) bool {
		return d.Name == "mv_shop_a" && d.Managed && d.Charset == "utf8mb4" && d.Collation == "utf8mb4_unicode_ci"
	}) {
		t.Fatalf("databases %+v", l.Databases)
	}
	if !slices.ContainsFunc(l.Databases, func(d DatabaseInfo) bool { return d.Name == "mv_shopxa" && !d.Managed }) {
		t.Fatalf("unmanaged database not listed: %+v", l.Databases)
	}
	if !slices.Contains(l.Users, UserInfo{User: u, Host: h, Managed: true}) {
		t.Fatalf("users %+v", l.Users)
	}

	// Every preset and some custom lists: SHOW GRANTS has the escaped name,
	// List reports the unescaped one and ClassifyLive maps it back.
	for _, c := range []struct {
		p    Privileges
		want string
	}{
		{Privileges{Preset: "read_only"}, "read_only"},
		{Privileges{Preset: "read_write"}, "read_write"},
		{Privileges{Preset: "all"}, "all"},
		{Privileges{List: []string{"TRIGGER", "select", "CREATE VIEW", "INSERT"}}, "SELECT, INSERT, CREATE VIEW, TRIGGER"},
		{Privileges{List: []string{"SELECT", "SHOW VIEW"}}, "read_only"},
		{Privileges{List: PrivilegeList}, "all"},
	} {
		p := c.p
		p.List = slices.Clone(p.List)
		for i := range p.List {
			p.List[i] = strings.ToUpper(p.List[i])
		}
		if err := s.Grant(ctx, "mv_shop_a", u, h, p); err != nil {
			t.Fatalf("grant %+v: %v", c.p, err)
		}
		sg := showGrants(t, s, u, h)
		if !strings.Contains(sg, " ON `mv\\_shop\\_a`.* TO "+Account(u, h)) || strings.Count(sg, "\n") != 1 {
			t.Fatalf("SHOW GRANTS after %+v:\n%s", c.p, sg)
		}
		g := grantOf(mustList(t, s), "mv_shop_a", u, h)
		if g == nil {
			t.Fatalf("List has no grant on mv_shop_a after %+v: %+v", c.p, mustList(t, s).Grants)
		}
		got, ok := ClassifyLive(g.Privileges)
		if !ok || got != c.want {
			t.Fatalf("ClassifyLive(%v) = %q,%v want %q (SHOW GRANTS: %s)", g.Privileges, got, ok, c.want, sg)
		}
	}
	// '_' is escaped: the grant does not reach mv_shopxa.
	if err := asUser(t, s, u, realPass, "USE mv_shop_a;"); err != nil {
		t.Fatal(err)
	}
	if err := asUser(t, s, u, realPass, "USE mv_shopxa;"); err == nil || !strings.Contains(err.Error(), "1044") {
		t.Fatalf("mv_shopxa reachable through the '_' wildcard: %v", err)
	}

	// Password change: the old one stops working.
	const newPass = "N3w;pass'?no" // contains a quote: refused before anything runs
	var inv *InvalidError
	if err := s.SetPassword(ctx, u, h, newPass); !errors.As(err, &inv) {
		t.Fatalf("quote in password: %v", err)
	}
	if err := s.SetPassword(ctx, u, h, "N3w;pass#ok$x"); err != nil {
		t.Fatal(err)
	}
	if asUser(t, s, u, realPass, "SELECT 1;") == nil || asUser(t, s, u, "N3w;pass#ok$x", "SELECT 1;") != nil {
		t.Fatal("password change not effective")
	}

	// Revoke leaves only USAGE; a second revoke (ERROR 1141) is not an error.
	for i := 0; i < 2; i++ {
		if err := s.Revoke(ctx, "mv_shop_a", u, h); err != nil {
			t.Fatalf("revoke %d: %v", i, err)
		}
	}
	if sg := showGrants(t, s, u, h); strings.Contains(sg, "shop") || !strings.Contains(sg, "USAGE") {
		t.Fatalf("after revoke:\n%s", sg)
	}
	if g := grantOf(mustList(t, s), "mv_shop_a", u, h); g != nil {
		t.Fatalf("List still has %+v", g)
	}

	// Unmanaged objects are refused before any SQL.
	if err := s.DropDB(ctx, "mv_shopxa"); !errors.Is(err, ErrNotManaged) {
		t.Fatalf("drop unmanaged: %v", err)
	}

	if err := s.DropUser(ctx, u, h); err != nil {
		t.Fatal(err)
	}
	if err := s.DropDB(ctx, "mv_shop_a"); err != nil {
		t.Fatal(err)
	}
	if got := rootSQL(t, s, "SELECT COUNT(*) FROM mysql.user WHERE user='mv_u1';"); got != "0" {
		t.Fatalf("user still there: %s", got)
	}
	if got := rootSQL(t, s, "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name='mv_shop_a';"); got != "0" {
		t.Fatalf("database still there: %s", got)
	}
	o, _ := s.Ledger.Snapshot()
	if len(o.DBs) != 0 || len(o.Users) != 0 {
		t.Fatalf("ledger after drops: %+v", o)
	}
}

// A GRANT for an account the ledger knows but the server does not must fail
// and must not create the account (NO_AUTO_CREATE_USER on MariaDB, MySQL
// never auto-creates).
func TestRealGrantNeverCreatesAccount(t *testing.T) {
	s := realDB(t)
	ctx := t.Context()
	if err := s.CreateDB(ctx, "mv_shop_a", "utf8mb4", "utf8mb4_bin"); err != nil {
		t.Fatal(err)
	}
	if err := s.Ledger.Update(func(o *Owned) { o.Add(&o.Users, OwnedUser("mv_ghost", "localhost")) }); err != nil {
		t.Fatal(err)
	}
	err := s.Grant(ctx, "mv_shop_a", "mv_ghost", "localhost", Privileges{Preset: "all"})
	var ce *ClientError
	if !errors.As(err, &ce) || ce.Num == "" {
		t.Fatalf("grant to a missing account: %v", err)
	}
	t.Logf("grant to a missing account: %v", err)
	if strings.Contains(err.Error(), "mv_ghost") {
		t.Fatalf("client output leaked into the error: %v", err)
	}
	if got := rootSQL(t, s, "SELECT COUNT(*) FROM mysql.user WHERE user='mv_ghost';"); got != "0" {
		t.Fatal("GRANT created the account")
	}
	// Revoke from a missing account: both engines answer ERROR 1141, which
	// is tolerated, and nothing is created.
	if err := s.Revoke(ctx, "mv_shop_a", "mv_ghost", "localhost"); err != nil {
		t.Fatalf("revoke from a missing account: %v", err)
	}
	if got := rootSQL(t, s, "SELECT COUNT(*) FROM mysql.user WHERE user='mv_ghost';"); got != "0" {
		t.Fatal("REVOKE created the account")
	}
	// DropUser of a ledger-only account succeeds (IF EXISTS) and cleans the ledger.
	if err := s.DropUser(ctx, "mv_ghost", "localhost"); err != nil {
		t.Fatal(err)
	}
}

func TestRealAdoptAndClassify(t *testing.T) {
	s := realDB(t)
	ctx := t.Context()
	rootSQL(t, s, "CREATE DATABASE `mv_adopt` CHARACTER SET latin1 COLLATE latin1_swedish_ci;\n"+
		"CREATE USER 'mv_adoptu'@'127.0.0.1' IDENTIFIED BY 'Adopt-me-1';\n"+
		"GRANT SELECT, INSERT ON `mv\\_adopt`.* TO 'mv_adoptu'@'127.0.0.1';\n"+
		"CREATE USER 'mv_wide'@'localhost' IDENTIFIED BY 'Adopt-me-1';\n"+
		"GRANT ALL PRIVILEGES ON `mv\\_adopt`.* TO 'mv_wide'@'localhost' WITH GRANT OPTION;\n")
	if err := s.AdoptDB(ctx, "mv_adopt"); err != nil {
		t.Fatal(err)
	}
	if err := s.AdoptUser(ctx, "mv_adoptu", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AdoptUser(ctx, "mv_adoptu", "localhost"); !errors.Is(err, ErrNotOnServer) {
		t.Fatalf("adopt missing account: %v", err)
	}
	if err := s.AdoptDB(ctx, "mv_ledger"); !errors.Is(err, ErrNotOnServer) {
		t.Fatalf("adopt missing db: %v", err)
	}
	var inv *InvalidError
	if err := s.AdoptDB(ctx, "mysql"); !errors.As(err, &inv) {
		t.Fatalf("adopt mysql: %v", err)
	}
	l := mustList(t, s)
	if !slices.ContainsFunc(l.Databases, func(d DatabaseInfo) bool {
		return d.Name == "mv_adopt" && d.Managed && d.Charset == "latin1" && d.Collation == "latin1_swedish_ci"
	}) {
		t.Fatalf("adopted db %+v", l.Databases)
	}
	g := grantOf(l, "mv_adopt", "mv_adoptu", "127.0.0.1")
	if g == nil {
		t.Fatalf("no grant listed for the adopted account: %+v", l.Grants)
	}
	if c, ok := ClassifyLive(g.Privileges); !ok || c != "SELECT, INSERT" {
		t.Fatalf("ClassifyLive(%v) = %q %v", g.Privileges, c, ok)
	}
	w := grantOf(l, "mv_adopt", "mv_wide", "localhost")
	if w == nil {
		t.Fatalf("no grant listed for mv_wide: %+v", l.Grants)
	}
	c, ok := ClassifyLive(w.Privileges)
	t.Logf("ALL PRIVILEGES WITH GRANT OPTION lists as %v -> %q %v", w.Privileges, c, ok)
	if !ok || c != "all" {
		t.Fatalf("ClassifyLive(%v) = %q %v", w.Privileges, c, ok)
	}
	if s.Engine == "mariadb" {
		// MariaDB has database privileges outside the allowlist.
		rootSQL(t, s, "REVOKE ALL PRIVILEGES ON `mv\\_adopt`.* FROM 'mv_adoptu'@'127.0.0.1';\n"+
			"GRANT SELECT, DELETE HISTORY ON `mv\\_adopt`.* TO 'mv_adoptu'@'127.0.0.1';\n")
		g := grantOf(mustList(t, s), "mv_adopt", "mv_adoptu", "127.0.0.1")
		if g == nil {
			t.Fatal("grant missing")
		}
		if c, ok := ClassifyLive(g.Privileges); ok {
			t.Fatalf("ClassifyLive(%v) = %q, want not expressible", g.Privileges, c)
		}
	}
	// The adopted account can now be managed: grant replaces, drop works.
	if err := s.Grant(ctx, "mv_adopt", "mv_adoptu", "127.0.0.1", Privileges{Preset: "read_only"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := ClassifyLive(grantOf(mustList(t, s), "mv_adopt", "mv_adoptu", "127.0.0.1").Privileges); c != "read_only" {
		t.Fatalf("after grant: %q", c)
	}
	// An adopted account's GRANT OPTION (invisible to ClassifyLive, which
	// reported "all" above) does not survive a grant or a revoke: meow never
	// leaves GRANT OPTION behind. REVOKE ALL PRIVILEGES alone keeps it.
	if err := s.AdoptUser(ctx, "mv_wide", "localhost"); err != nil {
		t.Fatal(err)
	}
	if err := s.Grant(ctx, "mv_adopt", "mv_wide", "localhost", Privileges{Preset: "read_write"}); err != nil {
		t.Fatal(err)
	}
	if sg := showGrants(t, s, "mv_wide", "localhost"); strings.Contains(sg, "GRANT OPTION") {
		t.Fatalf("GRANT OPTION survived the grant:\n%s", sg)
	}
	rootSQL(t, s, "GRANT SELECT ON `mv\\_adopt`.* TO 'mv_wide'@'localhost' WITH GRANT OPTION;")
	if err := s.Revoke(ctx, "mv_adopt", "mv_wide", "localhost"); err != nil {
		t.Fatal(err)
	}
	if sg := showGrants(t, s, "mv_wide", "localhost"); strings.Contains(sg, "GRANT OPTION") || strings.Contains(sg, "adopt") {
		t.Fatalf("after revoke:\n%s", sg)
	}
	if err := s.DropUser(ctx, "mv_wide", "localhost"); err != nil {
		t.Fatal(err)
	}
	if err := s.DropUser(ctx, "mv_adoptu", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := s.DropDB(ctx, "mv_adopt"); err != nil {
		t.Fatal(err)
	}
}

// procRunner runs the client like sys.Exec, but holds stdin back until it
// has read the live process's argv and environment from /proc, so the check
// sees the process while it is running with the secret not yet sent.
type procRunner struct {
	t      *testing.T
	secret string
	seen   int
}

func (r *procRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if c.User != "" {
		return sys.Result{}, errors.New("procRunner cannot run as another user")
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return sys.Result{}, err
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		return sys.Result{}, err
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	var argv, env []byte
	for i := 0; i < 50; i++ { // wait for the exec to replace the forked child
		argv, _ = os.ReadFile("/proc/" + pid + "/cmdline")
		if bytes.Contains(argv, []byte(filepath.Base(c.Name))) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	env, _ = os.ReadFile("/proc/" + pid + "/environ")
	if !bytes.Contains(argv, []byte(filepath.Base(c.Name))) {
		r.t.Errorf("could not read the client's argv: %q", argv)
	}
	if bytes.Contains(argv, []byte(r.secret)) || bytes.Contains(env, []byte(r.secret)) {
		r.t.Errorf("password visible in /proc/%s: argv %q", pid, argv)
	}
	r.seen++
	if c.Stdin != nil {
		io.Copy(in, c.Stdin)
	}
	in.Close()
	err = cmd.Wait()
	res := sys.Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, &sys.ExitError{Cmd: c, Code: res.ExitCode}
		}
	}
	return res, err
}

func TestRealPasswordNeverInArgv(t *testing.T) {
	s := realDB(t)
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}
	ctx := t.Context()
	pr := &procRunner{t: t, secret: realPass}
	s.Runner = pr
	// The helper's argv (internal/helper dbArgv): explicit socket and user.
	s.Args = []string{"--protocol=SOCKET", "--socket=" + rootSQL(t, s, "SELECT @@socket;"), "--user=root",
		"--batch", "--skip-column-names", "--default-character-set=utf8mb4"}
	if err := s.CreateUser(ctx, "mv_u2", "localhost", realPass); err != nil {
		t.Fatal(err)
	}
	pr.secret = "Other-pass-9"
	if err := s.SetPassword(ctx, "mv_u2", "localhost", pr.secret); err != nil {
		t.Fatal(err)
	}
	// A failing statement: the error never carries client output.
	err := s.CreateUser(ctx, "mv_u2", "localhost", pr.secret)
	if !errors.Is(err, ErrExists) {
		t.Fatalf("recreate: %v", err)
	}
	if pr.seen < 3 {
		t.Fatalf("inspected %d client runs", pr.seen)
	}
	home, _ := os.UserHomeDir()
	for _, h := range []string{".mysql_history", ".mariadb_history"} {
		if b, err := os.ReadFile(filepath.Join(home, h)); err == nil && bytes.Contains(b, []byte("IDENTIFIED")) {
			t.Fatalf("%s records the statements", h)
		}
	}
	if err := s.DropUser(ctx, "mv_u2", "localhost"); err != nil {
		t.Fatal(err)
	}
}

func TestRealSiteDatabaseProvisioning(t *testing.T) {
	server := realDB(t)
	dir := t.TempDir()
	server.Creds = &secrets.Store{
		Path:   filepath.Join(dir, "creds.enc"),
		Sealer: &secrets.Sealer{Path: filepath.Join(dir, "key")},
	}
	ctx := context.Background()
	rootSQL(t, server, "CREATE USER 'mv_u1'@'localhost' IDENTIFIED BY 'ExistingPass9';")
	opts := SiteOptions{Name: "mv_site_db", User: "mv_u1", Creation: "example"}
	_, err := server.Provision(ctx, "site.example.com", opts)
	if !errors.Is(err, ErrExists) {
		t.Fatalf("existing account: %v", err)
	}
	if err := asUser(t, server, "mv_u1", "ExistingPass9", "SELECT 1;"); err != nil {
		t.Fatalf("pre-existing account password changed: %v", err)
	}
	if got := rootSQL(t, server, "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = 'mv_site_db';"); got != "" {
		t.Fatal("partially created database was retained")
	}

	opts.User = "mv_site_user"
	p, err := server.Provision(ctx, "site.example.com", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := asUser(t, server, p.User, p.Pass, "CREATE TABLE mv_site_db.demo (id INT);"); err != nil {
		t.Fatalf("site user cannot use its database: %v", err)
	}
	if retry, err := server.Provision(ctx, "site.example.com", opts); err != nil || retry != p {
		t.Fatal("retry did not recover the same credentials")
	}
}

func TestRealDatabaseLogging(t *testing.T) {
	s := realDB(t)
	ctx := context.Background()
	before, err := s.Logging(ctx)
	if err != nil || before.SlowEnabled == nil || before.SlowSeconds == nil ||
		before.BinlogEnabled == nil || before.BinlogExpiration == nil {
		t.Fatalf("logging capabilities: %+v, %v", before, err)
	}
	e := newConfirmEnv(t)
	update := LoggingUpdate{
		SlowEnabled: new(!*before.SlowEnabled),
		SlowSeconds: new(float64(1.25)),
		BinlogDays:  new(int64(17)),
	}
	got, err := s.ApplyLogging(ctx, e.loggingChange(ok), update)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.restarts) != 0 || *got.SlowEnabled != *update.SlowEnabled ||
		*got.SlowSeconds != *update.SlowSeconds || *got.BinlogExpiration != 17*86400 {
		t.Fatalf("live update: %+v (restarts: %v)", got, e.restarts)
	}
	file, _ := e.file()
	if path := os.Getenv("MEOW_REAL_LOGGING_FIXTURE"); path != "" {
		if err := os.WriteFile(path, []byte(file), 0644); err != nil {
			t.Fatal(err)
		}
	}

	if !strings.Contains(file, "binlog_expire_logs_seconds=1468800") || strings.Contains(file, "log_bin\n") {
		t.Fatalf("unexpected persisted settings: %s", file)
	}
}
