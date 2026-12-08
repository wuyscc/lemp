package isolation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
)

const (
	dropInName = "00-meow-isolation.conf"
	dropIn     = "disable_symlinks if_not_owner;\n"
	// Pools share one OPcache, which by default serves a cached script to any of
	// them, and lets any of them list every cached path or reset it. The API
	// is left to scripts under a root-only directory that no site can serve
	// from; it is global, so old pools are refused too.
	opcacheName = "99-meow-isolation.ini"
	opcacheIni  = "opcache.validate_permission=1\nopcache.validate_root=1\nopcache.restrict_api=" + OPcacheAPIDir + "\n"
)

// OPcacheAPIDir is the only place from which a PHP script may call the OPcache
// API (opcache_get_status, opcache_reset, ...). It need not exist.
const OPcacheAPIDir = "/etc/meow-lemp/opcache-api/"

// ACMERoot is the shared root-owned webroot for HTTP-01 ACME challenges.
const ACMERoot = "/var/lib/meow-lemp/acme"

// nginxTemp are the temp directories of the nginx.org package.
var nginxTemp = []string{"client_temp", "proxy_temp", "fastcgi_temp", "uwsgi_temp", "scgi_temp"}

// Fail2banJail is the drop-in, below the host root, that lets fail2ban watch the
// logs of isolated sites.
const Fail2banJail = "etc/fail2ban/jail.d/meow-isolation.local"

