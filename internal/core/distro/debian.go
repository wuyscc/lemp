package distro

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"

	"meow/internal/core/sys"
)

const nginxKeyring = "/usr/share/keyrings/nginx-archive-keyring.gpg"

// debian implements Distro for Debian and Ubuntu (port of init/distro/debian.sh).
type debian struct{ o Options }

func (d *debian) Info() sys.OSInfo { return d.o.Info }

func (d *debian) arch() string {
	switch d.o.Info.Arch {
	case "aarch64", "arm64":
		return "arm64"
	}
	return "amd64"
}

// --- packages ---

// AptLockTimeout makes apt-get wait up to five minutes for the dpkg lock
// held by another apt, dpkg or unattended-upgrades run instead of failing at
// once. Pass it as "-o", AptLockTimeout right after apt-get, before the
// subcommand. dnf needs no equivalent because it already waits for its lock.
const AptLockTimeout = "DPkg::Lock::Timeout=300"

func (d *debian) PkgInstall(ctx context.Context, desc string, pkgs ...string) error {
	return d.aptPackages(ctx, desc, "install", pkgs)
}

func (d *debian) PkgRemove(ctx context.Context, desc string, pkgs ...string) error {
	return d.aptPackages(ctx, desc, "remove", pkgs)
}

func (d *debian) aptPackages(ctx context.Context, desc, operation string, pkgs []string) error {
	return d.o.UI.RunWithDiagnostics(ctx, desc, sys.Cmd{
		Name: "apt-get",
		Args: append([]string{"-o", AptLockTimeout, operation, "-y", "-qq"}, pkgs...),
		Env:  append(os.Environ(), "DEBIAN_FRONTEND=noninteractive"),
	})
}

func (d *debian) PkgUpgrade(ctx context.Context) error {
	u := d.o.UI
	if err := u.RunWithDiagnostics(ctx, "Refreshing package metadata for upgrade", sys.Cmd{
		Name: "apt-get", Args: []string{"-o", AptLockTimeout, "-o", "APT::Update::Error-Mode=any", "update", "-qq"},
	}); err != nil {
		return err
	}
	return u.RunWithDiagnostics(ctx, "Upgrading installed OS packages", sys.Cmd{
		Name: "env", Args: []string{"DEBIAN_FRONTEND=noninteractive", "apt-get", "-o", AptLockTimeout, "upgrade", "-y", "--no-remove", "-o", "Dpkg::Options::=--force-confold"},
	})
}

// PkgRefresh warns only: a vendor repo left from an earlier failed run must
// not block the re-run that repairs it.
func (d *debian) PkgRefresh(ctx context.Context) error {
	u := d.o.UI
	u.Info("Refreshing package index")
	if u.DrySkip("apt-get -o " + AptLockTimeout + " update -qq") {
		return nil
	}
	res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "apt-get", Args: []string{"-o", AptLockTimeout, "update", "-qq"}})
	u.LogOutput(res.Stdout)
	u.LogOutput(res.Stderr)
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("refreshing the package index: %w", cerr)
	}
	if err != nil {
		u.Warn("apt-get update reported errors (see %s); continuing", u.LogPath())
	}
	return nil
}

// PkgExists reports false when the lookup fails, including on a cancelled context.
func (d *debian) PkgExists(ctx context.Context, pkg string) bool {
	res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "apt-cache", Args: []string{"policy", pkg}})
	if err != nil {
		return false
	}
	out := string(res.Stdout)
	return strings.Contains(out, "Candidate: ") && !strings.Contains(out, "Candidate: (none)")
}

// PkgInstalled reports false when the lookup fails, including on a cancelled context.
func (d *debian) PkgInstalled(ctx context.Context, pattern string) bool {
	packages, err := d.installedPackages(ctx, pattern)
	return err == nil && len(packages) != 0
}

func (d *debian) InstalledPackages(ctx context.Context) ([]string, error) {
	return d.installedPackages(ctx)
}

