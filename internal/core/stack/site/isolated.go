//lint:file-ignore ST1005 error texts are shown to the admin as sentences

package site

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/sys"
)

// pmaIsolatedRefusal explains why an isolated site gets no /pma: its code
// would share phpMyAdmin's origin and could act in a logged-in session.
const pmaIsolatedRefusal = "--pma cannot be used with --isolated: phpMyAdmin under the site's domain shares its origin with the site's own code, which could then read and drive a logged-in phpMyAdmin session. Reach phpMyAdmin through an ordinary site instead."

// siteIniKeys are the settings a site's conf.d/php.ini may change. Anything
// else, open_basedir above all, would undo the isolation.
var siteIniKeys = []string{
	"memory_limit", "upload_max_filesize", "post_max_size", "max_execution_time",
	"max_input_time", "max_input_vars", "display_errors", "date.timezone",
}

// A value is written into the pool file, so it must not be able to end the
// line or start a comment.
var siteIniValueRe = regexp.MustCompile(`^[A-Za-z0-9_/+.-]{1,64}$`)

const siteIniStarter = `; PHP settings of this site. Only these keys are read, and they are applied
; with 'meow site fix':
;   memory_limit, upload_max_filesize, post_max_size, max_execution_time,
;   max_input_time, max_input_vars, display_errors, date.timezone
;
; memory_limit = 256M
; upload_max_filesize = 64M
; post_max_size = 64M
`

// ParseSiteIni reads the allowed settings from a site's php.ini. ignored holds
// every other line that is not blank or a comment. A key set twice keeps the
// last value, as in PHP.
func ParseSiteIni(b []byte) (pairs []PoolIni, ignored []string) {
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == ';' || line[0] == '#' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if v, quoted := strings.CutPrefix(value, `"`); quoted {
			if v, closed := strings.CutSuffix(v, `"`); closed {
				value = v
			}
		}
		if !ok || !slices.Contains(siteIniKeys, key) || !siteIniValueRe.MatchString(value) {
			ignored = append(ignored, line)
			continue
		}
		if i := slices.IndexFunc(pairs, func(p PoolIni) bool { return p.Key == key }); i >= 0 {
			pairs[i].Value = value
		} else {
			pairs = append(pairs, PoolIni{Key: key, Value: value})
		}
	}
	return pairs, ignored
}

// Provisioner returns the isolation provisioner configured for this manager.
func (m *Manager) Provisioner() isolation.Provisioner {
	var labels isolation.Labeler
	if m.Distro != nil {
		labels = m.Distro
	}
	return isolation.Provisioner{Runner: m.runner(), Root: m.State.Root, Labels: labels, Lookup: m.Lookup, Pools: m.isolatedPools}
}

func (m *Manager) provisioner() isolation.Provisioner {
	return m.Provisioner()
}

func (m *Manager) accounts() isolation.Accounts {
	if m.Accounts != nil {
		return m.Accounts
	}
	return m.Provisioner()
}

// Prepare creates a site's account, folder tree, starter conf.d/php.ini, and
// logrotate configuration, then activates the registry entry. It leaves no
// vhost or PHP pool behind.
func (m *Manager) Prepare(ctx context.Context, domain, wantUser string) (isolation.Entry, isolation.Paths, error) {
	if m.Isolation == nil || !m.Isolation.Enabled() {
		return isolation.Entry{}, isolation.Paths{}, errors.New("Run 'sudo meow isolation enable' first.")
	}
	if err := isolation.CheckHardlinks(m.State.Root); err != nil {
		return isolation.Entry{}, isolation.Paths{}, err
	}
	prov := m.Provisioner()
	acc := m.accounts()
	e, paths, err := acc.Provision(ctx, domain, wantUser)
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, err
	}
	undo := func(cause error) (isolation.Entry, isolation.Paths, error) {
		uCtx := context.WithoutCancel(ctx)
		return isolation.Entry{}, isolation.Paths{}, errors.Join(
			cause,
			removeIfExists(m.rotateFile(domain)),
			isolation.EmptyDir(paths.Code),
			acc.Remove(uCtx, domain),
		)
	}
	if err := ensureSiteIni(paths.PHPIni); err != nil {
		return undo(err)
	}
	if err := prov.Repair(ctx, domain); err != nil {
		return undo(err)
	}
	rotate := m.rotateFile(domain)
	if err := os.MkdirAll(filepath.Dir(rotate), 0o755); err != nil {
		return undo(err)
	}
	if err := sys.WriteFile(rotate, []byte(LogrotateConf(paths, e.User)), 0o644); err != nil {
		return undo(err)
	}
	if err := prov.Activate(domain); err != nil {
		return undo(err)
	}
	e.State = isolation.StateActive
	return e, paths, nil
}

