package distro

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func newEL(t *testing.T, id string, major int) *env {
	return newELRand(t, id, major, nil, false)
}

func newELRand(t *testing.T, id string, major int, rnd io.Reader, dry bool) *env {
	t.Helper()
	f := sys.NewFake()
	out, errb := &bytes.Buffer{}, &bytes.Buffer{}
	u := ui.New(ui.Options{Out: out, Err: errb, DebugDir: "/nonexistent-meow-test", Runner: f, DryRun: dry})
	root := t.TempDir()
	d, err := New(Options{
		Info:   sys.OSInfo{ID: id, Major: major, Family: "rhel", Arch: "x86_64"},
		Root:   root,
		Runner: f,
		UI:     u,
		Rand:   rnd,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{d, f, root, out, errb}
}

func (e *env) mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(e.root, p), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *env) write(t *testing.T, p, s string) {
	t.Helper()
	e.mkdir(t, filepath.Dir(p))
	if err := os.WriteFile(filepath.Join(e.root, p), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

var bg = context.Background()

func TestNewRhel(t *testing.T) {
	d, err := New(Options{Info: sys.OSInfo{Family: "rhel", Major: 9}})
	if err != nil || d == nil {
		t.Fatalf("%v", err)
	}
	if _, ok := d.(*rhel); !ok {
		t.Fatalf("%T", d)
	}
	if _, err := New(Options{Info: sys.OSInfo{Family: "bsd"}}); err == nil {
		t.Fatal("want error")
	}
}

func TestELPackages(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.PkgInstall(bg, "Installing x", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := e.d.PkgRefresh(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"dnf -q install -y a b", "dnf -q makecache"})
	if !strings.Contains(e.out.String(), "Refreshing package metadata") {
		t.Fatal(e.out.String())
	}
}

func TestELPkgQueries(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("rpm -qa mariadb-server", sys.Result{Stdout: []byte("MariaDB-server-11.4\n")}, nil)
	e.f.On("dnf -q info nope", sys.Result{}, errors.New("no match"))
	if !e.d.PkgInstalled(bg, "mariadb-server") || e.d.PkgInstalled(bg, "nginx") {
		t.Fatal("PkgInstalled")
	}
	if !e.d.PkgExists(bg, "nginx") || e.d.PkgExists(bg, "nope") {
		t.Fatal("PkgExists")
	}
	e.f.On("rpm -qa bad", sys.Result{Stdout: []byte("x\n")}, errors.New("x"))
	if e.d.PkgInstalled(bg, "bad") {
		t.Fatal("error must be false")
	}
}

func TestELInstalledPackages(t *testing.T) {
	e := newEL(t, "rocky", 9)
	query := `rpm -qa --qf %{NAME}\n`
	output := sys.Result{Stdout: []byte("MariaDB-server\nnginx\n")}
	e.f.On(query, output, nil)
	pkgs, err := e.d.InstalledPackages(t.Context())
	if err != nil || !reflect.DeepEqual(pkgs, []string{"MariaDB-server", "nginx"}) {
		t.Fatalf("installed packages: %v (%v)", pkgs, err)
	}
	failure := errors.New("unreadable rpm database")
	e.f.On(query, output, failure)
	if pkgs, err := e.d.InstalledPackages(t.Context()); pkgs != nil || !errors.Is(err, failure) {
		t.Fatalf("failed query: %v (%v)", pkgs, err)
	}
	eqLines(t, e.f.Lines(), []string{query, query})
}

func TestELBase(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.Base(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"dnf -q install -y dnf-plugins-core openssl ca-certificates tar gzip unzip zip acl"})
}

func TestELNginxRepo(t *testing.T) {
	for _, tc := range []struct{ track, want string }{
		{"", "[nginx-stable]\nname=nginx stable repo\nbaseurl=https://nginx.org/packages/centos/$releasever/$basearch/\ngpgcheck=1\nenabled=1\ngpgkey=https://nginx.org/keys/nginx_signing.key\nmodule_hotfixes=true\n"},
		{"stable", "[nginx-stable]\nname=nginx stable repo\nbaseurl=https://nginx.org/packages/centos/$releasever/$basearch/\ngpgcheck=1\nenabled=1\ngpgkey=https://nginx.org/keys/nginx_signing.key\nmodule_hotfixes=true\n"},
		{"mainline", "[nginx-mainline]\nname=nginx mainline repo\nbaseurl=https://nginx.org/packages/mainline/centos/$releasever/$basearch/\ngpgcheck=1\nenabled=1\ngpgkey=https://nginx.org/keys/nginx_signing.key\nmodule_hotfixes=true\n"},
	} {
		e := newEL(t, "rocky", 9)
		if err := e.d.NginxRepo(bg, tc.track); err != nil {
			t.Fatal(err)
		}
		if got := e.read(t, "/etc/yum.repos.d/nginx.repo"); got != tc.want {
			t.Fatalf("track=%q got %q", tc.track, got)
		}
		if len(e.f.Lines()) != 0 {
			t.Fatal(e.f.Lines())
		}
	}
}

func TestELPHPRepoRocky9(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("rpm -q epel-release", sys.Result{}, errors.New("not installed"))
	e.f.On("rpm -q remi-release", sys.Result{}, errors.New("not installed"))
	if err := e.d.PHPRepo(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		"rpm -q epel-release",
		"dnf -q install -y epel-release",
		"dnf config-manager --set-enabled epel",
		"rpm -q remi-release",
		"dnf -q install -y https://rpms.remirepo.net/enterprise/remi-release-9.rpm",
		"dnf config-manager --set-enabled crb",
	})
}

func TestELPHPRepoPresentAndEL8AndRHEL(t *testing.T) {
	e := newEL(t, "almalinux", 8)
	e.f.On("dnf config-manager --set-enabled epel", sys.Result{}, errors.New("ignored"))
	if err := e.d.PHPRepo(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		"rpm -q epel-release",
		"dnf config-manager --set-enabled epel",
		"rpm -q remi-release",
		"dnf config-manager --set-enabled powertools",
	})
	r := newEL(t, "rhel", 9)
	if err := r.d.PHPRepo(bg); err != nil {
		t.Fatal(err)
	}
	got := r.f.Lines()
	if got[len(got)-1] != "subscription-manager repos --enable codeready-builder-for-rhel-9-x86_64-rpms" {
		t.Fatal(got)
	}
}

