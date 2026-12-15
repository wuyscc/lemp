package distro

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"meow/internal/core/sys"
)

const (
	mysqldLog     = "/var/log/mysqld.log"
	tmpPassMarker = "temporary password is generated for root@localhost: "
	passChars     = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	rootPassTail  = "aZ1!" // keeps the generated password valid under MySQL's default policy
)

var includeDirRe = regexp.MustCompile(`(?m)^[ \t\r\f\v]*!includedir[ \t\r\f\v]+/etc/my\.cnf\.d`)

// rhel implements Distro for Rocky, AlmaLinux, RHEL and CentOS Stream; PHP
// comes from Remi (port of init/distro/rhel.sh).
type rhel struct{ o Options }

func (d *rhel) Info() sys.OSInfo { return d.o.Info }

func (d *rhel) arch() string {
	switch d.o.Info.Arch {
	case "aarch64", "arm64":
		return "aarch64"
	}
	return "x86_64"
}

// quiet runs a command whose failure is ignored (bash "|| true"); only a
// cancelled context is reported. It previews in dry-run.
func (d *rhel) quiet(ctx context.Context, c sys.Cmd) error {
	if d.o.UI.DrySkip(c.String()) {
		return nil
	}
	_, _ = d.o.Runner.Run(ctx, c)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}
	return nil
}

// has reports whether name is on PATH (bash "command -v").
func (d *rhel) has(ctx context.Context, name string) bool {
	_, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "sh", Args: []string{"-c", "command -v " + name}})
	return err == nil
}

// selinuxMode returns getenforce's output, "" when it fails.
func (d *rhel) selinuxMode(ctx context.Context) string {
	res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "getenforce"})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(res.Stdout))
}

// --- packages ---

// dnf needs no lock-wait option, unlike apt-get (see AptLockTimeout): it
// already waits while another dnf or rpm run holds the RPM database lock.

func (d *rhel) PkgInstall(ctx context.Context, desc string, pkgs ...string) error {
	return d.o.UI.Run(ctx, desc, sys.Cmd{Name: "dnf", Args: append([]string{"-q", "install", "-y"}, pkgs...)})
}

func (d *rhel) PkgRemove(ctx context.Context, desc string, pkgs ...string) error {
	return d.o.UI.Run(ctx, desc, sys.Cmd{Name: "dnf", Args: append([]string{"-q", "remove", "-y"}, pkgs...)})
}

func (d *rhel) PkgRefresh(ctx context.Context) error {
	return d.o.UI.Run(ctx, "Refreshing package metadata", sys.Cmd{Name: "dnf", Args: []string{"-q", "makecache"}})
}

func (d *rhel) PkgUpgrade(ctx context.Context) error {
	return d.o.UI.RunWithDiagnostics(ctx, "Upgrading installed OS packages", sys.Cmd{
		Name: "dnf", Args: []string{"upgrade", "--refresh", "-y"},
	})
}

// PkgExists reports false when the lookup fails, including on a cancelled context.
func (d *rhel) PkgExists(ctx context.Context, pkg string) bool {
	_, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "dnf", Args: []string{"-q", "info", pkg}})
	return err == nil
}

// PkgInstalled reports false when the lookup fails, including on a cancelled context.
func (d *rhel) PkgInstalled(ctx context.Context, pattern string) bool {
	res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "rpm", Args: []string{"-qa", pattern}})
	return err == nil && strings.TrimSpace(string(res.Stdout)) != ""
}

func (d *rhel) InstalledPackages(ctx context.Context) ([]string, error) {
	res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "rpm", Args: []string{"-qa", "--qf", `%{NAME}\n`}})
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(res.Stdout)), nil
}

func (d *rhel) Base(ctx context.Context) error {
	return d.PkgInstall(ctx, "Installing base packages", "dnf-plugins-core", "openssl", "ca-certificates", "tar", "gzip", "unzip", "zip", "acl")
}

// epel installs epel-release unless it is already there.
func (d *rhel) epel(ctx context.Context) error {
	_, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "rpm", Args: []string{"-q", "epel-release"}})
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("checking epel-release: %w", cerr)
	}
	if err == nil {
		return nil
	}
	return d.PkgInstall(ctx, "Adding the EPEL repository", "epel-release")
}

// --- nginx ---