// Release removes a site's PHP pools, vhost (if ours), logrotate config, cron
// files, and account. It works with no vhost and returns nil for an unknown
// domain.
func (m *Manager) Release(ctx context.Context, domain string) error {
	e, ok, err := isolation.RegistryAt(m.State.Root).Get(domain)
	if err != nil || !ok {
		return err
	}
	return m.removeIsolated(ctx, e)
}

func ensureSiteIni(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return sys.WriteFile(path, []byte(siteIniStarter), 0o640)
	} else {
		return err
	}
}

// isolatedPools lists the pool files of the isolated site domain that exist,
// in the installed PHP versions and in any left by a version removed with
// --force: nothing runs those, but installing the version again would.
func (m *Manager) isolatedPools(domain string) ([]string, error) {
	var files []string
	for _, p := range m.Env.PHP {
		pool := m.isolatedPoolFile(p.Ver, domain)
		if _, err := os.Lstat(pool); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		files = append(files, pool)
	}
	for _, dir := range []string{"etc/php/*/fpm/pool.d", "etc/opt/remi/php*/php-fpm.d"} {
		left, err := filepath.Glob(sys.NewRoot(m.State.Root).Path(dir + "/meow-" + domain + ".conf"))
		if err != nil {
			return nil, err
		}
		for _, pool := range left {
			if !slices.Contains(files, pool) {
				files = append(files, pool)
			}
		}
	}
	return files, nil
}

