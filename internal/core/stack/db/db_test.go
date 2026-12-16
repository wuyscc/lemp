package db

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/secrets"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type fix struct {
	f     *sys.Fake
	u     *ui.UI
	creds *secrets.Store
}

func newFix(t *testing.T, dry bool) fix {
	t.Helper()
	f := sys.NewFake()
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: f, DryRun: dry})
	dir := t.TempDir()
	st := &secrets.Store{Path: filepath.Join(dir, "credentials.enc"), Sealer: &secrets.Sealer{Path: filepath.Join(dir, "key")}}
	return fix{f, u, st}
}

func (x fix) server(engine string) Server {
	return Server{Engine: engine, Service: engine, Runner: x.f, UI: x.u, Creds: x.creds}
}

func TestClient(t *testing.T) {
	for engine, want := range map[string]string{"mariadb": "mariadb", "mysql": "mysql", "": "mysql"} {
		if got := (Server{Engine: engine}).Client(); got != want {
			t.Errorf("Client(%q) = %q want %q", engine, got, want)
		}
	}
}

func TestVersionAndScalar(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mariadb")
	x.f.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 11.8.2-MariaDB, client 15.2\n")}, nil)
	x.f.On("mariadb -N -e SELECT 1", sys.Result{Stdout: []byte("512.0000\n")}, nil)
	ctx := context.Background()
	if got := s.Version(ctx); got != "11.8.2" {
		t.Errorf("version = %q", got)
	}
	if got := s.Scalar(ctx, "SELECT 1"); got != "512.0000" {
		t.Errorf("scalar = %q", got)
	}
	if got := s.Scalar(ctx, "SELECT 2"); got != "" { // unregistered: empty output
		t.Errorf("scalar empty = %q", got)
	}
	x.f.On("mariadb -N -e SELECT 3", sys.Result{Stdout: []byte("x")}, errors.New("boom"))
	if got := s.Scalar(ctx, "SELECT 3"); got != "" {
		t.Errorf("scalar on failure = %q", got)
	}
}

func TestVersionBanners(t *testing.T) {
	cases := []struct{ engine, banner, want string }{
		{"mariadb", "mariadb  Ver 15.1 Distrib 11.8.2-MariaDB, for debian-linux-gnu (x86_64) using  EditLine wrapper\n", "11.8.2"},
		{"mysql", "mysql  Ver 8.4.3 for Linux on x86_64 (MySQL Community Server - GPL)\n", "8.4.3"},
		{"mariadb", "mariadb from 11.8.2-MariaDB, client 15.2\n", "11.8.2"},
		{"mysql", "garbage\n", ""},
	}
	for _, c := range cases {
		x := newFix(t, false)
		x.f.On(c.engine+" --version", sys.Result{Stdout: []byte(c.banner)}, nil)
		if got := x.server(c.engine).Version(context.Background()); got != c.want {
			t.Errorf("%q: got %q want %q", c.banner, got, c.want)
		}
	}
}

func TestProvision(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mariadb")
	ctx := context.Background()
	domain := "my-site.example.com"
	opts := SiteOptions{Creation: "creation"}
	p, err := s.Provision(ctx, domain, opts)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != siteDBName(domain, 0) || p.User != p.Name ||
		len(p.Pass) != 28 || !strings.HasSuffix(p.Pass, "aZ1!") || !ValidPassword(p.Pass) {
		t.Fatalf("unexpected provisioning result for %s/%s", p.Name, p.User)
	}
	sql := x.f.Stdins()
	if len(sql) != 3 || !strings.HasPrefix(string(sql[0]), "CREATE DATABASE `"+p.Name+"`") ||
		!strings.HasPrefix(string(sql[1]), "CREATE USER "+Account(p.User, "localhost")) ||
		!strings.Contains(string(sql[2]), "GRANT ALL PRIVILEGES ON "+GrantDB(p.Name)) {
		t.Fatal("expected a create-only database and user followed by a scoped grant")
	}
	if saved, ok, err := ReadSiteCredentials(x.creds, domain, opts.Creation); err != nil || !ok || saved != p {
		t.Fatal("credentials were not stored by identity")
	}
	if p2, err := s.Provision(ctx, domain, opts); err != nil || p2 != p || len(x.f.Stdins()) != 3 {
		t.Fatal("retry did not recover the same credentials without SQL")
	}
}