func (d *rhel) NginxRepo(_ context.Context, track string) error {
	section, name, base := "nginx-stable", "nginx stable repo", "https://nginx.org/packages/centos/$releasever/$basearch/"
	if track == "mainline" {
		section, name, base = "nginx-mainline", "nginx mainline repo", "https://nginx.org/packages/mainline/centos/$releasever/$basearch/"
	}
	repo := fmt.Sprintf("[%s]\nname=%s\nbaseurl=%s\ngpgcheck=1\nenabled=1\ngpgkey=https://nginx.org/keys/nginx_signing.key\nmodule_hotfixes=true\n", section, name, base)
	if err := d.o.writeFile("/etc/yum.repos.d/nginx.repo", []byte(repo), 0o644); err != nil {
		return fmt.Errorf("writing nginx.repo: %w", err)
	}
	return nil
}

// NginxFixLabels: `nginx -t` run as root leaves /run/nginx.pid mislabeled
// (var_run_t) and the confined service then cannot open it.
func (d *rhel) NginxFixLabels(ctx context.Context) error {
	if _, err := os.Stat(d.o.path("/run/nginx.pid")); err != nil {
		return nil
	}
	if !d.has(ctx, "restorecon") {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("nginx fix labels: %w", err)
		}
		return nil
	}
	return d.quiet(ctx, sys.Cmd{Name: "restorecon", Args: []string{"-F", "/run/nginx.pid"}})
}

// --- php ---

func (d *rhel) PHPRepo(ctx context.Context) error {
	if err := d.epel(ctx); err != nil {
		return err
	}
	// the package can be present while the repo is disabled (some cloud images); Remi needs it
	if err := d.quiet(ctx, sys.Cmd{Name: "dnf", Args: []string{"config-manager", "--set-enabled", "epel"}}); err != nil {
		return err
	}
	_, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "rpm", Args: []string{"-q", "remi-release"}})
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("checking remi-release: %w", cerr)
	}
	if err != nil {
		url := fmt.Sprintf("https://rpms.remirepo.net/enterprise/remi-release-%d.rpm", d.o.Info.Major)
		if err := d.PkgInstall(ctx, "Adding the Remi repository", url); err != nil {
			return err
		}
	}
	i := d.o.Info
	switch {
	case i.ID == "rhel":
		return d.quiet(ctx, sys.Cmd{Name: "subscription-manager", Args: []string{"repos", "--enable", fmt.Sprintf("codeready-builder-for-rhel-%d-%s-rpms", i.Major, d.arch())}})
	case i.Major >= 9:
		return d.quiet(ctx, sys.Cmd{Name: "dnf", Args: []string{"config-manager", "--set-enabled", "crb"}})
	}
	return d.quiet(ctx, sys.Cmd{Name: "dnf", Args: []string{"config-manager", "--set-enabled", "powertools"}})
}

func remiVer(v string) string { return strings.ReplaceAll(v, ".", "") }

const remiPHPExtensions = "fpm cli common mysqlnd mbstring xml gd intl bcmath opcache pecl-zip soap"

func (d *rhel) PHPRequiredPackages(version string) []string {
	return phpPackages(PHPPackagePrefix("rhel", version), remiPHPExtensions, false)
}

func (d *rhel) PHPRemiIndexURL() string {
	return fmt.Sprintf("https://rpms.remirepo.net/enterprise/%d/safe/%s/repodata/repomd.xml", d.o.Info.Major, d.arch())
}

func (d *rhel) PHPInstall(ctx context.Context, v string) error {
	var pkgs []string
	for _, p := range phpPackages(PHPPackagePrefix("rhel", v), remiPHPExtensions, true) {
		// opcache is built into core from PHP 8.5, so only add packages that exist
		if strings.HasSuffix(p, "-opcache") && !d.PkgExists(ctx, p) {
			continue
		}
		pkgs = append(pkgs, p)
	}
	return d.PkgInstall(ctx, "Installing PHP "+v+" and PHP-FPM", pkgs...)
}

func (d *rhel) PHPExtPkg(ctx context.Context, ver, ext string) (string, error) {
	if !validPHPExt(ext) {
		return "", fmt.Errorf("invalid PHP extension name %q", ext)
	}
	prefix := PHPPackagePrefix("rhel", ver)
	pkg1 := prefix + ext
	pkg2 := prefix + "pecl-" + ext
	if d.o.UI != nil && d.o.UI.DryRun() {
		return pkg1, nil
	}
	if d.PkgExists(ctx, pkg1) {
		return pkg1, nil
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("check php extension %s: %w", ext, err)
	}
	if d.PkgExists(ctx, pkg2) {
		return pkg2, nil
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("check php extension %s: %w", ext, err)
	}
	return "", fmt.Errorf("PHP extension package not found for %s (tried %s, %s)", ext, pkg1, pkg2)
}