func TestELPHPInstall(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("dnf -q info php83-php-opcache", sys.Result{}, errors.New("none"))
	if err := e.d.PHPInstall(bg, "8.3"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		"dnf -q info php83-php-opcache",
		"dnf -q install -y php83-php-fpm php83-php-cli php83-php-common php83-php-mysqlnd php83-php-mbstring php83-php-xml php83-php-gd php83-php-intl php83-php-bcmath php83-php-pecl-zip php83-php-soap",
	})
	e2 := newEL(t, "rocky", 9)
	if err := e2.d.PHPInstall(bg, "8.4"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e2.f.Lines()[1], "php84-php-opcache php84-php-pecl-zip") {
		t.Fatal(e2.f.Lines())
	}
}

func TestELPHPPaths(t *testing.T) {
	d := newEL(t, "rocky", 9).d
	for got, want := range map[string]string{
		d.PHPFPMService("8.3"):  "php83-php-fpm",
		d.PHPFPMBin("8.3"):      "/opt/remi/php83/root/usr/sbin/php-fpm",
		d.PHPPoolFile("8.3"):    "/etc/opt/remi/php83/php-fpm.d/www.conf",
		d.PHPIniDir("8.3"):      "/etc/opt/remi/php83/php.d",
		d.PHPSock("8.3"):        "/var/opt/remi/php83/run/php-fpm/www.sock",
		d.PHPCLI("8.3"):         "/opt/remi/php83/root/usr/bin/php",
		d.MySQLService():        "mysqld",
		d.DBConfFile("mysql"):   "/etc/my.cnf.d/zz-lemp.cnf",
		d.DBConfFile("mariadb"): "/etc/my.cnf.d/zz-lemp.cnf",
		d.CertbotTimer():        "certbot-renew.timer",
		d.PHPIndexURL():         "",
	} {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestELPHPPost(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.mkdir(t, "/var/opt/remi/php83/lib/php/session")
	e.mkdir(t, "/var/opt/remi/php83/lib/php/opcache")
	if err := e.d.PHPPost(bg, "8.3"); err != nil {
		t.Fatal(err)
	}
	b := "/var/opt/remi/php83/lib/php/"
	eqLines(t, e.f.Lines(), []string{
		"chown -R root:nginx " + b + "session", "chmod 770 " + b + "session",
		"chown -R root:nginx " + b + "opcache", "chmod 770 " + b + "opcache",
	})
	e2 := newEL(t, "rocky", 9)
	if err := e2.d.PHPPost(bg, "8.3"); err != nil || len(e2.f.Lines()) != 0 {
		t.Fatal(err, e2.f.Lines())
	}
}

func TestELSELinuxDisabled(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("getenforce", sys.Result{Stdout: []byte("Disabled\n")}, nil)
	if err := e.d.SELinux(bg, "/var/www"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.out.String(), "SELinux is disabled; nothing to configure") {
		t.Fatal(e.out.String())
	}
	for _, l := range e.f.Lines() {
		if strings.Contains(l, "install") || strings.Contains(l, "setsebool") || strings.Contains(l, "semanage") {
			t.Fatalf("unexpected %q", l)
		}
	}
}

func TestELSELinuxMissing(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("sh -c command -v getenforce", sys.Result{}, errors.New("missing"))
	if err := e.d.SELinux(bg, "/var/www"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"sh -c command -v getenforce"})
}

func TestELSELinuxEnforcing(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("getenforce", sys.Result{Stdout: []byte("Enforcing\n")}, nil)
	if err := e.d.SELinux(bg, "/srv/www"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.out.String(), "SELinux is Enforcing: configuring for nginx/PHP/DB") {
		t.Fatal(e.out.String())
	}
	t1 := "httpd_sys_rw_content_t"
	eqLines(t, e.f.Lines(), []string{
		"sh -c command -v getenforce",
		"getenforce",
		"dnf -q install -y policycoreutils-python-utils",
		"setsebool -P httpd_can_network_connect_db 1",
		"sh -c command -v semanage",
		"getenforce",
		"sh -c " + selinuxScript + " sh " + t1 + " /srv/www",
	})
	if !strings.Contains(e.out.String(), "Labeling /srv/www for nginx/PHP") {
		t.Fatal(e.out.String())
	}
}

func TestELSELinuxPathTypeAndDisabled(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.SELinuxPath(bg, "/d", "httpd_log_t"); err != nil {
		t.Fatal(err)
	}
	if l := e.f.Lines(); l[len(l)-1] != "sh -c "+selinuxScript+" sh httpd_log_t /d" {
		t.Fatal(l)
	}
	e2 := newEL(t, "rocky", 9)
	e2.f.On("getenforce", sys.Result{Stdout: []byte("Disabled\n")}, nil)
	if err := e2.d.SELinuxPath(bg, "/d", ""); err != nil {
		t.Fatal(err)
	}
	for _, l := range e2.f.Lines() {
		if strings.HasPrefix(l, "sh -c semanage") {
			t.Fatal(l)
		}
	}
}

func TestELSELinuxProxy(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.SELinuxProxy(bg); err != nil {
		t.Fatal(err)
	}
	if l := e.f.Lines(); l[len(l)-1] != "setsebool -P httpd_can_network_connect 1" {
		t.Fatal(l)
	}
	d := newEL(t, "rocky", 9)
	d.f.On("getenforce", sys.Result{Stdout: []byte("Disabled\n")}, nil)
	if err := d.d.SELinuxProxy(bg); err != nil {
		t.Fatal(err)
	}
	for _, l := range d.f.Lines() {
		if strings.HasPrefix(l, "setsebool") {
			t.Fatal(l)
		}
	}
	m := newEL(t, "rocky", 9)
	m.f.On("sh -c command -v setsebool", sys.Result{}, errors.New("missing"))
	if err := m.d.SELinuxProxy(bg); err != nil {
		t.Fatal(err)
	}
	for _, l := range m.f.Lines() {
		if strings.HasPrefix(l, "setsebool") {
			t.Fatal(l)
		}
	}
}

func TestELNginxFixLabels(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.NginxFixLabels(bg); err != nil || len(e.f.Lines()) != 0 {
		t.Fatal(err, e.f.Lines())
	}
	e.write(t, "/run/nginx.pid", "1\n")
	if err := e.d.NginxFixLabels(bg); err != nil {
		t.Fatal(err)
	}
	if l := e.f.Lines(); l[len(l)-1] != "restorecon -F /run/nginx.pid" {
		t.Fatal(l)
	}
	e.f.On("restorecon -F /run/nginx.pid", sys.Result{}, errors.New("x"))
	if err := e.d.NginxFixLabels(bg); err != nil {
		t.Fatalf("failure must be ignored: %v", err)
	}
}

func TestELFirewall(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("systemctl is-active --quiet firewalld", sys.Result{}, errors.New("inactive"))
	if err := e.d.FirewallOpen(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"systemctl is-active --quiet firewalld"})
	a := newEL(t, "rocky", 9)
	if err := a.d.FirewallOpen(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, a.f.Lines(), []string{
		"systemctl is-active --quiet firewalld",
		"firewall-cmd --permanent --add-service=http --add-service=https",
		"firewall-cmd --reload",
	})
}