// addIsolated creates a site with its own account and folder tree. A failure
// after the account exists removes it again, with the files this run put in
// public_html, so the same command can be run again.
func (m *Manager) addIsolated(ctx context.Context, opts AddOptions, domain, siteType, phpv, conf string) (AddResult, error) {
	if m.Isolation == nil || !m.Isolation.Enabled() {
		return AddResult{}, errors.New("Run 'sudo meow isolation enable' first.")
	}
	if m.Txn == nil {
		return AddResult{}, errors.New("transaction manager is required")
	}
	paths, err := isolation.PathsFor(m.State.Root, domain)
	if err != nil {
		return AddResult{}, err
	}
	docroot := paths.Code
	if siteType == "laravel" {
		docroot = filepath.Join(paths.Code, "public")
	}
	s := Site{Domain: domain, Base: paths.Code, DocRoot: docroot, PHP: phpv}
	// An ordinary site named meow-<domain> has the same pool file and section.
	for _, p := range m.Env.PHP {
		pool := m.isolatedPoolFile(p.Ver, domain)
		if _, err := os.Lstat(pool); err == nil {
			return AddResult{}, fmt.Errorf("%s already exists and is the PHP pool of another site; %s cannot be isolated under this name.", pool, domain)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return AddResult{}, err
		}
	}
	// Removing a site meow-<domain>, static or the panel's, deletes that pool
	// file in every PHP version.
	other := m.Layout.Vhost("meow-" + domain)
	if _, err := os.Lstat(other); err == nil {
		return AddResult{}, fmt.Errorf("%s already exists, and removing that site would delete the PHP pool of %s; %s cannot be isolated under this name.", other, domain, domain)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return AddResult{}, err
	}
	if m.drySkip(fmt.Sprintf("isolated site %s: type=%s php=%s db=%v pma=%v -> %s, %s", domain, siteType, phpv, opts.DB, opts.PMA, docroot, conf)) {
		return AddResult{Site: s, Vhost: conf}, nil
	}

	// Checked by enable, but the setting can change since, and the layout is
	// applied with chown -R.
	if err := isolation.CheckHardlinks(m.State.Root); err != nil {
		return AddResult{}, err
	}
	m.title("Site " + domain)
	if siteType != "static" && slices.Contains(m.Isolation.APCu(), phpv) {
		m.warn("%s", isolation.APCuWarning([]string{phpv}))
	}
	if siteType != "static" {
		// A PHP version installed after "isolation enable" lacks it.
		if err := m.Isolation.EnsureOPcache(ctx, phpv); err != nil {
			return AddResult{}, err
		}
	}
	prov := m.provisioner()
	acc := m.accounts()
	e, _, err := acc.Provision(ctx, domain, opts.User)
	if err != nil {
		return AddResult{}, err
	}
	s.User = e.User
	if err := m.fillIsolated(ctx, opts, prov, e, paths, &s, siteType, conf); err != nil {
		// Provision left public_html empty, so all that is in it now is ours.
		// Still undo when the failure is the user pressing Ctrl-C.
		undo := context.WithoutCancel(ctx)
		// Code the AppHook ran may still be running, which userdel refuses.
		err = errors.Join(err, prov.KillProcesses(undo, domain))
		// A scheduler cron the AppHook wrote names the user and the files
		// that go now.
		cron, cronErr := m.siteCron(paths, domain)
		err = errors.Join(err, cronErr, removeIfExists(cron))
		var kept *poolKeptError
		if errors.As(err, &kept) {
			// A pool whose user is gone stops every site on its PHP version.
			return AddResult{}, errors.Join(err, isolation.EmptyDir(paths.Code))
		}
		// A killed run may have left a logrotate file, which the rollback put
		// back and which must not outlive the user it names.
		return AddResult{}, errors.Join(err, removeIfExists(m.rotateFile(domain)), isolation.EmptyDir(paths.Code), acc.Remove(undo, domain))
	}
	m.summary(s, siteType, opts.PMA)
	return AddResult{Site: s, Vhost: conf}, nil
}

