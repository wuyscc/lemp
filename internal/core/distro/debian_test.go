package distro

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type env struct {
	d    Distro
	f    *sys.Fake
	root string
	out  *bytes.Buffer
	err  *bytes.Buffer
}

func newEnv(t *testing.T, id, codename string) *env {
	t.Helper()
	f := sys.NewFake()
	out, errb := &bytes.Buffer{}, &bytes.Buffer{}
	u := ui.New(ui.Options{Out: out, Err: errb, DebugDir: "/nonexistent-meow-test", Runner: f})
	root := t.TempDir()
	d, err := New(Options{
		Info:   sys.OSInfo{ID: id, Codename: codename, Family: "debian", Arch: "x86_64"},
		Root:   root,
		Runner: f,
		UI:     u,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{d, f, root, out, errb}
}

func (e *env) read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.root, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (e *env) missing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(e.root, p)); !os.IsNotExist(err) {
		t.Fatalf("%s should not exist (err=%v)", p, err)
	}
}

func eqLines(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lines:\n got %q\nwant %q", got, want)
	}
}

const install = "apt-get -o DPkg::Lock::Timeout=300 install -y -qq "

func TestPkgInstall(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	if err := e.d.PkgInstall(context.Background(), "Installing x", "a", "b"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{install + "a b"})
	if !strings.Contains(e.out.String(), "Installing x") {
		t.Fatal(e.out.String())
	}
}

func TestPkgRefreshWarnsOnly(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	e.f.On("apt-get -o DPkg::Lock::Timeout=300 update -qq", sys.Result{}, errors.New("boom"))
	if err := e.d.PkgRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"apt-get -o DPkg::Lock::Timeout=300 update -qq"})
	if !strings.Contains(e.err.String()+e.out.String(), "apt-get update reported errors") {
		t.Fatalf("no warning: %q %q", e.out, e.err)
	}
}

func TestPkgExists(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	e.f.On("apt-cache policy none", sys.Result{Stdout: []byte("none:\n  Installed: (none)\n  Candidate: (none)\n")}, nil)
	e.f.On("apt-cache policy yes", sys.Result{Stdout: []byte("yes:\n  Candidate: 1.0\n")}, nil)
	e.f.On("apt-cache policy bad", sys.Result{}, errors.New("x"))
	ctx := context.Background()
	if e.d.PkgExists(ctx, "none") || !e.d.PkgExists(ctx, "yes") || e.d.PkgExists(ctx, "bad") || e.d.PkgExists(ctx, "empty") {
		t.Fatal("PkgExists")
	}
}

func TestPkgInstalled(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	q := `dpkg-query -W -f=${db:Status-Abbrev} ${Package}\n `
	e.f.On(q+"nginx", sys.Result{Stdout: []byte("ii  nginx\n")}, nil)
	e.f.On(q+"apache2", sys.Result{Stdout: []byte("hi  apache2\n")}, nil)
	e.f.On(q+"gone", sys.Result{Stdout: []byte("rc  gone\n")}, nil)
	e.f.On(q+"nope", sys.Result{}, errors.New("no packages"))
	ctx := context.Background()
	if !e.d.PkgInstalled(ctx, "nginx") || !e.d.PkgInstalled(ctx, "apache2") ||
		e.d.PkgInstalled(ctx, "gone") || e.d.PkgInstalled(ctx, "nope") {
		t.Fatal("PkgInstalled")
	}
}

func TestDebianInstalledPackages(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	query := `dpkg-query -W -f=${db:Status-Abbrev} ${Package}\n`
	output := sys.Result{Stdout: []byte("ii  nginx\nhi  apache2\nrc  gone\niU  unpacked\n")}
	e.f.On(query, output, nil)
	pkgs, err := e.d.InstalledPackages(t.Context())
	if err != nil || !reflect.DeepEqual(pkgs, []string{"nginx", "apache2"}) {
		t.Fatalf("installed packages: %v (%v)", pkgs, err)
	}
	failure := errors.New("unreadable dpkg database")
	e.f.On(query, output, failure)
	if pkgs, err := e.d.InstalledPackages(t.Context()); pkgs != nil || !errors.Is(err, failure) {
		t.Fatalf("failed query: %v (%v)", pkgs, err)
	}
	eqLines(t, e.f.Lines(), []string{query, query})
}