func TestProvisionLongName(t *testing.T) {
	x := newFix(t, false)
	long := strings.Repeat("a", 50)
	p, err := x.server("mysql").Provision(context.Background(), long+".com")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Name) != 32 || len(p.User) != 32 {
		t.Fatalf("%+v", p)
	}
	if got, ok, _ := ReadSiteCredentials(x.creds, long+".com", ""); !ok || got.Name != p.Name {
		t.Fatal("credentials were not found using the full domain")
	}
	if !strings.HasPrefix(x.f.Lines()[0], "mysql ") {
		t.Fatalf("lines %q", x.f.Lines())
	}
}

func TestProvisionReservedOrDigitPrefix(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"test.wuys.cc", "db_test_wuys_cc"},
		{"test", "db_test"},
		{"123.example.com", "db_123_example_com"},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			x := newFix(t, false)
			p, err := x.server("mariadb").Provision(context.Background(), tc.input)
			if err != nil {
				t.Fatalf("Provision(%q) error: %v", tc.input, err)
			}
			if !strings.HasPrefix(p.Name, tc.want+"_") || p.User != p.Name {
				t.Fatalf("Provision(%q) = %+v, want Name/User %q", tc.input, p, tc.want)
			}
		})
	}
}

func TestProvisionFailureLeavesPendingRecord(t *testing.T) {
	x := newFix(t, false)
	x.f.On("mariadb "+strings.Join(defaultArgs, " "), sys.Result{}, errors.New("down"))
	if _, err := x.server("mariadb").Provision(context.Background(), "a.com"); err == nil || !strings.Contains(err.Error(), "db_name") {
		t.Fatalf("err = %v", err)
	}
	if record, ok, err := readSiteDBRecord(x.creds, pendingSiteDBKey("a.com")); err != nil || !ok || record.Phase != creatingSiteDB {
		t.Fatalf("interrupted database creation did not retain its checkpoint: %t %v", ok, err)
	}
	if _, ok, err := ReadSiteCredentials(x.creds, "a.com", ""); err != nil || ok {
		t.Fatal("an interrupted creation published credentials")
	}
}

func TestProvisionPasswordPolicyRejectionAllowsRetry(t *testing.T) {
	x := newFix(t, false)
	server := x.server("mysql")
	domain := "wp.example.com"
	opts := SiteOptions{Name: "wp_db", User: "wp_user", Creation: "creation"}
	var statements []string
	server.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		raw, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		statements = append(statements, string(raw))
		if len(statements) == 2 {
			return sys.Result{Stderr: []byte("ERROR 1819 (HY000): policy detail")}, errors.New("exit status 1")
		}
		return sys.Result{}, nil
	})
	if _, err := server.Provision(t.Context(), domain, opts); err == nil ||
		!strings.Contains(err.Error(), "password policy") || strings.Contains(err.Error(), "policy detail") {
		t.Fatalf("expected a safe password policy error: %v", err)
	}
	if len(statements) != 3 || statements[2] != "DROP DATABASE `wp_db`" {
		t.Fatal("expected cleanup of only the newly created database")
	}
	if _, ok, err := readSiteDBRecord(x.creds, pendingSiteDBKey(domain)); err != nil || ok {
		t.Fatalf("password rejection left a pending record: %t, %v", ok, err)
	}
	p, err := server.Provision(t.Context(), domain, opts)
	if err != nil || p.Name != opts.Name || p.User != opts.User || len(statements) != 6 {
		t.Fatalf("retry did not provision the requested database and user: %v", err)
	}
}

func TestProvisionDryRun(t *testing.T) {
	x := newFix(t, true)
	if _, err := x.server("mariadb").Provision(context.Background(), "a.com"); err != nil {
		t.Fatal(err)
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("lines %q", x.f.Lines())
	}
	if names, _ := x.creds.List(); len(names) != 0 {
		t.Fatalf("saved %v", names)
	}
}