// fillIsolated is everything after Provision. It leaves no vhost or pool
// behind when it fails.
func (m *Manager) fillIsolated(ctx context.Context, opts AddOptions, prov isolation.Provisioner, e isolation.Entry, paths isolation.Paths, s *Site, siteType, conf string) error {
	if opts.DB {
		if err := m.provisionDB(ctx, s); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(s.DocRoot, 0o750); err != nil {
		return err
	}
	if err := writeContent(ctx, opts.AppHook, *s, siteType); err != nil {
		return err
	}
	// The AppHook may have run packages' code as the user. None of it may stay
	// to change the files root works on next.
	if opts.AppHook != nil {
		if err := prov.KillProcesses(ctx, s.Domain); err != nil {
			return err
		}
	}
	// Settings an earlier site of this domain left are kept.
	if err := ensureSiteIni(paths.PHPIni); err != nil {
		return err
	}
	// The files written above are root's until now.
	if err := prov.Repair(ctx, s.Domain); err != nil {
		return err
	}
	if err := m.PHPCfg.EnsureSnippet(m.defaultPHP()); err != nil {
		return err
	}
	pmaLine, err := m.pmaLine(opts.PMA, s.PHP)
	if err != nil {
		return err
	}

	var sock, poolFile, poolBody string
	targets := []string{"nginx"}
	if siteType != "static" {
		sock = m.isolatedSock(s.PHP, e.ID)
		poolFile = m.isolatedPoolFile(s.PHP, s.Domain)
		poolBody, err = m.isolatedPool(e, paths, sock)
		if err != nil {
			return err
		}
		targets = []string{"php-fpm:" + s.PHP, "nginx"}
	}
	body, err := m.renderVhost(siteType, s.Domain, s.DocRoot, sock, pmaLine,
		filepath.Join(paths.NginxLogs, "access.log"), filepath.Join(paths.NginxLogs, "error.log"),
		"    include "+paths.NginxConf+"/*.conf;\n")
	if err != nil {
		return err
	}

	rotate := m.rotateFile(s.Domain)
	if err := os.MkdirAll(filepath.Dir(rotate), 0o755); err != nil {
		return err
	}
	files := []string{conf, rotate}
	if poolFile != "" {
		if err := os.MkdirAll(filepath.Dir(poolFile), 0o755); err != nil {
			return err
		}
		files = []string{poolFile, conf, rotate}
	}
	if err := m.Txn.Begin(files...); err != nil {
		return err
	}
	if poolFile != "" {
		if err := sys.WriteFile(poolFile, []byte(poolBody), 0o644); err != nil {
			return errors.Join(err, m.Txn.Rollback())
		}
		m.ok("Wrote " + poolFile)
	}
	if err := m.vhosts().Write(s.Domain, siteType, s.PHP, s.Base, body); err != nil {
		return errors.Join(err, m.Txn.Rollback())
	}
	m.ok("Wrote " + conf)
	if err := sys.WriteFile(rotate, []byte(LogrotateConf(paths, e.User)), 0o644); err != nil {
		return errors.Join(err, m.Txn.Rollback())
	}
	m.ok("Wrote " + rotate)
	// Commit puts the files back by itself when it fails.
	if err := m.Txn.Commit(ctx, false, targets...); err != nil {
		return err
	}
	if err := prov.Activate(s.Domain); err != nil {
		dropErr := m.dropConfigs(context.WithoutCancel(ctx), poolFile, conf, targets)
		if _, statErr := os.Lstat(poolFile); poolFile != "" && statErr == nil {
			return &poolKeptError{pool: poolFile, user: e.User, err: errors.Join(err, dropErr)}
		}
		return errors.Join(err, dropErr)
	}
	// fail2ban looks for new log files only when it reloads. The site works
	// without it, and it may not be running.
	if _, err := os.Stat(sys.NewRoot(m.State.Root).Path(isolation.Fail2banJail)); err == nil {
		_, _ = m.runner().Run(ctx, sys.Cmd{Name: "fail2ban-client", Args: []string{"reload"}})
	}
	return nil
}

// IsolatedPoolFile returns the PHP-FPM pool config path for an isolated site.
func IsolatedPoolFile(poolDir, domain string) string {
	return filepath.Join(poolDir, "meow-"+domain+".conf")
}

// IsolatedSock returns the PHP-FPM socket path for an isolated site.
func IsolatedSock(sockDir, ver, id string) string {
	return filepath.Join(sockDir, "meow-"+id+"-"+strings.ReplaceAll(ver, ".", "")+".sock")
}

func (m *Manager) isolatedPoolFile(ver, domain string) string {
	return IsolatedPoolFile(m.poolDir(ver), domain)
}

func (m *Manager) isolatedSock(ver, id string) string {
	return IsolatedSock(m.sockDir(ver), ver, id)
}

func (m *Manager) rotateFile(domain string) string {
	return sys.NewRoot(m.State.Root).Path("etc/logrotate.d/meow-" + domain)
}

// siteCron is the scheduler cron file of the site, or "" if it has none.
// Domains that differ only in dots and dashes share the file name, so it is
// only this site's if it runs in its tree.
func (m *Manager) siteCron(paths isolation.Paths, domain string) (string, error) {
	cron := sys.NewRoot(m.State.Root).Path("etc/cron.d/meow-lemp-" + strings.ReplaceAll(domain, ".", "-"))
	b, err := os.ReadFile(cron)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil || !strings.Contains(string(b), paths.Base+"/") {
		return "", err
	}
	return cron, nil
}

// LogrotateConf rotates the logs of a site. The site can write to its PHP log
// directory, so logrotate must work there as that user, never as root.
func LogrotateConf(paths isolation.Paths, user string) string {
	const common = `    daily
    rotate 14
    compress
    delaycompress
    missingok
    notifempty
`
	return "# Managed by meow-lemp\n" +
		paths.NginxLogs + "/*.log {\n" + common + `    sharedscripts
    postrotate
        [ ! -f /run/nginx.pid ] || kill -USR1 "$(cat /run/nginx.pid)"
    endscript
}

` + paths.PHPLogs + "/*.log {\n    su " + user + " " + user + "\n" + common + "}\n"
}

// isolatedSite returns the entry of domain if the site of that name is the
// isolated one. An interrupted add leaves an entry behind, and an ordinary site
// may have been added under the name since.
func (m *Manager) isolatedSite(domain string) (isolation.Entry, bool, error) {
	return IsolatedSite(m.State.Root, m.vhosts(), domain)
}

// IsolatedSite is Manager.isolatedSite for callers that have only the host
// root and the vhosts.
func IsolatedSite(root string, vh Vhosts, domain string) (isolation.Entry, bool, error) {
	e, ok, err := isolation.RegistryAt(root).Get(domain)
	if err != nil || !ok {
		return isolation.Entry{}, false, err
	}
	if e.State != isolation.StateActive && vh.IsOurs(domain) {
		paths, err := isolation.PathsFor(root, domain)
		if err != nil {
			return isolation.Entry{}, false, err
		}
		if base, err := vh.Get(domain, "root"); err != nil || base != paths.Code {
			return isolation.Entry{}, false, err
		}
	}
	return e, true, nil
}

// removeIsolated takes out everything that names the site's user and only then
// the account: a PHP pool of a missing user stops every site on its version.
func (m *Manager) removeIsolated(ctx context.Context, e isolation.Entry) error {
	if m.Txn == nil {
		return errors.New("transaction manager is required")
	}
	paths, err := isolation.PathsFor(m.State.Root, e.Domain)
	if err != nil {
		return err
	}
	files, err := m.isolatedPools(e.Domain)
	if err != nil {
		return err
	}
	var targets []string
	for _, p := range m.Env.PHP {
		if slices.Contains(files, m.isolatedPoolFile(p.Ver, e.Domain)) {
			targets = append(targets, "php-fpm:"+p.Ver)
		}
	}
	targets = append(targets, "nginx")
	conf := m.Layout.Vhost(e.Domain)
	if m.vhosts().IsOurs(e.Domain) {
		files = append(files, conf)
	} else if _, err := os.Lstat(conf); err == nil {
		m.warn("%s is not a meow-lemp vhost; it is kept", conf)
	}
	files = append(files, m.rotateFile(e.Domain))
	cron, err := m.siteCron(paths, e.Domain)
	if err != nil {
		return err
	}
	if cron != "" {
		files = append(files, cron)
	}
	panelCron := sys.NewRoot(m.State.Root).Path("etc/cron.d/lemp-" + strings.ReplaceAll(e.Domain, ".", "_"))
	files = append(files, panelCron)

	if err := m.Txn.Begin(files...); err != nil {
		return err
	}
	for _, f := range files {
		if err := removeIfExists(f); err != nil {
			return errors.Join(err, m.Txn.Rollback())
		}
	}
	if err := m.Txn.Commit(ctx, false, targets...); err != nil {
		return err
	}
	if err := m.accounts().Remove(ctx, e.Domain); err != nil {
		// A process of the user may not have gone yet.
		return fmt.Errorf("%w\n%s is no longer served, but user %s is not removed yet; run 'meow site remove %s' again.", err, e.Domain, e.User, e.Domain)
	}
	m.ok(fmt.Sprintf("Removed %s. Files remain in %s", e.Domain, paths.Base))
	return nil
}

// fixIsolated re-applies the layout of a site and renders its pool again, which
// picks up conf.d/php.ini. It must not use FixPermissions, which would give the
// files to root and the shared web group.
func (m *Manager) fixIsolated(ctx context.Context, site Entry) error {
	e, ok, err := m.isolatedSite(site.Domain)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s is not an isolated site", site.Domain)
	}
	if err := isolation.CheckHardlinks(m.State.Root); err != nil {
		return err
	}
	if err := m.provisioner().Repair(ctx, e.Domain); err != nil {
		return err
	}
	if site.Type == "static" {
		return nil
	}
	if !m.hasPHP(site.PHP) {
		return fmt.Errorf("%s: PHP %s is not installed.", e.Domain, site.PHP)
	}
	if m.Txn == nil {
		return errors.New("transaction manager is required")
	}
	paths, err := isolation.PathsFor(m.State.Root, e.Domain)
	if err != nil {
		return err
	}
	body, err := m.isolatedPool(e, paths, m.isolatedSock(site.PHP, e.ID))
	if err != nil {
		return err
	}
	pool := m.isolatedPoolFile(site.PHP, e.Domain)
	if err := m.Txn.Begin(pool); err != nil {
		return err
	}
	if err := sys.WriteFile(pool, []byte(body), 0o644); err != nil {
		return errors.Join(err, m.Txn.Rollback())
	}
	return m.Txn.Commit(ctx, false, "php-fpm:"+site.PHP)
}