// fail2banJail extends the two nginx jails. This file wins over jail.local, so
// known/logpath keeps the paths set there, or else the distro default.
func fail2banJail(root string) []byte {
	var b strings.Builder
	b.WriteString("# Managed by meow-lemp\n")
	for i, jail := range []string{"nginx-http-auth", "nginx-botsearch"} {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[%s]\nlogpath = %%(known/logpath)s\n          %s/*/logs/nginx/error.log\n", jail, Home(root))
	}
	return []byte(b.String())
}

// Host is the one-time, server-wide setup that isolated sites need.
type Host struct {
	Runner     sys.Runner
	Root       string
	Layout     nginx.Layout
	Txn        *txn.Txn
	PHP        []state.PHP // Ver, IniDir
	PHPService func(ver string) string
	SitesRoot  string  // without the Root prefix
	Labels     Labeler // may be nil
}

// Enabled reports whether nginx runs as WebUser and refuses foreign symlinks. A
// package upgrade can put the old nginx.conf back.
func (h Host) Enabled() bool {
	conf, err := os.ReadFile(h.Layout.MainConf())
	if err != nil {
		return false
	}
	d, ok := findUser(conf)
	if !ok || d.name != WebUser {
		return false
	}
	_, err = os.Stat(h.dropInPath())
	return err == nil
}

// Enable prepares the host. A file that is already right is not rewritten, and a
// failure leaves nginx and PHP configured as before. nginx is reloaded every
// time: a killed run may have written the files without reloading.
func (h Host) Enable(ctx context.Context) error {
	// Read first, so that a config meow cannot edit is refused before anything
	// is created.
	conf, err := os.ReadFile(h.Layout.MainConf())
	if err != nil {
		return err
	}
	d, ok := findUser(conf)
	if !ok {
		return fmt.Errorf("%s has no user directive", h.Layout.MainConf())
	}
	// Disable writes "user nginx;" back, and WebUser only joins that group.
	if d.name != nginx.WebUser && d.name != WebUser {
		return fmt.Errorf("%s runs nginx as %q, not %q; change it back first", h.Layout.MainConf(), d.name, nginx.WebUser)
	}
	if err := CheckHardlinks(h.Root); err != nil {
		return err
	}
	if err := sys.EnsureSystemUser(ctx, h.Runner, WebUser, ""); err != nil {
		return err
	}
	// Existing sites and sockets stay readable through the old group.
	if _, err := h.Runner.Run(ctx, sys.Cmd{Name: "usermod", Args: []string{"-aG", nginx.WebUser, WebUser}}); err != nil {
		return err
	}
	if err := h.makeHome(ctx); err != nil {
		return err
	}
	if err := h.makeACME(ctx); err != nil {
		return err
	}
	ngx := []change{{path: h.dropInPath(), data: []byte(dropIn)}}
	if d.name != WebUser {
		ngx = append(ngx, change{path: h.Layout.MainConf(), data: d.replace(conf, WebUser)})
	}
	var php []phpChange
	for _, p := range h.PHP {
		php = append(php, phpChange{p.Ver, change{path: h.iniPath(p), data: []byte(opcacheIni)}})
	}
	if err := h.apply(ctx, ngx, php, nginxUser{from: d.name, to: WebUser, reload: true}); err != nil {
		return err
	}
	return h.writeFail2banJail()
}

// CheckHardlinks refuses a kernel that lets anyone hard-link a file they do not
// own. A site could then link a file of root's or of another site into its
// tree, and the next chown -R of the tree as root would hand it over. The
// setting is the admin's to make, so it is not changed here.
func CheckHardlinks(root string) error {
	const path = "proc/sys/fs/protected_hardlinks"
	r := sys.NewRoot(root)
	b, err := os.ReadFile(r.Path(path))
	if errors.Is(err, fs.ErrNotExist) && !r.IsHost() { // a test root
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read /%s: %w", path, err)
	}
	if strings.TrimSpace(string(b)) == "1" {
		return nil
	}
	return fmt.Errorf("fs.protected_hardlinks is %s, so a site could hard-link files it does not own into its tree. Turn it on first:\n    sysctl -w fs.protected_hardlinks=1\n    echo 'fs.protected_hardlinks = 1' > /etc/sysctl.d/90-meow-hardlinks.conf", strings.TrimSpace(string(b)))
}

// APCu lists the PHP versions that load APCu. Its user cache is one per
// PHP-FPM master, so every pool of that version can read and overwrite the
// entries of the others; isolation cannot split it.
func (h Host) APCu() []string {
	var vers []string
	for _, p := range h.PHP {
		if p.IniDir == "" {
			continue
		}
		if m, _ := filepath.Glob(filepath.Join(sys.NewRoot(h.Root).Path(p.IniDir), "*apcu*.ini")); len(m) > 0 {
			vers = append(vers, p.Ver)
		}
	}
	return vers
}

// APCuWarning is the warning for the versions APCu returns, or "".
func APCuWarning(vers []string) string {
	if len(vers) == 0 {
		return ""
	}
	return fmt.Sprintf("APCu is loaded by PHP %s. Its cache is shared by every site on that version, so isolated sites can read and change each other's apcu_* entries. Remove php-apcu, or keep nothing private in it.", strings.Join(vers, ", "))
}

// writeFail2banJail does nothing on a host without fail2ban.
func (h Host) writeFail2banJail() error {
	root := sys.NewRoot(h.Root)
	if fi, err := os.Stat(root.Path("etc/fail2ban")); errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir() {
		return nil
	} else if err != nil {
		return err
	}
	c := change{path: root.Path(Fail2banJail), data: fail2banJail(h.Root)}
	if needed, err := c.needed(); err != nil || !needed {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	return c.write()
}

// EnsureOPcache writes the OPcache drop-in of ver if it is missing and restarts
// that PHP-FPM. Enable only wrote it for the versions installed then.
func (h Host) EnsureOPcache(ctx context.Context, ver string) error {
	i := slices.IndexFunc(h.PHP, func(p state.PHP) bool { return p.Ver == ver })
	if i < 0 {
		return fmt.Errorf("PHP %s is not installed", ver)
	}
	php := []phpChange{{ver, change{path: h.iniPath(h.PHP[i]), data: []byte(opcacheIni)}}}
	return h.apply(ctx, nil, php, nginxUser{})
}

// Disable puts nginx back on its own user. The account and Home are kept, as
// removed sites may have left files there.
func (h Host) Disable(ctx context.Context) error {
	sites, err := RegistryAt(h.Root).List()
	if err != nil {
		return err
	}
	if len(sites) > 0 {
		domains := make([]string, len(sites))
		for i, e := range sites {
			domains[i] = e.Domain
		}
		return fmt.Errorf("remove the isolated sites first: %s", strings.Join(domains, ", "))
	}
	conf, err := os.ReadFile(h.Layout.MainConf())
	if err != nil {
		return err
	}
	ngx := []change{{path: h.dropInPath()}}
	d, ok := findUser(conf)
	user := nginxUser{from: d.name, to: d.name}
	if ok && d.name == WebUser {
		ngx = append(ngx, change{path: h.Layout.MainConf(), data: d.replace(conf, nginx.WebUser)})
		user.to = nginx.WebUser
	}
	var php []phpChange
	for _, p := range h.PHP {
		php = append(php, phpChange{p.Ver, change{path: h.iniPath(p)}})
	}
	if err := h.apply(ctx, ngx, php, user); err != nil {
		return err
	}
	if err := os.Remove(sys.NewRoot(h.Root).Path(Fail2banJail)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RiskyLinks lists the symlinks under SitesRoot whose owner differs from their
// target's, which nginx stops serving once isolation is enabled.
func (h Host) RiskyLinks() ([]string, error) {
	// The trailing separator makes WalkDir enter a root that is itself a link.
	dir := sys.NewRoot(h.Root).Path(h.SitesRoot) + string(filepath.Separator)
	var risky []string
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		// Live sites delete files while we walk.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || e.Type()&fs.ModeSymlink == 0 {
			return err
		}
		link, err := os.Lstat(path)
		if err != nil {
			return ignoreBroken(err)
		}
		target, err := os.Stat(path)
		if err != nil {
			return ignoreBroken(err)
		}
		if owner(link) != owner(target) {
			risky = append(risky, path)
		}
		return nil
	})
	return risky, err
}

// ignoreBroken drops the errors of a link that nginx could not serve anyway.
func ignoreBroken(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	return err
}

func owner(fi fs.FileInfo) uint32 { return fi.Sys().(*syscall.Stat_t).Uid }

func (h Host) dropInPath() string { return filepath.Join(h.Layout.VhostDir(), dropInName) }

func (h Host) iniPath(p state.PHP) string {
	dir := p.IniDir
	if h.Root == "" || !strings.HasPrefix(dir, h.Root+string(filepath.Separator)) {
		dir = sys.NewRoot(h.Root).Path(dir)
	}
	return filepath.Join(dir, opcacheName)
}

func (h Host) makeACME(ctx context.Context) error {
	dir := sys.NewRoot(h.Root).Path(ACMERoot)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	if h.Labels != nil {
		return h.Labels.SELinuxPath(ctx, dir, "httpd_sys_content_t")
	}
	return nil
}

func (h Host) makeHome(ctx context.Context) error {
	home := Home(h.Root)
	if err := os.Mkdir(home, 0o711); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(home)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", home)
	}
	if err := sys.Chown(ctx, h.Runner, home, "root", "root"); err != nil {
		return err
	}
	if err := os.Chmod(home, 0o711); err != nil { // Mkdir is subject to the umask
		return err
	}
	if h.Labels == nil {
		return nil
	}
	// nginx may read what is below; each site labels its own tree on top.
	return h.Labels.SELinuxPath(ctx, home, "httpd_sys_content_t")
}

// change is the wanted content of a file; nil data means it must not exist.
type change struct {
	path string
	data []byte
}

type phpChange struct {
	ver string
	change
}

func (c change) needed() (bool, error) {
	old, err := os.ReadFile(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return c.data != nil, nil
	}
	if err != nil {
		return false, err
	}
	return c.data == nil || !bytes.Equal(old, c.data), nil
}

func (c change) write() error {
	if c.data == nil {
		return os.Remove(c.path)
	}
	mode := fs.FileMode(0o644)
	if fi, err := os.Stat(c.path); err == nil {
		mode = fi.Mode().Perm()
	}
	return sys.WriteFile(c.path, c.data, mode)
}

// nginxUser is who the workers run as before and after a change. An empty name
// is unknown.
type nginxUser struct {
	from, to string
	reload   bool // reload nginx even if none of its files change
}

// chownTemp gives nginx's temp directories to user. nginx does that itself for
// the top directories only, and the new workers cannot enter the 0700
// directories below them.
func (h Host) chownTemp(ctx context.Context, user string) error {
	if user == "" {
		return nil
	}
	var errs []error
	for _, name := range nginxTemp {
		dir := sys.NewRoot(h.Root).Path("var/cache/nginx/" + name)
		if fi, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir() {
			continue
		} else if err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, sys.ChownR(ctx, h.Runner, dir, user, ""))
	}
	return errors.Join(errs...)
}

// apply makes the changes in one transaction: all are validated before any
// service is touched, and nginx is reloaded last, so a failure anywhere can
// put every file back.
func (h Host) apply(ctx context.Context, ngx []change, php []phpChange, user nginxUser) error {
	var changes []change
	var targets, vers, nginxTarget []string
	if user.reload {
		nginxTarget = []string{"nginx"}
	}
	for _, c := range ngx {
		needed, err := c.needed()
		if err != nil {
			return err
		}
		if needed {
			changes = append(changes, c)
			nginxTarget = []string{"nginx"}
		}
	}
	targets = append(targets, nginxTarget...)
	for _, p := range php {
		needed, err := p.needed()
		if err != nil {
			return err
		}
		if needed {
			changes = append(changes, p.change)
			targets = append(targets, "php-fpm:"+p.ver)
			vers = append(vers, p.ver)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	files := make([]string, len(changes))
	for i, c := range changes {
		files[i] = c.path
	}
	if err := h.Txn.Begin(files...); err != nil {
		return err
	}
	for _, c := range changes {
		if err := c.write(); err != nil {
			return errors.Join(err, h.Txn.Rollback())
		}
	}
	// Needed after any failure from here on, as even "nginx -t" chowns the top
	// temp directories to the configured user.
	chownBack := func() error {
		if nginxTarget == nil {
			return nil
		}
		return h.chownTemp(context.WithoutCancel(ctx), user.from)
	}
	if err := h.Txn.Check(ctx, targets...); err != nil {
		return errors.Join(err, chownBack())
	}
	for i, ver := range vers {
		if err := h.restartPHP(ctx, ver); err != nil {
			return errors.Join(err, h.Txn.Rollback(), chownBack(), h.restartOld(ctx, vers[:i+1]))
		}
	}
	if nginxTarget != nil {
		if err := h.chownTemp(ctx, user.to); err != nil {
			return errors.Join(err, h.Txn.Rollback(), chownBack(), h.restartOld(ctx, vers))
		}
	}
	// Commit rolls back by itself when it fails.
	if err := h.Txn.Commit(ctx, false, nginxTarget...); err != nil {
		return errors.Join(err, chownBack(), h.restartOld(ctx, vers))
	}
	return nil
}

func (h Host) restartPHP(ctx context.Context, ver string) error {
	_, err := h.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"restart", h.PHPService(ver)}})
	return err
}

// restartOld brings services back on the restored files, even when the failure
// was the user pressing Ctrl-C.
func (h Host) restartOld(ctx context.Context, vers []string) error {
	var errs []error
	for _, ver := range vers {
		errs = append(errs, h.restartPHP(context.WithoutCancel(ctx), ver))
	}
	return errors.Join(errs...)
}

// userDirective is the main-context "user" directive of an nginx.conf.
type userDirective struct {
	name       string
	start, end int // its arguments
}

func (d userDirective) replace(conf []byte, name string) []byte {
	return []byte(string(conf[:d.start]) + name + string(conf[d.end:]))
}

// findUser reads enough of the nginx syntax to skip comments, quoted strings
// and blocks.
func findUser(conf []byte) (userDirective, bool) {
	type word struct{ start, end int }
	var words []word
	depth := 0
	for i := 0; i < len(conf); {
		switch c := conf[i]; c {
		case ' ', '\t', '\r', '\n':
			i++
		case '#':
			for i < len(conf) && conf[i] != '\n' {
				i++
			}
		case '{', '}', ';':
			if c == ';' && depth == 0 && len(words) > 1 && string(conf[words[0].start:words[0].end]) == "user" {
				name := string(conf[words[1].start:words[1].end])
				return userDirective{strings.Trim(name, `"'`), words[1].start, words[len(words)-1].end}, true
			}
			switch c {
			case '{':
				depth++
			case '}':
				depth--
			}
			words = words[:0]
			i++
		default:
			start := i
			var quote byte
			if c == '"' || c == '\'' {
				quote = c
				i++
			}
			for i < len(conf) {
				if conf[i] == '\\' {
					i += 2
					continue
				}
				if quote == 0 && strings.IndexByte(" \t\r\n;{", conf[i]) >= 0 {
					break
				}
				i++
				if quote != 0 && conf[i-1] == quote {
					break
				}
			}
			i = min(i, len(conf))
			words = append(words, word{start, i})
		}
	}
	return userDirective{}, false
}