func TestELFirewallStatus(t *testing.T) {
	e := newEL(t, "rocky", 9)
	active, detail, err := e.d.FirewallStatus(bg)
	if err != nil || !active || detail != "firewalld is active" {
		t.Fatalf("active: (%v, %q, %v)", active, detail, err)
	}

	e = newEL(t, "rocky", 9)
	e.f.On("systemctl is-active --quiet firewalld", sys.Result{}, errors.New("inactive"))
	active, detail, err = e.d.FirewallStatus(bg)
	if err != nil || active || detail != "firewalld is not active" {
		t.Fatalf("inactive: (%v, %q, %v)", active, detail, err)
	}

	cctx, cancel := context.WithCancel(bg)
	cancel()
	e = newEL(t, "rocky", 9)
	if _, _, err := e.d.FirewallStatus(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: err=%v, want context.Canceled", err)
	}
}

func TestELFirewallHardenAndFail2banConfig(t *testing.T) {
	// firewalld missing, custom SSH port
	e := newEL(t, "rocky", 9)
	e.f.On("rpm -qa firewalld", sys.Result{}, errors.New("not installed"))
	e.f.On("systemctl is-active --quiet firewalld", sys.Result{}, errors.New("inactive"))
	if err := e.d.FirewallHarden(bg, 2222); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{
		"rpm -qa firewalld",
		"dnf -q install -y firewalld",
		"systemctl is-active --quiet firewalld",
		"firewall-offline-cmd --add-service=ssh",
		"firewall-offline-cmd --add-service=http",
		"firewall-offline-cmd --add-service=https",
		"firewall-offline-cmd --add-port=2222/tcp",
		"systemctl enable --now firewalld",
	})

	// firewalld installed, default SSH port 22
	a := newEL(t, "rocky", 9)
	a.f.On("rpm -qa firewalld", sys.Result{Stdout: []byte("firewalld-1.3.4-1.el9.noarch\n")}, nil)
	if err := a.d.FirewallHarden(bg, 22); err != nil {
		t.Fatal(err)
	}
	eqLines(t, a.f.Lines(), []string{
		"rpm -qa firewalld",
		"systemctl is-active --quiet firewalld",
		"firewall-cmd --permanent --add-service=ssh --add-service=http --add-service=https",
		"firewall-cmd --reload",
	})

	ban, backend := a.d.Fail2banConfig()
	if ban != "firewallcmd-rich-rules" || backend != "systemd" {
		t.Fatalf("Fail2banConfig = (%q, %q), want (firewallcmd-rich-rules, systemd)", ban, backend)
	}
}