// poolKeptError is a failure that left the site's pool behind, so its account
// must stay.
type poolKeptError struct {
	pool, user string
	err        error
}

func (e *poolKeptError) Error() string {
	return fmt.Sprintf("%v\n%s could not be deleted, so user %s is kept; delete the file, then run the command again.", e.err, e.pool, e.user)
}

func (e *poolKeptError) Unwrap() error { return e.err }

// IsolatedPoolConfig returns the base PoolConfig for an isolated site.
func IsolatedPoolConfig(e isolation.Entry, p isolation.Paths, sock string) PoolConfig {
	return PoolConfig{
		Domain:      e.Domain,
		Name:        "meow-" + e.Domain,
		User:        e.User,
		ListenGroup: isolation.WebUser,
		Sock:        sock,
		PM:          "ondemand",
		MaxChildren: 5,
		OpenBasedir: p.Code + "/:" + p.Tmp + "/:" + p.Sessions + "/",
		SessionDir:  p.Sessions,
		TmpDir:      p.Tmp,
		ErrorLog:    filepath.Join(p.PHPLogs, "error.log"),
		AdminIni:    []PoolIni{{Key: "session.gc_probability", Value: "1"}},
	}
}

// isolatedPool renders the pool of e. PHP may only open the site's own tree,
// and keeps its temp files, sessions and errors there.
func (m *Manager) isolatedPool(e isolation.Entry, paths isolation.Paths, sock string) (string, error) {
	b, err := os.ReadFile(paths.PHPIni)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	pairs, ignored := ParseSiteIni(b)
	for _, line := range ignored {
		m.warn("%s: ignored %q", paths.PHPIni, line)
	}
	cfg := IsolatedPoolConfig(e, paths, sock)
	// Debian's cron cleans only its own session directory.
	cfg.AdminIni = append(cfg.AdminIni, pairs...)
	return RenderPool(cfg), nil
}

// dropConfigs deletes the committed vhost and pool ("" = none) and reloads
// targets. They are deleted outside the transaction: a check that fails on
// someone else's config must not put them back.
func (m *Manager) dropConfigs(ctx context.Context, poolFile, conf string, targets []string) error {
	var errs []error
	for _, f := range []string{poolFile, conf} {
		if f != "" {
			errs = append(errs, removeIfExists(f))
		}
	}
	// With no files snapshotted, a failed check has nothing to roll back.
	if err := m.Txn.Begin(); err != nil {
		return errors.Join(append(errs, err)...)
	}
	return errors.Join(append(errs, m.Txn.Commit(ctx, false, targets...))...)
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