func (d *debian) installedPackages(ctx context.Context, patterns ...string) ([]string, error) {
	res, err := d.o.Runner.Run(ctx, sys.Cmd{
		Name: "dpkg-query",
		Args: append([]string{"-W", `-f=${db:Status-Abbrev} ${Package}\n`}, patterns...),
	})
	if err != nil {
		return nil, err
	}
	var packages []string
	for line := range strings.SplitSeq(string(res.Stdout), "\n") {
		// The second character is the package status. The first is the
		// operator's selection, which can be hold even when installed.
		if len(line) >= 4 && line[1] == 'i' {
			if fields := strings.Fields(line[3:]); len(fields) == 1 {
				packages = append(packages, fields[0])
			}
		}
	}
	return packages, nil
}

func (d *debian) Base(ctx context.Context) error {
	if err := d.PkgRefresh(ctx); err != nil {
		return err
	}
	return d.PkgInstall(ctx, "Installing base packages", "curl", "ca-certificates", "gnupg", "openssl", "unzip", "tar", "gzip", "acl", "lsb-release")
}

// --- nginx ---

func (d *debian) NginxRepo(ctx context.Context, track string) error {
	const desc = "Fetching the nginx.org signing key"
	tmp, err := d.o.fetchTmp(ctx, desc, "https://nginx.org/keys/nginx_signing.key", nginxKeyring)
	if err != nil {
		return err
	}
	defer func() {
		if tmp != "" {
			os.Remove(tmp)
		}
	}()
	if tmp != "" {
		key, err := os.ReadFile(tmp)
		if err != nil {
			return fmt.Errorf("%s: %w", desc, err)
		}
		res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "gpg", Args: []string{"--dearmor"}, Stdin: bytes.NewReader(key)})
		if err != nil {
			return fmt.Errorf("dearmoring the nginx.org signing key: %w", err)
		}
		if err := d.o.writeFile(nginxKeyring, res.Stdout, 0o644); err != nil {
			return fmt.Errorf("writing the nginx keyring: %w", err)
		}
	}
	// nginx.list is written before the pin file; both precede the refresh.
	prefix := "https://nginx.org/packages"
	if track == "mainline" {
		prefix = "https://nginx.org/packages/mainline"
	}
	list := fmt.Sprintf("deb [signed-by=%s] %s/%s %s nginx\n", nginxKeyring, prefix, d.o.Info.ID, d.o.Info.Codename)
	if err := d.o.writeFile("/etc/apt/sources.list.d/nginx.list", []byte(list), 0o644); err != nil {
		return fmt.Errorf("writing nginx.list: %w", err)
	}
	// prefer nginx.org over the distro's nginx package
	pin := "Package: *\nPin: origin nginx.org\nPin: release o=nginx\nPin-Priority: 900\n"
	if err := d.o.writeFile("/etc/apt/preferences.d/99nginx", []byte(pin), 0o644); err != nil {
		return fmt.Errorf("writing the nginx apt pin: %w", err)
	}
	return d.PkgRefresh(ctx)
}

func (d *debian) NginxFixLabels(context.Context) error { return nil }

// --- php ---

func (d *debian) PHPRepo(ctx context.Context) error {
	if d.o.Info.ID == "ubuntu" {
		if err := d.PkgInstall(ctx, "Installing add-apt-repository", "software-properties-common"); err != nil {
			return err
		}
		if err := d.o.UI.Run(ctx, "Adding the ondrej/php PPA", sys.Cmd{Name: "add-apt-repository", Args: []string{"-y", "ppa:ondrej/php"}}); err != nil {
			return err
		}
	} else {
		const key = "/usr/share/keyrings/deb.sury.org-php.gpg"
		if err := d.o.download(ctx, "Fetching the Sury signing key", "https://packages.sury.org/php/apt.gpg", key); err != nil {
			return err
		}
		list := fmt.Sprintf("deb [signed-by=%s] https://packages.sury.org/php/ %s main\n", key, d.o.Info.Codename)
		if err := d.o.writeFile("/etc/apt/sources.list.d/php.list", []byte(list), 0o644); err != nil {
			return err
		}
	}
	return d.PkgRefresh(ctx)
}

func (d *debian) PHPRemiIndexURL() string { return "" }

const debianPHPExtensions = "fpm cli common mysql mbstring xml gd intl bcmath opcache zip soap curl"