func TestBase(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	if err := e.d.Base(context.Background()); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		"apt-get -o DPkg::Lock::Timeout=300 update -qq",
		install + "curl ca-certificates gnupg openssl unzip tar gzip acl lsb-release",
	})
}

func TestNginxRepo(t *testing.T) {
	for _, tc := range []struct{ id, cn, track, list string }{
		{"debian", "bookworm", "", "deb [signed-by=/usr/share/keyrings/nginx-archive-keyring.gpg] https://nginx.org/packages/debian bookworm nginx\n"},
		{"ubuntu", "noble", "stable", "deb [signed-by=/usr/share/keyrings/nginx-archive-keyring.gpg] https://nginx.org/packages/ubuntu noble nginx\n"},
		{"debian", "bookworm", "mainline", "deb [signed-by=/usr/share/keyrings/nginx-archive-keyring.gpg] https://nginx.org/packages/mainline/debian bookworm nginx\n"},
		{"ubuntu", "noble", "mainline", "deb [signed-by=/usr/share/keyrings/nginx-archive-keyring.gpg] https://nginx.org/packages/mainline/ubuntu noble nginx\n"},
	} {
		e := newEnv(t, tc.id, tc.cn)
		if err := e.d.NginxRepo(context.Background(), tc.track); err != nil {
			t.Fatal(err)
		}
		l := e.f.Lines()
		if len(l) != 3 || !strings.HasPrefix(l[0], "curl -fsSL https://nginx.org/keys/nginx_signing.key -o ") ||
			l[1] != "gpg --dearmor" || l[2] != "apt-get -o DPkg::Lock::Timeout=300 update -qq" {
			t.Fatalf("lines %q", l)
		}
		tmp := strings.TrimPrefix(l[0], "curl -fsSL https://nginx.org/keys/nginx_signing.key -o ")
		if _, err := os.Stat(tmp); !os.IsNotExist(err) {
			t.Fatalf("temp key left: %s", tmp)
		}
		e.read(t, "usr/share/keyrings/nginx-archive-keyring.gpg")
		if got := e.read(t, "etc/apt/sources.list.d/nginx.list"); got != tc.list {
			t.Fatalf("list %q", got)
		}
		if got := e.read(t, "etc/apt/preferences.d/99nginx"); got != "Package: *\nPin: origin nginx.org\nPin: release o=nginx\nPin-Priority: 900\n" {
			t.Fatalf("pin %q", got)
		}
	}
}

// curlWriter makes the fake curl write known bytes into the -o file.
type curlWriter struct {
	*sys.Fake
	data string
}

func (c curlWriter) Run(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
	if cmd.Name == "curl" {
		for i, a := range cmd.Args {
			if a == "-o" {
				if err := os.WriteFile(cmd.Args[i+1], []byte(c.data), 0o600); err != nil {
					return sys.Result{}, err
				}
			}
		}
	}
	return c.Fake.Run(ctx, cmd)
}

func envWith(t *testing.T, r func(*sys.Fake) sys.Runner, id, cn string) (Distro, *sys.Fake, string) {
	t.Helper()
	f := sys.NewFake()
	rn := r(f)
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: rn})
	root := t.TempDir()
	d, err := New(Options{Info: sys.OSInfo{ID: id, Codename: cn, Family: "debian"}, Root: root, Runner: rn, UI: u})
	if err != nil {
		t.Fatal(err)
	}
	return d, f, root
}