func TestELDBRepos(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.MariaDBRepo(bg, "11.4"); err != nil {
		t.Fatal(err)
	}
	want := "[mariadb]\nname=MariaDB 11.4\nbaseurl=https://rpm.mariadb.org/11.4/rhel/$releasever/$basearch\ngpgkey=https://rpm.mariadb.org/RPM-GPG-KEY-MariaDB\ngpgcheck=1\nmodule_hotfixes=1\n"
	if got := e.read(t, "/etc/yum.repos.d/mariadb.repo"); got != want {
		t.Fatalf("got %q", got)
	}
	if err := e.d.MySQLRepo(bg, "8.4"); err != nil {
		t.Fatal(err)
	}
	want = "[mysql-8.4-community]\nname=MySQL 8.4 LTS\nbaseurl=https://repo.mysql.com/yum/mysql-8.4-community/el/$releasever/$basearch/\ngpgkey=https://repo.mysql.com/RPM-GPG-KEY-mysql-2025\ngpgcheck=1\nmodule_hotfixes=1\n"
	if got := e.read(t, "/etc/yum.repos.d/mysql.repo"); got != want {
		t.Fatalf("got %q", got)
	}
	if len(e.f.Lines()) != 0 {
		t.Fatalf("EL9 must not touch dnf modules: %v", e.f.Lines())
	}
	if err := e.d.MariaDBInstall(bg); err != nil {
		t.Fatal(err)
	}
	if err := e.d.MySQLInstall(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"dnf -q install -y MariaDB-server MariaDB-client", "dnf -q install -y mysql-community-server"})
}