func (d *debian) PHPRequiredPackages(version string) []string {
	return phpPackages(PHPPackagePrefix("debian", version), debianPHPExtensions, false)
}

func (d *debian) PHPInstall(ctx context.Context, v string) error {
	var pkgs []string
	for _, p := range phpPackages(PHPPackagePrefix("debian", v), debianPHPExtensions, true) {
		// opcache is built into core from PHP 8.5, so only add packages that exist
		if strings.HasSuffix(p, "-opcache") && !d.PkgExists(ctx, p) {
			continue
		}
		pkgs = append(pkgs, p)
	}
	return d.PkgInstall(ctx, "Installing PHP "+v+" and PHP-FPM", pkgs...)
}

func (d *debian) PHPExtPkg(ctx context.Context, ver, ext string) (string, error) {
	if !validPHPExt(ext) {
		return "", fmt.Errorf("invalid PHP extension name %q", ext)
	}
	pkg := PHPPackagePrefix("debian", ver) + ext
	if d.o.UI != nil && d.o.UI.DryRun() {
		return pkg, nil
	}
	if !d.PkgExists(ctx, pkg) {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("check php extension %s: %w", ext, err)
		}
		return "", fmt.Errorf("PHP extension package %s not found", pkg)
	}
	return pkg, nil
}

func (d *debian) PHPPost(context.Context, string) error { return nil }
func (d *debian) PHPFPMService(v string) string         { return "php" + v + "-fpm" }
func (d *debian) PHPFPMBin(v string) string             { return "/usr/sbin/php-fpm" + v }
func (d *debian) PHPPoolFile(v string) string           { return "/etc/php/" + v + "/fpm/pool.d/www.conf" }
func (d *debian) PHPIniDir(v string) string             { return "/etc/php/" + v + "/fpm/conf.d" }
func (d *debian) PHPSock(v string) string               { return "/run/php/php" + v + "-fpm.sock" }
func (d *debian) PHPCLI(v string) string                { return "php" + v }

// --- databases ---

func (d *debian) MariaDBRepo(ctx context.Context, ver string) error {
	const key = "/etc/apt/keyrings/mariadb-keyring.pgp"
	if err := d.o.download(ctx, "Fetching the MariaDB signing key", "https://mariadb.org/mariadb_release_signing_key.pgp", key); err != nil {
		return err
	}
	list := fmt.Sprintf("deb [signed-by=%s] https://mirror.mariadb.org/repo/%s/%s %s main\n", key, ver, d.o.Info.ID, d.o.Info.Codename)
	if err := d.o.writeFile("/etc/apt/sources.list.d/mariadb.list", []byte(list), 0o644); err != nil {
		return err
	}
	return d.PkgRefresh(ctx)
}

func (d *debian) MariaDBInstall(ctx context.Context) error {
	return d.PkgInstall(ctx, "Installing MariaDB server", "mariadb-server", "mariadb-client")
}

func (d *debian) MySQLRepo(ctx context.Context, ver string) error {
	const key = "/etc/apt/keyrings/mysql.asc"
	if err := d.o.download(ctx, "Fetching the MySQL signing key", "https://repo.mysql.com/RPM-GPG-KEY-mysql-2025", key); err != nil {
		return err
	}
	list := fmt.Sprintf("deb [signed-by=%s] https://repo.mysql.com/apt/%s %s mysql-%s-lts mysql-tools\n", key, d.o.Info.ID, d.o.Info.Codename, ver)
	if err := d.o.writeFile("/etc/apt/sources.list.d/mysql.list", []byte(list), 0o644); err != nil {
		return err
	}
	return d.PkgRefresh(ctx)
}

func (d *debian) MySQLInstall(ctx context.Context) error {
	return d.PkgInstall(ctx, "Installing MySQL server", "mysql-server", "mysql-client")
}

func (d *debian) MySQLService() string                        { return "mysql" }
func (d *debian) MySQLRoot(context.Context) (string, error)   { return "", nil } // root logs in with auth_socket
func (d *debian) DBConfInclude(context.Context, string) error { return nil }     // /etc/mysql/my.cnf already includes these dirs