func fileMode(t *testing.T, root, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(filepath.Join(root, p))
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestNginxRepoGPGInput(t *testing.T) {
	d, f, root := envWith(t, func(f *sys.Fake) sys.Runner { return curlWriter{f, "ARMORED-KEY"} }, "debian", "bookworm")
	f.On("gpg --dearmor", sys.Result{Stdout: []byte("BINKEY")}, nil)
	if err := d.NginxRepo(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	var stdin []byte
	for i, c := range f.Calls() {
		if c.String() == "gpg --dearmor" {
			stdin = f.Stdins()[i]
		}
	}
	if string(stdin) != "ARMORED-KEY" {
		t.Fatalf("gpg stdin %q", stdin)
	}
	kr := "usr/share/keyrings/nginx-archive-keyring.gpg"
	if b, _ := os.ReadFile(filepath.Join(root, kr)); string(b) != "BINKEY" {
		t.Fatalf("keyring %q", b)
	}
	for _, p := range []string{kr, "etc/apt/sources.list.d/nginx.list", "etc/apt/preferences.d/99nginx"} {
		if m := fileMode(t, root, p); m != 0o644 {
			t.Fatalf("%s mode %v", p, m)
		}
	}
}

func TestRepoKeyBytesAndModes(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, id, cn string
		run          func(Distro) error
		key, list    string
	}{
		{"sury", "debian", "bookworm", func(d Distro) error { return d.PHPRepo(ctx) }, "usr/share/keyrings/deb.sury.org-php.gpg", "etc/apt/sources.list.d/php.list"},
		{"mariadb", "debian", "bookworm", func(d Distro) error { return d.MariaDBRepo(ctx, "11.4") }, "etc/apt/keyrings/mariadb-keyring.pgp", "etc/apt/sources.list.d/mariadb.list"},
		{"mysql", "ubuntu", "noble", func(d Distro) error { return d.MySQLRepo(ctx, "8.4") }, "etc/apt/keyrings/mysql.asc", "etc/apt/sources.list.d/mysql.list"},
	} {
		name := tc.name
		d, _, root := envWith(t, func(f *sys.Fake) sys.Runner { return curlWriter{f, "KEY-" + name} }, tc.id, tc.cn)
		if err := tc.run(d); err != nil {
			t.Fatal(name, err)
		}
		if b, _ := os.ReadFile(filepath.Join(root, tc.key)); string(b) != "KEY-"+name {
			t.Fatalf("%s key %q", name, b)
		}
		for _, p := range []string{tc.key, tc.list} {
			if m := fileMode(t, root, p); m != 0o644 {
				t.Fatalf("%s mode %v", p, m)
			}
		}
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	f := sys.NewFake()
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: f, DryRun: true})
	root := t.TempDir()
	ctx := context.Background()
	for _, id := range []string{"debian", "ubuntu"} {
		d, err := New(Options{Info: sys.OSInfo{ID: id, Codename: "x", Family: "debian"}, Root: root, Runner: f, UI: u})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range []error{d.NginxRepo(ctx, ""), d.PHPRepo(ctx), d.MariaDBRepo(ctx, "11.4"), d.MySQLRepo(ctx, "8.4"), d.Base(ctx), d.CertbotInstall(ctx)} {
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	if l := f.Lines(); len(l) != 0 {
		t.Fatalf("commands ran in dry-run: %q", l)
	}
	if ents, _ := os.ReadDir(root); len(ents) != 0 {
		t.Fatalf("files written in dry-run: %v", ents)
	}
}

func TestCancelledContext(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.f.On("apt-get -o DPkg::Lock::Timeout=300 update -qq", sys.Result{}, context.Canceled)
	if err := e.d.PkgRefresh(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("PkgRefresh err=%v", err)
	}
	e.f.On("ufw status", sys.Result{}, context.Canceled)
	if err := e.d.FirewallOpen(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("FirewallOpen err=%v", err)
	}
}

func TestMySQLRootDebian(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	pw, err := e.d.MySQLRoot(context.Background())
	if pw != "" || err != nil {
		t.Fatal(pw, err)
	}
}

func TestNginxRepoCurlFails(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	f := e.f
	// match any curl by registering after discovering the temp name is unknowable: use failing runner
	fr := failCurl{f}
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: fr})
	d, _ := New(Options{Info: sys.OSInfo{ID: "debian", Codename: "bookworm", Family: "debian"}, Root: e.root, Runner: fr, UI: u})
	err := d.NginxRepo(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "Fetching the nginx.org signing key") {
		t.Fatalf("err=%v", err)
	}
	e.missing(t, "etc/apt/sources.list.d/nginx.list")
	e.missing(t, "etc/apt/preferences.d/99nginx")
	e.missing(t, "usr/share/keyrings/nginx-archive-keyring.gpg")
	// no stray temp files in the keyring dir
	if ents, _ := os.ReadDir(filepath.Join(e.root, "usr/share/keyrings")); len(ents) != 0 {
		t.Fatalf("stray files: %v", ents)
	}
}