func TestELModulesDisabledOnEL8(t *testing.T) {
	e := newEL(t, "rocky", 8)
	e.f.On("dnf -qy module disable mariadb mysql", sys.Result{}, errors.New("ignored"))
	if err := e.d.MariaDBRepo(bg, "11.4"); err != nil {
		t.Fatal(err)
	}
	if err := e.d.MySQLRepo(bg, "8.4"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"dnf -qy module disable mariadb mysql", "dnf -qy module disable mariadb mysql"})
}

func TestELDBConfInclude(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.write(t, "/etc/my.cnf", "[mysqld]\nx=1\n")
	for i := 0; i < 2; i++ {
		if err := e.d.DBConfInclude(bg, "/etc/my.cnf.d/zz-lemp.cnf"); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := e.read(t, "/etc/my.cnf"), "[mysqld]\nx=1\n\n!includedir /etc/my.cnf.d\n"; got != want {
		t.Fatalf("got %q", got)
	}
	e2 := newEL(t, "rocky", 9)
	e2.write(t, "/etc/my.cnf", "  !includedir /etc/my.cnf.d\n")
	if err := e2.d.DBConfInclude(bg, ""); err != nil {
		t.Fatal(err)
	}
	if e2.read(t, "/etc/my.cnf") != "  !includedir /etc/my.cnf.d\n" {
		t.Fatal("changed")
	}
	e3 := newEL(t, "rocky", 9) // no /etc/my.cnf yet
	if err := e3.d.DBConfInclude(bg, ""); err != nil {
		t.Fatal(err)
	}
	if e3.read(t, "/etc/my.cnf") != "\n!includedir /etc/my.cnf.d\n" {
		t.Fatal(e3.read(t, "/etc/my.cnf"))
	}
}

func TestELCertbot(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.f.On("rpm -q epel-release", sys.Result{}, errors.New("no"))
	if err := e.d.CertbotInstall(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"rpm -q epel-release", "dnf -q install -y epel-release", "dnf -q install -y certbot python3-certbot-nginx"})
	h := newEL(t, "rocky", 9)
	if err := h.d.CertbotInstall(bg); err != nil {
		t.Fatal(err)
	}
	eqLines(t, h.f.Lines(), []string{"rpm -q epel-release", "dnf -q install -y certbot python3-certbot-nginx"})
}