func (d *debian) DBConfFile(engine string) string {
	if engine == "mariadb" {
		return "/etc/mysql/mariadb.conf.d/99-lemp.cnf"
	}
	return "/etc/mysql/mysql.conf.d/zz-lemp.cnf"
}

// --- system ---

func (d *debian) SELinux(context.Context, string) error             { return nil }
func (d *debian) SELinuxPath(context.Context, string, string) error { return nil }
func (d *debian) SELinuxProxy(context.Context) error                { return nil }

func (d *debian) FirewallStatus(ctx context.Context) (active bool, detail string, err error) {
	res, err := d.o.Runner.Run(ctx, sys.Cmd{Name: "ufw", Args: []string{"status"}})
	if cerr := ctx.Err(); cerr != nil {
		return false, "", fmt.Errorf("checking ufw: %w", cerr)
	}
	if err == nil {
		for _, l := range strings.Split(string(res.Stdout), "\n") {
			if strings.HasPrefix(l, "Status: active") {
				return true, "ufw firewall is active", nil
			}
		}
	}
	return false, "ufw firewall is not active", nil
}

func (d *debian) FirewallOpen(ctx context.Context) error {
	active, _, err := d.FirewallStatus(ctx)
	if err != nil {
		return err
	}
	if active {
		return d.o.UI.Run(ctx, "Opening HTTP and HTTPS in ufw", sys.Cmd{Name: "ufw", Args: []string{"allow", "80,443/tcp"}})
	}
	return nil
}

func (d *debian) FirewallHarden(ctx context.Context, sshPort int) error {
	if sshPort <= 0 {
		sshPort = 22
	}
	if !d.PkgInstalled(ctx, "ufw") {
		if cerr := ctx.Err(); cerr != nil {
			return fmt.Errorf("checking ufw: %w", cerr)
		}
		if err := d.PkgInstall(ctx, "Installing ufw", "ufw"); err != nil {
			return err
		}
	}
	steps := []struct {
		desc string
		args []string
	}{
		{"Setting default incoming firewall policy to deny", []string{"default", "deny", "incoming"}},
		{"Setting default outgoing firewall policy to allow", []string{"default", "allow", "outgoing"}},
		{fmt.Sprintf("Allowing SSH port %d in ufw", sshPort), []string{"allow", fmt.Sprintf("%d/tcp", sshPort)}},
		{"Opening HTTP and HTTPS in ufw", []string{"allow", "80,443/tcp"}},
		{"Enabling ufw", []string{"--force", "enable"}},
	}
	for _, st := range steps {
		if err := d.o.UI.Run(ctx, st.desc, sys.Cmd{Name: "ufw", Args: st.args}); err != nil {
			return err
		}
	}
	return nil
}

func (d *debian) Fail2banConfig() (banaction, backend string) {
	return "ufw", "systemd"
}

func (d *debian) CertbotInstall(ctx context.Context) error {
	return d.PkgInstall(ctx, "Installing certbot", "certbot", "python3-certbot-nginx")
}

func (d *debian) CertbotTimer() string { return "certbot.timer" }

// --- repo probing ---

func (d *debian) RepoProbeURL(product, v string) string {
	i := d.o.Info
	switch product {
	case "mariadb":
		return fmt.Sprintf("https://mirror.mariadb.org/repo/%s/%s/dists/%s/InRelease", v, i.ID, i.Codename)
	case "mysql":
		return fmt.Sprintf("https://repo.mysql.com/apt/%s/dists/%s/mysql-%s-lts/binary-%s/Packages.gz", i.ID, i.Codename, v, d.arch())
	}
	return ""
}

func (d *debian) PHPIndexURL() string {
	i := d.o.Info
	if i.ID == "ubuntu" {
		return fmt.Sprintf("https://ppa.launchpadcontent.net/ondrej/php/ubuntu/dists/%s/main/binary-%s/Packages.gz", i.Codename, d.arch())
	}
	return fmt.Sprintf("https://packages.sury.org/php/dists/%s/main/binary-%s/Packages.gz", i.Codename, d.arch())
}