type failCurl struct{ *sys.Fake }

func (f failCurl) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	res, err := f.Fake.Run(ctx, c)
	if c.Name == "curl" {
		return res, &sys.ExitError{Cmd: c, Code: 22}
	}
	return res, err
}

func TestPHPRepoUbuntu(t *testing.T) {
	e := newEnv(t, "ubuntu", "noble")
	if err := e.d.PHPRepo(context.Background()); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		install + "software-properties-common",
		"add-apt-repository -y ppa:ondrej/php",
		"apt-get -o DPkg::Lock::Timeout=300 update -qq",
	})
}

func TestPHPRepoDebian(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	if err := e.d.PHPRepo(context.Background()); err != nil {
		t.Fatal(err)
	}
	l := e.f.Lines()
	key := filepath.Join(e.root, "usr/share/keyrings/deb.sury.org-php.gpg")
	if len(l) != 2 || !strings.HasPrefix(l[0], "curl -fsSL https://packages.sury.org/php/apt.gpg -o ") || l[1] != "apt-get -o DPkg::Lock::Timeout=300 update -qq" {
		t.Fatalf("lines %q", l)
	}
	if _, err := os.Stat(key); err != nil {
		t.Fatal(err)
	}
	want := "deb [signed-by=/usr/share/keyrings/deb.sury.org-php.gpg] https://packages.sury.org/php/ bookworm main\n"
	if got := e.read(t, "etc/apt/sources.list.d/php.list"); got != want {
		t.Fatalf("list %q", got)
	}
}

func TestPHPInstall(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	e.f.On("apt-cache policy php8.3-opcache", sys.Result{Stdout: []byte("Candidate: 8.3.1\n")}, nil)
	if err := e.d.PHPInstall(context.Background(), "8.3"); err != nil {
		t.Fatal(err)
	}
	l := e.f.Lines()
	want := install + "php8.3-fpm php8.3-cli php8.3-common php8.3-mysql php8.3-mbstring php8.3-xml php8.3-gd php8.3-intl php8.3-bcmath php8.3-opcache php8.3-zip php8.3-soap php8.3-curl"
	if len(l) != 2 || l[0] != "apt-cache policy php8.3-opcache" || l[1] != want {
		t.Fatalf("lines %q", l)
	}
	e = newEnv(t, "debian", "bookworm")
	if err := e.d.PHPInstall(context.Background(), "8.5"); err != nil {
		t.Fatal(err)
	}
	l = e.f.Lines()
	if strings.Contains(l[1], "opcache") || !strings.HasSuffix(l[1], "php8.5-soap php8.5-curl") {
		t.Fatalf("lines %q", l)
	}
}