func TestELRepoProbeURL(t *testing.T) {
	e := newEL(t, "rocky", 9)
	d := e.d
	for got, want := range map[string]string{
		d.RepoProbeURL("mariadb", "11.4"): "https://rpm.mariadb.org/11.4/rhel/9/x86_64/repodata/repomd.xml",
		d.RepoProbeURL("mysql", "8.4"):    "https://repo.mysql.com/yum/mysql-8.4-community/el/9/x86_64/repodata/repomd.xml",
		d.RepoProbeURL("php", "8.3"):      "https://rpms.remirepo.net/enterprise/9/php83/x86_64/repodata/repomd.xml",
		d.RepoProbeURL("nope", "1"):       "",
	} {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	a, _ := New(Options{Info: sys.OSInfo{Family: "rhel", Major: 8, Arch: "arm64"}})
	if got := a.RepoProbeURL("php", "8.4"); got != "https://rpms.remirepo.net/enterprise/8/php84/aarch64/repodata/repomd.xml" {
		t.Fatal(got)
	}
}

// --- MySQLRoot ---

const tmpPW = "Ab1;x*Y#zQ"

func mysqlLog(pws ...string) string {
	s := "2026-01-01T00:00:00Z 0 [System] starting\n"
	for _, p := range pws {
		s += "2026-01-01T00:00:01.000000Z 6 [Note] [MY-010454] [Server] A temporary password is generated for root@localhost: " + p + "\n"
	}
	return s + "2026-01-01T00:00:02Z 0 [System] ready\n"
}

// repeating reader so the random draw is deterministic: byte i -> alphabet[i]
type seqReader struct{ n byte }

func (r *seqReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.n
		r.n++
		if r.n >= 248 {
			r.n = 0
		}
	}
	return len(p), nil
}

func TestELMySQLRoot(t *testing.T) {
	e := newELRand(t, "rocky", 9, &seqReader{}, false)
	e.write(t, "/var/log/mysqld.log", mysqlLog("old-one", tmpPW))
	var defaults, stdin string
	got, err := e.d.MySQLRoot(bg)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ABCDEFGHIJKLMNOPQRSTUVWXaZ1!"; got != want {
		t.Fatalf("password %q want %q", got, want)
	}
	if len(got) != 28 {
		t.Fatal(len(got))
	}
	calls := e.f.Calls()
	if len(calls) != 1 || calls[0].Name != "mysql" {
		t.Fatal(e.f.Lines())
	}
	a := calls[0].Args
	if len(a) != 2 || a[1] != "--connect-expired-password" || !strings.HasPrefix(a[0], "--defaults-extra-file=") {
		t.Fatal(a)
	}
	defaults = strings.TrimPrefix(a[0], "--defaults-extra-file=")
	if _, err := os.Stat(defaults); !os.IsNotExist(err) {
		t.Fatalf("temp defaults file must be removed: %v", err)
	}
	stdin = string(e.f.Stdins()[0])
	if stdin != "ALTER USER 'root'@'localhost' IDENTIFIED BY '"+got+"';\n" {
		t.Fatalf("stdin %q", stdin)
	}
	// no secret in argv, lines, or output/log
	for _, s := range append(e.f.Lines(), e.out.String(), e.err.String()) {
		for _, pw := range []string{tmpPW, got} {
			if strings.Contains(s, pw) {
				t.Fatalf("secret leaked in %q", s)
			}
		}
	}
	for _, c := range calls {
		for _, arg := range c.Args {
			if strings.Contains(arg, tmpPW) || strings.Contains(arg, got) {
				t.Fatalf("secret in argv %q", arg)
			}
		}
	}
	if b := e.read(t, "/root/.my.cnf"); b != "[client]\nuser=root\npassword=\""+got+"\"\n" {
		t.Fatalf("my.cnf %q", b)
	}
	fi, _ := os.Stat(filepath.Join(e.root, "/root/.my.cnf"))
	if fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	if !strings.Contains(e.out.String(), "Setting the MySQL root password") {
		t.Fatal(e.out.String())
	}
}