func TestProvisionCtx(t *testing.T) {
	x := newFix(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := x.server("mariadb").Provision(ctx, "a.com"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("lines %q", x.f.Lines())
	}
}

func TestAssertVersion(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	x.f.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 11.8.2-MariaDB, client 15.2\n")}, nil)
	if err := AssertVersion(ctx, x.f, x.u, "mariadb", "11.8"); err != nil {
		t.Fatal(err)
	}
	err := AssertVersion(ctx, x.f, x.u, "mariadb", "10.11")
	want := "Installed mariadb is not 10.11 (mariadb from 11.8.2-MariaDB, client 15.2). The official repo was probably not used."
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v", err)
	}
	// a longer major must not match: 8.4 vs 18.4.1, and 1.8 vs 11.8
	x.f.On("mysql --version", sys.Result{Stdout: []byte("mysql  Ver 18.4.1")}, nil)
	if err := AssertVersion(ctx, x.f, x.u, "mysql", "8.4"); err == nil {
		t.Fatal("18.4 matched 8.4")
	}
	x.f.On("mysql --version", sys.Result{Stdout: []byte("mysql  Ver 8.4.3 for Linux")}, nil)
	if err := AssertVersion(ctx, x.f, x.u, "mysql", "8.4"); err != nil {
		t.Fatal(err)
	}
	x.f.On("mysql --version", sys.Result{}, errors.New("not found"))
	err = AssertVersion(ctx, x.f, x.u, "mysql", "8.4")
	if err == nil || err.Error() != "Cannot run mysql --version." {
		t.Fatalf("err = %v", err)
	}
}

func TestAssertVersionDryRun(t *testing.T) {
	x := newFix(t, true)
	if err := AssertVersion(context.Background(), x.f, x.u, "mariadb", "11.8"); err != nil || len(x.f.Lines()) != 0 {
		t.Fatalf("err=%v lines=%q", err, x.f.Lines())
	}
}

// stubDistro runs a marker per call so the Fake sees the whole order.
type stubDistro struct {
	u        *ui.UI
	rootPass string
	rootErr  error
	rootRan  int
}

func (s *stubDistro) mark(ctx context.Context, name string) error {
	return s.u.Run(ctx, name, sys.Cmd{Name: "stub", Args: []string{name}})
}
func (s *stubDistro) MariaDBRepo(ctx context.Context, v string) error {
	return s.mark(ctx, "mariadb-repo "+v)
}
func (s *stubDistro) MariaDBInstall(ctx context.Context) error { return s.mark(ctx, "mariadb-install") }
func (s *stubDistro) MySQLRepo(ctx context.Context, v string) error {
	return s.mark(ctx, "mysql-repo "+v)
}
func (s *stubDistro) MySQLInstall(ctx context.Context) error { return s.mark(ctx, "mysql-install") }
func (s *stubDistro) MySQLService() string                   { return "mysqld" }
func (s *stubDistro) MySQLRoot(ctx context.Context) (string, error) {
	s.rootRan++
	return s.rootPass, s.rootErr
}

func newInstaller(x fix, d *stubDistro) Installer {
	d.u = x.u
	return Installer{D: d, S: svc.Manager{UI: x.u, Runner: x.f}, UI: x.u, Runner: x.f, Creds: x.creds}
}

const cleanupSQL = "DELETE FROM mysql.global_priv WHERE User=''; DROP DATABASE IF EXISTS test; FLUSH PRIVILEGES;\n"

func TestInstallMariaDB(t *testing.T) {
	x := newFix(t, false)
	x.f.On("mariadb --version", sys.Result{Stdout: []byte("mariadb  Ver 15.1 Distrib 11.8.2-MariaDB, for Linux")}, nil)
	s, err := newInstaller(x, &stubDistro{}).InstallMariaDB(context.Background(), "11.8")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stub mariadb-repo 11.8", "stub mariadb-install", "mariadb --version", "systemctl enable --now mariadb", "mariadb"}
	if got := x.f.Lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("lines = %q", got)
	}
	if got := string(x.f.Stdins()[4]); got != cleanupSQL {
		t.Fatalf("stdin = %q", got)
	}
	if s.Engine != "mariadb" || s.Service != "mariadb" || s.Creds != x.creds {
		t.Fatalf("server %+v", s)
	}
}