func TestPaths(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	d := e.d
	for got, want := range map[string]string{
		d.PHPFPMService("8.3"):  "php8.3-fpm",
		d.PHPFPMBin("8.3"):      "/usr/sbin/php-fpm8.3",
		d.PHPPoolFile("8.3"):    "/etc/php/8.3/fpm/pool.d/www.conf",
		d.PHPIniDir("8.3"):      "/etc/php/8.3/fpm/conf.d",
		d.PHPSock("8.3"):        "/run/php/php8.3-fpm.sock",
		d.PHPCLI("8.3"):         "php8.3",
		d.MySQLService():        "mysql",
		d.DBConfFile("mariadb"): "/etc/mysql/mariadb.conf.d/99-lemp.cnf",
		d.DBConfFile("mysql"):   "/etc/mysql/mysql.conf.d/zz-lemp.cnf",
		d.CertbotTimer():        "certbot.timer",
	} {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	if d.Info().ID != "debian" {
		t.Fatal("Info")
	}
}

func TestPHPPostAndNoops(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	ctx := context.Background()
	for _, err := range []error{
		e.d.PHPPost(ctx, "8.3"), e.d.NginxFixLabels(ctx), e.d.SELinux(ctx, "/var/www"),
		e.d.SELinuxPath(ctx, "/x", ""), e.d.SELinuxProxy(ctx), e.d.DBConfInclude(ctx, "/x"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(e.f.Lines()) != 0 {
		t.Fatal(e.f.Lines())
	}
}

func TestMariaDB(t *testing.T) {
	e := newEnv(t, "ubuntu", "noble")
	ctx := context.Background()
	if err := e.d.MariaDBRepo(ctx, "11.4"); err != nil {
		t.Fatal(err)
	}
	l := e.f.Lines()
	if len(l) != 2 || !strings.HasPrefix(l[0], "curl -fsSL https://mariadb.org/mariadb_release_signing_key.pgp -o ") || l[1] != "apt-get -o DPkg::Lock::Timeout=300 update -qq" {
		t.Fatalf("lines %q", l)
	}
	want := "deb [signed-by=/etc/apt/keyrings/mariadb-keyring.pgp] https://mirror.mariadb.org/repo/11.4/ubuntu noble main\n"
	if got := e.read(t, "etc/apt/sources.list.d/mariadb.list"); got != want {
		t.Fatalf("list %q", got)
	}
	e.read(t, "etc/apt/keyrings/mariadb-keyring.pgp")
	if err := e.d.MariaDBInstall(ctx); err != nil {
		t.Fatal(err)
	}
	if last := e.f.Lines()[2]; last != install+"mariadb-server mariadb-client" {
		t.Fatal(last)
	}
}

func TestMySQL(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	ctx := context.Background()
	if err := e.d.MySQLRepo(ctx, "8.4"); err != nil {
		t.Fatal(err)
	}
	l := e.f.Lines()
	if len(l) != 2 || !strings.HasPrefix(l[0], "curl -fsSL https://repo.mysql.com/RPM-GPG-KEY-mysql-2025 -o ") {
		t.Fatalf("lines %q", l)
	}
	want := "deb [signed-by=/etc/apt/keyrings/mysql.asc] https://repo.mysql.com/apt/debian bookworm mysql-8.4-lts mysql-tools\n"
	if got := e.read(t, "etc/apt/sources.list.d/mysql.list"); got != want {
		t.Fatalf("list %q", got)
	}
	if err := e.d.MySQLInstall(ctx); err != nil {
		t.Fatal(err)
	}
	if last := e.f.Lines()[2]; last != install+"mysql-server mysql-client" {
		t.Fatal(last)
	}
}

func TestDBRepoCurlFails(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	fr := failCurl{e.f}
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: fr})
	d, _ := New(Options{Info: sys.OSInfo{ID: "debian", Codename: "bookworm", Family: "debian"}, Root: e.root, Runner: fr, UI: u})
	if err := d.MariaDBRepo(context.Background(), "11.4"); err == nil || !strings.Contains(err.Error(), "MariaDB signing key") {
		t.Fatal(err)
	}
	if err := d.MySQLRepo(context.Background(), "8.4"); err == nil {
		t.Fatal("want error")
	}
	if err := d.PHPRepo(context.Background()); err == nil {
		t.Fatal("want error")
	}
	for _, p := range []string{"mariadb", "mysql", "php"} {
		e.missing(t, "etc/apt/sources.list.d/"+p+".list")
	}
}

func TestFirewall(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	ctx := context.Background()
	e.f.On("ufw status", sys.Result{Stdout: []byte("Status: inactive\n")}, nil)
	if err := e.d.FirewallOpen(ctx); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"ufw status"})

	e = newEnv(t, "debian", "bookworm")
	e.f.On("ufw status", sys.Result{Stdout: []byte("Status: active\n")}, nil)
	if err := e.d.FirewallOpen(ctx); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"ufw status", "ufw allow 80,443/tcp"})

	e = newEnv(t, "debian", "bookworm")
	e.f.On("ufw status", sys.Result{}, errors.New("not found"))
	if err := e.d.FirewallOpen(ctx); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"ufw status"})
}