// the defaults file holds the temporary password, mode 0600, while mysql runs
func TestELMySQLRootDefaultsFile(t *testing.T) {
	f := &inspect{Fake: sys.NewFake(), t: t}
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, DebugDir: "/nonexistent-meow-test", Runner: f})
	root := t.TempDir()
	d, _ := New(Options{Info: sys.OSInfo{Family: "rhel", Major: 9}, Root: root, Runner: f, UI: u})
	if err := os.MkdirAll(filepath.Join(root, "var/log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "var/log/mysqld.log"), []byte(mysqlLog(tmpPW)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MySQLRoot(bg); err != nil {
		t.Fatal(err)
	}
	if f.content != "[client]\nuser=root\npassword=\""+tmpPW+"\"\n" || f.mode != 0o600 {
		t.Fatalf("defaults file %q mode %v", f.content, f.mode)
	}
}

type inspect struct {
	*sys.Fake
	t       *testing.T
	content string
	mode    os.FileMode
}

func (i *inspect) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	p := strings.TrimPrefix(c.Args[0], "--defaults-extra-file=")
	b, err := os.ReadFile(p)
	if err != nil {
		i.t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	i.content, i.mode = string(b), fi.Mode().Perm()
	return i.Fake.Run(ctx, c)
}

func TestELMySQLRootNoTempPassword(t *testing.T) {
	for _, setup := range []func(*env){func(e *env) {}, func(e *env) { e.write(t, "/var/log/mysqld.log", "nothing here\n") }} {
		e := newEL(t, "rocky", 9)
		setup(e)
		_, err := e.d.MySQLRoot(bg)
		if err == nil || err.Error() != "Could not find the temporary MySQL root password in /var/log/mysqld.log." {
			t.Fatalf("err=%v", err)
		}
		if len(e.f.Lines()) != 0 {
			t.Fatal(e.f.Lines())
		}
		e.missing(t, "/root/.my.cnf")
	}
}

func TestELMySQLRootFailureCleansUp(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.write(t, "/var/log/mysqld.log", mysqlLog(tmpPW))
	var path string
	f := &failing{Fake: e.f, path: &path}
	u := ui.New(ui.Options{Out: io.Discard, Err: io.Discard, DebugDir: "/nonexistent-meow-test", Runner: f})
	d, _ := New(Options{Info: sys.OSInfo{Family: "rhel", Major: 9}, Root: e.root, Runner: f, UI: u})
	if _, err := d.MySQLRoot(bg); err == nil {
		t.Fatal("want error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("defaults file left behind")
	}
	e.missing(t, "/root/.my.cnf")
}

type failing struct {
	*sys.Fake
	path *string
}

func (f *failing) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	*f.path = strings.TrimPrefix(c.Args[0], "--defaults-extra-file=")
	return sys.Result{}, errors.New("access denied")
}

func TestELMySQLRootCancelledAndDry(t *testing.T) {
	e := newEL(t, "rocky", 9)
	e.write(t, "/var/log/mysqld.log", mysqlLog(tmpPW))
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := e.d.MySQLRoot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	dr := newELRand(t, "rocky", 9, nil, true)
	dr.write(t, "/var/log/mysqld.log", mysqlLog(tmpPW))
	pw, err := dr.d.MySQLRoot(bg)
	if err != nil || pw != "" {
		t.Fatal(pw, err)
	}
	if len(dr.f.Lines()) != 0 {
		t.Fatal(dr.f.Lines())
	}
	dr.missing(t, "/root/.my.cnf")
	if strings.Contains(dr.out.String(), tmpPW) {
		t.Fatal("secret in dry-run output")
	}
}

func TestELMySQLRootRandDefault(t *testing.T) {
	e := newEL(t, "rocky", 9) // nil Rand = crypto/rand
	e.write(t, "/var/log/mysqld.log", mysqlLog(tmpPW))
	a, err := e.d.MySQLRoot(bg)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 28 || !strings.HasSuffix(a, "aZ1!") {
		t.Fatal(a)
	}
	for _, c := range a[:24] {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", c) {
			t.Fatal(a)
		}
	}
}