func TestInstallMariaDBWrongVersion(t *testing.T) {
	x := newFix(t, false)
	x.f.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 10.11.2-MariaDB")}, nil)
	_, err := newInstaller(x, &stubDistro{}).InstallMariaDB(context.Background(), "11.8")
	if err == nil || !strings.Contains(err.Error(), "Installed mariadb is not 11.8") {
		t.Fatalf("err = %v", err)
	}
	if n := len(x.f.Lines()); n != 3 {
		t.Fatalf("continued after failed assert: %q", x.f.Lines())
	}
}

func TestInstallMariaDBDryRun(t *testing.T) {
	x := newFix(t, true)
	d := &stubDistro{}
	if _, err := newInstaller(x, d).InstallMariaDB(context.Background(), "11.8"); err != nil {
		t.Fatal(err)
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("lines %q", x.f.Lines())
	}
}

func TestInstallMySQLDebian(t *testing.T) {
	x := newFix(t, false)
	x.f.On("mysql --version", sys.Result{Stdout: []byte("mysql  Ver 8.4.3 for Linux on x86_64")}, nil)
	d := &stubDistro{}
	s, err := newInstaller(x, d).InstallMySQL(context.Background(), "8.4")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stub mysql-repo 8.4", "stub mysql-install", "mysql --version", "systemctl enable --now mysqld"}
	if got := x.f.Lines(); !reflect.DeepEqual(got, want) {
		t.Fatalf("lines = %q", got)
	}
	if d.rootRan != 1 || s.Engine != "mysql" || s.Service != "mysqld" {
		t.Fatalf("rootRan=%d server=%+v", d.rootRan, s)
	}
	if names, _ := x.creds.List(); len(names) != 0 {
		t.Fatalf("saved %v", names)
	}
}