func TestDebianFirewallStatus(t *testing.T) {
	ctx := context.Background()

	e := newEnv(t, "debian", "bookworm")
	e.f.On("ufw status", sys.Result{Stdout: []byte("Status: active\nTo Action From\n")}, nil)
	active, detail, err := e.d.FirewallStatus(ctx)
	if err != nil || !active || detail != "ufw firewall is active" {
		t.Fatalf("active: (%v, %q, %v)", active, detail, err)
	}

	e = newEnv(t, "debian", "bookworm")
	e.f.On("ufw status", sys.Result{Stdout: []byte("Status: inactive\n")}, nil)
	active, detail, err = e.d.FirewallStatus(ctx)
	if err != nil || active || detail != "ufw firewall is not active" {
		t.Fatalf("inactive: (%v, %q, %v)", active, detail, err)
	}

	e = newEnv(t, "debian", "bookworm")
	e.f.On("ufw status", sys.Result{}, errors.New("not found"))
	active, detail, err = e.d.FirewallStatus(ctx)
	if err != nil || active || detail != "ufw firewall is not active" {
		t.Fatalf("missing: (%v, %q, %v)", active, detail, err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	e = newEnv(t, "debian", "bookworm")
	if _, _, err := e.d.FirewallStatus(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: err=%v, want context.Canceled", err)
	}
}

func TestFirewallHardenAndFail2banConfig(t *testing.T) {
	ctx := context.Background()
	q := `dpkg-query -W -f=${db:Status-Abbrev} ${Package}\n ufw`

	// ufw missing -> installs ufw then configures rules for custom SSH port
	e := newEnv(t, "debian", "bookworm")
	e.f.On(q, sys.Result{}, errors.New("not installed"))
	if err := e.d.FirewallHarden(ctx, 2222); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		q,
		install + "ufw",
		"ufw default deny incoming",
		"ufw default allow outgoing",
		"ufw allow 2222/tcp",
		"ufw allow 80,443/tcp",
		"ufw --force enable",
	})

	// ufw already installed -> skips PkgInstall
	e = newEnv(t, "debian", "bookworm")
	e.f.On(q, sys.Result{Stdout: []byte("ii  ufw\n")}, nil)
	if err := e.d.FirewallHarden(ctx, 22); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		q,
		"ufw default deny incoming",
		"ufw default allow outgoing",
		"ufw allow 22/tcp",
		"ufw allow 80,443/tcp",
		"ufw --force enable",
	})

	ban, backend := e.d.Fail2banConfig()
	if ban != "ufw" || backend != "systemd" {
		t.Fatalf("Fail2banConfig = (%q, %q), want (ufw, systemd)", ban, backend)
	}
}

func TestCertbot(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	if err := e.d.CertbotInstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{install + "certbot python3-certbot-nginx"})
}