// PHPPost: Remi's session/opcache dirs belong to apache; the pool runs as nginx.
func (d *rhel) PHPPost(ctx context.Context, v string) error {
	base := "/var/opt/remi/php" + remiVer(v) + "/lib/php/"
	for _, sub := range []string{"session", "wsdlcache", "opcache"} {
		dir := base + sub
		if fi, err := os.Stat(d.o.path(dir)); err != nil || !fi.IsDir() {
			continue
		}
		for _, c := range []sys.Cmd{
			{Name: "chown", Args: []string{"-R", "root:nginx", dir}},
			{Name: "chmod", Args: []string{"770", dir}},
		} {
			if d.o.UI.DrySkip(c.String()) {
				continue
			}
			if _, err := d.o.Runner.Run(ctx, c); err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
		}
	}
	return nil
}

func (d *rhel) PHPFPMService(v string) string { return "php" + remiVer(v) + "-php-fpm" }
func (d *rhel) PHPFPMBin(v string) string {
	return "/opt/remi/php" + remiVer(v) + "/root/usr/sbin/php-fpm"
}
func (d *rhel) PHPPoolFile(v string) string {
	return "/etc/opt/remi/php" + remiVer(v) + "/php-fpm.d/www.conf"
}
func (d *rhel) PHPIniDir(v string) string { return "/etc/opt/remi/php" + remiVer(v) + "/php.d" }
func (d *rhel) PHPSock(v string) string {
	return "/var/opt/remi/php" + remiVer(v) + "/run/php-fpm/www.sock"
}
func (d *rhel) PHPCLI(v string) string { return "/opt/remi/php" + remiVer(v) + "/root/usr/bin/php" }

// --- databases ---

// el8DisableModules turns off the distro mariadb/mysql dnf modules (EL8 only).
func (d *rhel) el8DisableModules(ctx context.Context) error {
	if d.o.Info.Major != 8 {
		return nil
	}
	return d.quiet(ctx, sys.Cmd{Name: "dnf", Args: []string{"-qy", "module", "disable", "mariadb", "mysql"}})
}

func (d *rhel) MariaDBRepo(ctx context.Context, ver string) error {
	if err := d.el8DisableModules(ctx); err != nil {
		return err
	}
	repo := fmt.Sprintf("[mariadb]\nname=MariaDB %[1]s\nbaseurl=https://rpm.mariadb.org/%[1]s/rhel/$releasever/$basearch\ngpgkey=https://rpm.mariadb.org/RPM-GPG-KEY-MariaDB\ngpgcheck=1\nmodule_hotfixes=1\n", ver)
	return d.o.writeFile("/etc/yum.repos.d/mariadb.repo", []byte(repo), 0o644)
}

func (d *rhel) MariaDBInstall(ctx context.Context) error {
	return d.PkgInstall(ctx, "Installing MariaDB server", "MariaDB-server", "MariaDB-client")
}

func (d *rhel) MySQLRepo(ctx context.Context, ver string) error {
	if err := d.el8DisableModules(ctx); err != nil {
		return err
	}
	repo := fmt.Sprintf("[mysql-%[1]s-community]\nname=MySQL %[1]s LTS\nbaseurl=https://repo.mysql.com/yum/mysql-%[1]s-community/el/$releasever/$basearch/\ngpgkey=https://repo.mysql.com/RPM-GPG-KEY-mysql-2025\ngpgcheck=1\nmodule_hotfixes=1\n", ver)
	return d.o.writeFile("/etc/yum.repos.d/mysql.repo", []byte(repo), 0o644)
}

func (d *rhel) MySQLInstall(ctx context.Context) error {
	return d.PkgInstall(ctx, "Installing MySQL server", "mysql-community-server")
}

func (d *rhel) MySQLService() string { return "mysqld" }