func TestELMySQLRootRandError(t *testing.T) {
	e := newELRand(t, "rocky", 9, errReader{}, false)
	e.write(t, "/var/log/mysqld.log", mysqlLog(tmpPW))
	if _, err := e.d.MySQLRoot(bg); err == nil || len(e.f.Lines()) != 0 {
		t.Fatal(err, e.f.Lines())
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

const selinuxScript = `semanage fcontext -a -t "$1" "$2(/.*)?" || semanage fcontext -m -t "$1" "$2(/.*)?"; restorecon -R "$2"`

func TestELSELinuxPathHostileDirIsOneArgv(t *testing.T) {
	e := newEL(t, "rocky", 9)
	dir := `/srv/it's $(touch /pwned)`
	if err := e.d.SELinuxPath(bg, dir, "httpd_log_t"); err != nil {
		t.Fatal(err)
	}
	calls := e.f.Calls()
	c := calls[len(calls)-1]
	if c.Name != "sh" || !reflect.DeepEqual(c.Args, []string{"-c", selinuxScript, "sh", "httpd_log_t", dir}) {
		t.Fatalf("argv = %q", c.Args)
	}
	if strings.Contains(c.Args[1], "pwned") || strings.Contains(c.Args[1], "it's") {
		t.Fatal("directory leaked into the script text")
	}
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestELCancelledIsNotAbsent(t *testing.T) {
	missing := func(cmd string) *env {
		e := newEL(t, "rocky", 9)
		e.f.On("sh -c command -v "+cmd, sys.Result{}, errors.New("cancelled"))
		return e
	}
	noMode := func() *env {
		e := newEL(t, "rocky", 9)
		e.f.On("getenforce", sys.Result{}, errors.New("cancelled"))
		return e
	}
	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	check("SELinux has", missing("getenforce").d.SELinux(cancelled(), "/v"))
	check("SELinux mode", noMode().d.SELinux(cancelled(), "/v"))
	check("SELinuxPath has", missing("semanage").d.SELinuxPath(cancelled(), "/d", ""))
	check("SELinuxPath mode", noMode().d.SELinuxPath(cancelled(), "/d", ""))
	check("SELinuxProxy mode", noMode().d.SELinuxProxy(cancelled()))
	check("SELinuxProxy has", missing("setsebool").d.SELinuxProxy(cancelled()))
	e := missing("restorecon")
	e.write(t, "/run/nginx.pid", "1\n")
	check("NginxFixLabels has", e.d.NginxFixLabels(cancelled()))
}

func TestELPkgRemove(t *testing.T) {
	e := newEL(t, "rocky", 9)
	if err := e.d.PkgRemove(bg, "Removing x", "a", "b"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"dnf -q remove -y a b"})
}

func TestELPHPExtPkg(t *testing.T) {
	e := newEL(t, "rocky", 9)

	// Invalid extension names rejected
	for _, bad := range []string{"", "../redis", "Redis", "-redis", "a b"} {
		if _, err := e.d.PHPExtPkg(bg, "8.3", bad); err == nil {
			t.Errorf("PHPExtPkg(%q): expected error", bad)
		}
	}
	if len(e.f.Lines()) != 0 {
		t.Fatalf("unexpected commands: %v", e.f.Lines())
	}

	// Primary package exists
	pkg, err := e.d.PHPExtPkg(bg, "8.3", "mbstring")
	if err != nil || pkg != "php83-php-mbstring" {
		t.Fatalf("got (%q, %v)", pkg, err)
	}

	// Primary missing, PECL fallback exists
	e.f.On("dnf -q info php83-php-redis", sys.Result{}, errors.New("no match"))
	pkg, err = e.d.PHPExtPkg(bg, "8.3", "redis")
	if err != nil || pkg != "php83-php-pecl-redis" {
		t.Fatalf("got (%q, %v)", pkg, err)
	}

	// Both missing
	e.f.On("dnf -q info php83-php-nope", sys.Result{}, errors.New("no match"))
	e.f.On("dnf -q info php83-php-pecl-nope", sys.Result{}, errors.New("no match"))
	if _, err := e.d.PHPExtPkg(bg, "8.3", "nope"); err == nil {
		t.Fatal("expected error when neither package exists")
	}
}