func TestProbeURLs(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	d := e.d
	if got := d.RepoProbeURL("mariadb", "11.4"); got != "https://mirror.mariadb.org/repo/11.4/debian/dists/bookworm/InRelease" {
		t.Fatal(got)
	}
	if got := d.RepoProbeURL("mysql", "8.4"); got != "https://repo.mysql.com/apt/debian/dists/bookworm/mysql-8.4-lts/binary-amd64/Packages.gz" {
		t.Fatal(got)
	}
	if got := d.RepoProbeURL("php", "8.3"); got != "" {
		t.Fatal(got)
	}
	if got := d.RepoProbeURL("other", "1"); got != "" {
		t.Fatal(got)
	}
	if got := d.PHPIndexURL(); got != "https://packages.sury.org/php/dists/bookworm/main/binary-amd64/Packages.gz" {
		t.Fatal(got)
	}
	u := newEnv(t, "ubuntu", "noble")
	u.d = withArch(t, u, "aarch64")
	if got := u.d.PHPIndexURL(); got != "https://ppa.launchpadcontent.net/ondrej/php/ubuntu/dists/noble/main/binary-arm64/Packages.gz" {
		t.Fatal(got)
	}
	if got := u.d.RepoProbeURL("mysql", "8.4"); got != "https://repo.mysql.com/apt/ubuntu/dists/noble/mysql-8.4-lts/binary-arm64/Packages.gz" {
		t.Fatal(got)
	}
}

func withArch(t *testing.T, e *env, arch string) Distro {
	t.Helper()
	d, err := New(Options{Info: sys.OSInfo{ID: "ubuntu", Codename: "noble", Family: "debian", Arch: arch}, Root: e.root, Runner: e.f})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPkgRemove(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	if err := e.d.PkgRemove(context.Background(), "Removing x", "a", "b"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"apt-get -o DPkg::Lock::Timeout=300 remove -y -qq a b"})
	if !strings.Contains(e.out.String(), "Removing x") {
		t.Fatal(e.out.String())
	}
}

func TestDebianPHPExtPkg(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	ctx := context.Background()

	// Invalid extension names rejected before running commands
	for _, bad := range []string{"", "../redis", "Redis", "-redis", "a b", "x;y"} {
		if _, err := e.d.PHPExtPkg(ctx, "8.3", bad); err == nil {
			t.Errorf("PHPExtPkg(%q): expected error", bad)
		}
	}
	if len(e.f.Lines()) != 0 {
		t.Fatalf("unexpected commands for invalid ext: %v", e.f.Lines())
	}

	// Missing package returns error
	e.f.On("apt-cache policy php8.3-nope", sys.Result{Stdout: []byte("nope:\n  Candidate: (none)\n")}, nil)
	if _, err := e.d.PHPExtPkg(ctx, "8.3", "nope"); err == nil {
		t.Fatal("expected error for missing package")
	}

	// Existing package returns php<ver>-<ext>
	e.f.On("apt-cache policy php8.3-redis", sys.Result{Stdout: []byte("php8.3-redis:\n  Candidate: 6.0\n")}, nil)
	pkg, err := e.d.PHPExtPkg(ctx, "8.3", "redis")
	if err != nil || pkg != "php8.3-redis" {
		t.Fatalf("got (%q, %v), want (php8.3-redis, nil)", pkg, err)
	}
}

// Every apt-get call waits for a dpkg lock held by another apt, dpkg or
// unattended-upgrades run instead of failing at once.
func TestAptGetWaitsForTheDpkgLock(t *testing.T) {
	e := newEnv(t, "debian", "trixie")
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"install": func() error { return e.d.PkgInstall(ctx, "x", "a") },
		"remove":  func() error { return e.d.PkgRemove(ctx, "x", "a") },
		"upgrade": func() error { return e.d.PkgUpgrade(ctx) },
		"refresh": func() error { return e.d.PkgRefresh(ctx) },
	} {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	seen := 0
	for _, c := range e.f.Calls() {
		argv := append([]string{c.Name}, c.Args...)
		for i, a := range argv {
			if a != "apt-get" {
				continue
			}
			seen++
			if len(argv) < i+3 || argv[i+1] != "-o" || argv[i+2] != AptLockTimeout {
				t.Errorf("apt-get call without the dpkg lock wait: %q", argv)
			}
		}
	}
	if seen != 5 {
		t.Fatalf("saw %d apt-get calls, want 5: %q", seen, e.f.Lines())
	}
}