// MySQLRoot replaces the expired temporary root password the package sets with
// a generated one, saved in /root/.my.cnf, and returns it. Neither password
// appears in argv or the log: the temporary one goes through a 0600
// --defaults-extra-file and the ALTER USER statement over stdin. In dry-run
// nothing is read or written and "" is returned.
func (d *rhel) MySQLRoot(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("setting the MySQL root password: %w", err)
	}
	const desc = "Setting the MySQL root password"
	if d.o.UI.DrySkip(desc + ": mysql --defaults-extra-file=<temp> --connect-expired-password") {
		return "", nil
	}
	//lint:ignore ST1005 message text is mandated by the brief (matches bash)
	noTmp := errors.New("Could not find the temporary MySQL root password in " + mysqldLog + ".")
	log, err := os.ReadFile(d.o.path(mysqldLog))
	if errors.Is(err, os.ErrNotExist) {
		return "", noTmp
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", mysqldLog, err)
	}
	var tmp string
	for _, l := range strings.Split(string(log), "\n") {
		if i := strings.Index(l, tmpPassMarker); i >= 0 {
			tmp = l[i+len(tmpPassMarker):]
		}
	}
	if tmp == "" {
		return "", noTmp
	}
	body, err := randAlnum(d.o.Rand, 24)
	if err != nil {
		return "", fmt.Errorf("generating the MySQL root password: %w", err)
	}
	pw := body + rootPassTail

	f, err := os.CreateTemp("", "meow-mysql-*.cnf") // mode 0600
	if err != nil {
		return "", fmt.Errorf("%s: %w", desc, err)
	}
	defer os.Remove(f.Name())
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(tmp)
	_, werr := fmt.Fprintf(f, "[client]\nuser=root\npassword=\"%s\"\n", esc)
	if err := firstErr(werr, f.Close()); err != nil {
		return "", fmt.Errorf("%s: %w", desc, err)
	}
	err = d.o.UI.Run(ctx, desc, sys.Cmd{
		Name:  "mysql",
		Args:  []string{"--defaults-extra-file=" + f.Name(), "--connect-expired-password"},
		Stdin: strings.NewReader("ALTER USER 'root'@'localhost' IDENTIFIED BY '" + pw + "';\n"),
	})
	if err != nil {
		return "", err
	}
	cnf := "[client]\nuser=root\npassword=\"" + pw + "\"\n"
	if err := d.o.writeFile("/root/.my.cnf", []byte(cnf), 0o600); err != nil {
		return "", fmt.Errorf("writing /root/.my.cnf: %w", err)
	}
	return pw, nil
}

// randAlnum returns n random [A-Za-z0-9] characters from r (nil = crypto/rand),
// using rejection sampling so there is no modulo bias.
func randAlnum(r io.Reader, n int) (string, error) {
	if r == nil {
		r = rand.Reader
	}
	const limit = 256 - 256%len(passChars) // 248
	out := make([]byte, 0, n)
	buf := make([]byte, 64)
	for len(out) < n {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, passChars[int(b)%len(passChars)])
			}
		}
	}
	return string(out), nil
}

func (d *rhel) DBConfFile(string) string { return "/etc/my.cnf.d/zz-lemp.cnf" }

// DBConfInclude makes /etc/my.cnf include /etc/my.cnf.d (MariaDB's already
// does, MySQL's does not); cnf is unused because the include line is the same.
func (d *rhel) DBConfInclude(ctx context.Context, _ string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("updating /etc/my.cnf: %w", err)
	}
	const p = "/etc/my.cnf"
	cur, err := os.ReadFile(d.o.path(p))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading %s: %w", p, err)
	}
	if includeDirRe.Match(cur) {
		return nil
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(d.o.path(p)); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := d.o.writeFile(p, append(cur, "\n!includedir /etc/my.cnf.d\n"...), mode); err != nil {
		return fmt.Errorf("updating %s: %w", p, err)
	}
	return nil
}

// --- system ---

// SELinux: nginx and php-fpm run confined (httpd_t); without these, PHP cannot
// write to the web root or reach the database.
func (d *rhel) SELinux(ctx context.Context, sitesRoot string) error {
	if !d.has(ctx, "getenforce") {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("selinux: %w", err)
		}
		return nil
	}
	mode := d.selinuxMode(ctx)
	if mode == "" {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("selinux: %w", err)
		}
	}
	if mode == "Disabled" {
		d.o.UI.Info("SELinux is disabled; nothing to configure")
		return nil
	}
	d.o.UI.Info("SELinux is %s: configuring for nginx/PHP/DB", mode)
	if err := d.PkgInstall(ctx, "Installing SELinux management tools", "policycoreutils-python-utils"); err != nil {
		return err
	}
	if err := d.o.UI.Run(ctx, "Allowing PHP to connect to the database over TCP", sys.Cmd{Name: "setsebool", Args: []string{"-P", "httpd_can_network_connect_db", "1"}}); err != nil {
		return err
	}
	return d.SELinuxPath(ctx, sitesRoot, "")
}

func (d *rhel) SELinuxPath(ctx context.Context, dir, typ string) error {
	if !d.has(ctx, "semanage") {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("selinux path: %w", err)
		}
		return nil
	}
	mode := d.selinuxMode(ctx)
	if mode == "" {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("selinux path: %w", err)
		}
	}
	if mode == "Disabled" {
		return nil
	}
	if typ == "" {
		typ = "httpd_sys_rw_content_t"
	}
	// type and directory travel as positional arguments, never inside the script text
	const script = `semanage fcontext -a -t "$1" "$2(/.*)?" || semanage fcontext -m -t "$1" "$2(/.*)?"; restorecon -R "$2"`
	return d.o.UI.Run(ctx, "Labeling "+dir+" for nginx/PHP", sys.Cmd{Name: "sh", Args: []string{"-c", script, "sh", typ, dir}})
}