func TestInstallMySQLEL(t *testing.T) {
	x := newFix(t, false)
	x.f.On("mysql --version", sys.Result{Stdout: []byte("mysql  Ver 8.4.3 for Linux")}, nil)
	d := &stubDistro{rootPass: "Zk3Secret0Value1234567890aZ1!"}
	if _, err := newInstaller(x, d).InstallMySQL(context.Background(), "8.4"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := x.creds.Get("mysql_root_password"); err != nil || !ok || v != d.rootPass {
		t.Fatalf("cred = %q %v %v", v, ok, err)
	}
	assertNoSecret(t, x.f, d.rootPass)
}

func TestInstallMySQLRootError(t *testing.T) {
	x := newFix(t, false)
	x.f.On("mysql --version", sys.Result{Stdout: []byte("mysql  Ver 8.4.3")}, nil)
	root := errors.New("no temp password")
	_, err := newInstaller(x, &stubDistro{rootErr: root}).InstallMySQL(context.Background(), "8.4")
	if !errors.Is(err, root) {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallMySQLDryRun(t *testing.T) {
	x := newFix(t, true)
	d := &stubDistro{rootPass: "x"}
	if _, err := newInstaller(x, d).InstallMySQL(context.Background(), "8.4"); err != nil {
		t.Fatal(err)
	}
	if d.rootRan != 0 || len(x.f.Lines()) != 0 {
		t.Fatalf("rootRan=%d lines=%q", d.rootRan, x.f.Lines())
	}
	if names, _ := x.creds.List(); len(names) != 0 {
		t.Fatalf("saved %v", names)
	}
}

func TestInstallCtxCancelled(t *testing.T) {
	x := newFix(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newInstaller(x, &stubDistro{}).InstallMySQL(ctx, "8.4"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := newInstaller(x, &stubDistro{}).InstallMariaDB(ctx, "11.8"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(x.f.Lines()) != 0 {
		t.Fatalf("lines %q", x.f.Lines())
	}
}

// assertNoSecret fails if secret appears in any recorded Name, Args, Env or Line.
func assertNoSecret(t *testing.T, f *sys.Fake, secret string) {
	t.Helper()
	for _, c := range f.Calls() {
		all := append([]string{c.Name, c.Dir}, c.Args...)
		all = append(all, c.Env...)
		for _, s := range all {
			if strings.Contains(s, secret) {
				t.Errorf("secret in %+v", c)
			}
		}
	}
	for _, l := range f.Lines() {
		if strings.Contains(l, secret) {
			t.Errorf("secret in line %q", l)
		}
	}
}

func TestPasswordsNeverInArgvOrLines(t *testing.T) {
	x := newFix(t, false)
	p, err := x.server("mariadb").Provision(context.Background(), "my-site.example.com")
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecret(t, x.f, p.Pass)
	for _, l := range x.f.Lines() {
		if strings.Contains(l, "CREATE") || strings.Contains(l, "GRANT") {
			t.Errorf("SQL in line %q", l)
		}
	}
	if !strings.Contains(string(x.f.Stdins()[1]), p.Pass) {
		t.Fatal("password should travel over stdin")
	}
}

func TestProvisionNilCredsFailsBeforeAnyCommand(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mariadb")
	s.Creds = nil
	_, err := s.Provision(context.Background(), "shop")
	if err == nil || err.Error() != "provisioning needs a credentials store" {
		t.Fatalf("err = %v", err)
	}
	if l := x.f.Lines(); len(l) != 0 {
		t.Fatalf("commands ran: %q", l)
	}
}

func TestProvisionNilCredsDryRunOK(t *testing.T) {
	x := newFix(t, true)
	s := x.server("mariadb")
	s.Creds = nil
	if _, err := s.Provision(context.Background(), "shop"); err != nil {
		t.Fatal(err)
	}
}

func TestInstallMySQLNilCredsFailsBeforeAnyCommand(t *testing.T) {
	x := newFix(t, false)
	i := newInstaller(x, &stubDistro{})
	i.Creds = nil
	_, err := i.InstallMySQL(context.Background(), "8.4")
	if err == nil || !strings.Contains(err.Error(), "needs a credentials store") {
		t.Fatalf("err = %v", err)
	}
	if l := x.f.Lines(); len(l) != 0 {
		t.Fatalf("commands ran: %q", l)
	}
}

func TestProvisionCollisionKeepsExistingResources(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	server := x.server("mariadb")
	var statements []string
	server.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		raw, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		statements = append(statements, string(raw))
		if len(statements) == 2 {
			return sys.Result{Stderr: []byte("ERROR 1396 (HY000): existing account")}, &sys.ExitError{Cmd: cmd, Code: 1}
		}
		return sys.Result{}, nil
	})
	_, err := server.Provision(ctx, "test.example.com", SiteOptions{Name: "test_web_db", User: "occupied_user"})
	if err == nil {
		t.Fatal("reserved custom database name was accepted")
	}
	_, err = server.Provision(ctx, "test.example.com", SiteOptions{Name: "web_db", User: "occupied_user"})
	var field *SiteFieldFailure
	if !errors.As(err, &field) || field.Field != "db_user" || !errors.Is(err, ErrExists) {
		t.Fatalf("custom login collision was not returned as a field error: %v", err)
	}
	if len(statements) != 3 || statements[2] != "DROP DATABASE `web_db`" {
		t.Fatal("expected cleanup of only the newly created database")
	}
}

func TestProvisionRetriesGeneratedCollision(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	server := x.server("mysql")
	calls := 0
	server.Runner = sys.RunnerFunc(func(_ context.Context, _ sys.Cmd) (sys.Result, error) {
		calls++
		if calls == 1 {
			return sys.Result{Stderr: []byte("ERROR 1007 (HY000): existing database")}, errors.New("duplicate")
		}
		return sys.Result{}, nil
	})
	p, err := server.Provision(ctx, "test.example.com")
	if err != nil || p.Name != siteDBName("test.example.com", 1) || p.User != p.Name || calls != 4 {
		t.Fatalf("expected an unused generated pair, got %q and %q after %d calls: %v", p.Name, p.User, calls, err)
	}
}