// SELinuxProxy: nginx may not connect to a local port (the panel) by default.
func (d *rhel) SELinuxProxy(ctx context.Context) error {
	mode := d.selinuxMode(ctx)
	if mode == "" {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("selinux proxy: %w", err)
		}
	}
	if mode == "Disabled" {
		return nil
	}
	if !d.has(ctx, "setsebool") {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("selinux proxy: %w", err)
		}
		return nil
	}
	return d.o.UI.Run(ctx, "Allowing nginx to proxy to the panel", sys.Cmd{Name: "setsebool", Args: []string{"-P", "httpd_can_network_connect", "1"}})
}

func (d *rhel) FirewallStatus(ctx context.Context) (active bool, detail string, err error) {
	_, err = d.o.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"is-active", "--quiet", "firewalld"}})
	if cerr := ctx.Err(); cerr != nil {
		return false, "", fmt.Errorf("checking firewalld: %w", cerr)
	}
	if err == nil {
		return true, "firewalld is active", nil
	}
	return false, "firewalld is not active", nil
}

func (d *rhel) FirewallOpen(ctx context.Context) error {
	active, _, err := d.FirewallStatus(ctx)
	if err != nil {
		return err
	}
	if !active {
		return nil // not running
	}
	if err := d.o.UI.Run(ctx, "Opening HTTP and HTTPS in firewalld", sys.Cmd{Name: "firewall-cmd", Args: []string{"--permanent", "--add-service=http", "--add-service=https"}}); err != nil {
		return err
	}
	return d.o.UI.Run(ctx, "Reloading firewalld", sys.Cmd{Name: "firewall-cmd", Args: []string{"--reload"}})
}

func (d *rhel) FirewallHarden(ctx context.Context, sshPort int) error {
	if sshPort <= 0 {
		sshPort = 22
	}
	if !d.PkgInstalled(ctx, "firewalld") {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("checking firewalld: %w", cerr)
		}
		if err := d.PkgInstall(ctx, "Installing firewalld", "firewalld"); err != nil {
			return err
		}
	}
	active, _, err := d.FirewallStatus(ctx)
	if err != nil {
		return err
	}
	args := []string{"--add-service=ssh", "--add-service=http", "--add-service=https"}
	if sshPort != 22 {
		args = append(args, fmt.Sprintf("--add-port=%d/tcp", sshPort))
	}
	if !active {
		for _, rule := range args {
			if err := d.o.UI.Run(ctx, "Preparing firewalld rule "+rule, sys.Cmd{Name: "firewall-offline-cmd", Args: []string{rule}}); err != nil {
				return err
			}
		}
		return d.o.UI.Run(ctx, "Enabling firewalld", sys.Cmd{Name: "systemctl", Args: []string{"enable", "--now", "firewalld"}})
	}
	args = append([]string{"--permanent"}, args...)
	if err := d.o.UI.Run(ctx, "Configuring firewalld rules", sys.Cmd{Name: "firewall-cmd", Args: args}); err != nil {
		return err
	}
	return d.o.UI.Run(ctx, "Reloading firewalld", sys.Cmd{Name: "firewall-cmd", Args: []string{"--reload"}})
}

func (d *rhel) Fail2banConfig() (banaction, backend string) {
	return "firewallcmd-rich-rules", "systemd"
}

func (d *rhel) CertbotInstall(ctx context.Context) error {
	if err := d.epel(ctx); err != nil {
		return err
	}
	return d.PkgInstall(ctx, "Installing certbot", "certbot", "python3-certbot-nginx")
}

func (d *rhel) CertbotTimer() string { return "certbot-renew.timer" }

// --- repo probing ---

func (d *rhel) RepoProbeURL(product, v string) string {
	m, a := d.o.Info.Major, d.arch()
	switch product {
	case "mariadb":
		return fmt.Sprintf("https://rpm.mariadb.org/%s/rhel/%d/%s/repodata/repomd.xml", v, m, a)
	case "mysql":
		return fmt.Sprintf("https://repo.mysql.com/yum/mysql-%s-community/el/%d/%s/repodata/repomd.xml", v, m, a)
	case "php":
		return fmt.Sprintf("https://rpms.remirepo.net/enterprise/%d/php%s/%s/repodata/repomd.xml", m, remiVer(v), a)
	}
	return ""
}

func (d *rhel) PHPIndexURL() string { return "" }
