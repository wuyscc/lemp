//lint:file-ignore ST1005 error texts are shown to the admin as sentences

package site

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/siteschedule"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
)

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

func (m *Manager) accounts() isolation.Accounts {
	if m.Accounts != nil {
		return m.Accounts
	}
	return m.Provisioner()
}

// isolatedCreation owns the provisioned account until the site becomes active.
type isolatedCreation struct {
	entry     isolation.Entry
	paths     isolation.Paths
	accounts  isolation.Accounts
	local     isolation.Provisioner
	logrotate string
}

func (m *Manager) requireIsolation() error {
	if m.Isolation == nil || !m.Isolation.Enabled() {
		return errors.New("Run 'sudo meow install' first.")
	}
	return nil
}

func (m *Manager) provisionSite(ctx context.Context, domain, user, key string) (isolatedCreation, error) {
	accounts := m.accounts()
	entry, paths, err := accounts.ProvisionForCreation(ctx, domain, user, key)
	if err != nil {
		return isolatedCreation{}, err
	}
	return isolatedCreation{
		entry: entry, paths: paths, accounts: accounts, local: m.Provisioner(),
		logrotate: m.rotateFile(domain),
	}, nil
}

func (c *isolatedCreation) repair(ctx context.Context) error {
	if err := ensureSiteIni(c.paths.PHPIni); err != nil {
		return err
	}
	return c.local.Repair(ctx, c.entry.Domain)
}

func (c *isolatedCreation) logrotateStep() (txn.Step, error) {
	dir := filepath.Dir(c.logrotate)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return txn.RootPut(dir, filepath.Base(c.logrotate), LogrotateConf(c.paths, c.entry.User), 0o644, -1), nil
}

func (c *isolatedCreation) activate() error {
	if err := c.local.Activate(c.entry.Domain); err != nil {
		return err
	}
	c.entry.State = isolation.StateActive
	return nil
}

func (c *isolatedCreation) abort(ctx context.Context, cause error) error {
	return errors.Join(cause, c.accounts.Retire(context.WithoutCancel(ctx), c.entry.Domain, c.entry.ID, false))
}

// Prepare creates a site's account, folder tree, starter conf.d/php.ini, and
// logrotate configuration, then activates the registry entry. It leaves no
// vhost or PHP pool behind.
func (m *Manager) Prepare(ctx context.Context, domain, wantUser string) (isolation.Entry, isolation.Paths, error) {
	entry, paths, _, err := m.PrepareForCreation(ctx, domain, wantUser, "")
	return entry, paths, err
}

// PrepareForCreation also reports whether an earlier call prepared this account.
func (m *Manager) PrepareForCreation(ctx context.Context, domain, wantUser, key string) (isolation.Entry, isolation.Paths, bool, error) {
	if err := m.requireIsolation(); err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, err
	}
	if err := isolation.CheckHardlinks(m.State.Root); err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, err
	}
	lockCtx, unlock, err := isolation.LockLifecycle(ctx, m.State.Root, domain)
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, err
	}
	defer unlock()
	ctx = lockCtx
	creation, err := m.provisionSite(ctx, domain, wantUser, key)
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, err
	}
	if creation.entry.State == isolation.StateActive {
		return creation.entry, creation.paths, true, nil
	}
	if err := creation.repair(ctx); err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, creation.abort(ctx, err)
	}
	writeLogrotate, err := creation.logrotateStep()
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, creation.abort(ctx, err)
	}
	undo, _, err := writeLogrotate()
	if err != nil {
		return isolation.Entry{}, isolation.Paths{}, false, creation.abort(ctx, err)
	}
	if err := creation.activate(); err != nil {
		if undo != nil {
			err = errors.Join(err, undo())
		}
		return isolation.Entry{}, isolation.Paths{}, false, creation.abort(ctx, err)
	}
	return creation.entry, creation.paths, false, nil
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

// add creates a site with its own account and folder tree. A failure
// after the account exists removes it again, with the files this run put in
// public_html, so the same command can be run again.
func (m *Manager) add(ctx context.Context, opts AddOptions, domain, siteType, phpv, conf string) (AddResult, error) {
	if err := m.requireIsolation(); err != nil {
		return AddResult{}, err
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
	if m.drySkip(fmt.Sprintf("site %s: type=%s php=%s db=%v -> %s, %s", domain, siteType, phpv, opts.DB, docroot, conf)) {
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
	creation, err := m.provisionSite(ctx, domain, opts.User, opts.PanelCreationKey)
	if err != nil {
		return AddResult{}, err
	}
	s.User = creation.entry.User
	if err := m.fill(ctx, opts, &creation, &s, siteType, conf); err != nil {
		// Provision left public_html empty, so all that is in it now is ours.
		// Still undo when the failure is the user pressing Ctrl-C.
		undo := context.WithoutCancel(ctx)
		// Code the AppHook ran may still be running, which userdel refuses.
		err = errors.Join(err, creation.local.KillProcesses(undo, domain))
		// A scheduler cron the AppHook wrote names the user and the files
		// that go now.
		err = errors.Join(err, siteschedule.At(m.State.Root).RemoveLaravel(domain, paths.Code))
		var kept *poolKeptError
		if errors.As(err, &kept) {
			// A pool whose user is gone stops every site on its PHP version.
			return AddResult{}, errors.Join(err, isolation.EmptyDir(paths.Code))
		}
		// A killed run may have left a logrotate file, which the rollback put
		// back and which must not outlive the user it names.
		err = errors.Join(err, removeIfExists(creation.logrotate), isolation.EmptyDir(paths.Code))
		abortErr := creation.abort(undo, nil)
		if abortErr == nil && s.DBCredentialKey != "" {
			// Keep the database if serving rollback left the site reachable.
			_, vhostErr := os.Lstat(conf)
			_, poolErr := os.Lstat(m.isolatedPoolFile(phpv, domain))
			if errors.Is(vhostErr, fs.ErrNotExist) && errors.Is(poolErr, fs.ErrNotExist) {
				cleanup, cancel := context.WithTimeout(undo, 30*time.Second)
				defer cancel()
				if kept := m.dropDatabase(cleanup, creation.entry).DatabaseKept; kept != nil {
					abortErr = kept
				}
			} else {
				abortErr = errors.New("database kept because serving cleanup could not be verified")
			}
		}
		return AddResult{}, errors.Join(err, abortErr)
	}
	m.summary(s, siteType, false)
	return AddResult{Site: s, Vhost: conf}, nil
}

// fill is everything after Provision. It leaves no vhost or pool
// behind when it fails.
func (m *Manager) fill(ctx context.Context, opts AddOptions, creation *isolatedCreation, s *Site, siteType, conf string) error {
	e, paths := creation.entry, creation.paths
	if opts.DB {
		opts.DBNames.Creation = opts.PanelCreationKey
		if opts.DBNames.Creation == "" {
			opts.DBNames.Creation = e.ID
		}
		if err := m.provisionDB(ctx, s, opts.DBNames); err != nil {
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
		if err := creation.local.KillProcesses(ctx, s.Domain); err != nil {
			return err
		}
	}
	// The files written above are root's until now.
	if err := creation.repair(ctx); err != nil {
		return err
	}
	if err := m.PHPCfg.EnsureSnippet(m.defaultPHP()); err != nil {
		return err
	}

	serving := m.serving(e, paths, siteType, s.PHP)
	var poolFile, poolBody string
	if serving.Sock() != "" {
		poolFile = m.isolatedPoolFile(s.PHP, s.Domain)
		var err error
		poolBody, err = m.isolatedPool(serving, nil)
		if err != nil {
			return err
		}
	}
	vhosts := m.vhosts()
	serving.Names = m.serverNames(ctx, s.Domain, opts.WWW)
	serving.DocRoot = s.DocRoot
	if opts.PanelCreationKey == "" {
		serving.Style = InstallerVhost
	}
	config, err := serving.Vhost()
	if err != nil {
		return err
	}

	writeLogrotate, err := creation.logrotateStep()
	if err != nil {
		return err
	}
	var change ServingChange
	if poolFile != "" {
		dir := filepath.Dir(poolFile)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		change.Pool = ServingPoolChange{
			Version: s.PHP,
			Edit:    m.reportWrite(poolFile, txn.RootWrite(dir, filepath.Base(poolFile), poolBody, 0o644)),
		}
	}
	if err := os.MkdirAll(vhosts.Dir, 0o755); err != nil {
		return err
	}
	vhost := txn.RootWrite(vhosts.Dir, filepath.Base(conf), config, 0o644)
	change.Nginx = []txn.Step{
		m.reportWrite(conf, vhost),
		m.reportWrite(creation.logrotate, writeLogrotate),
	}
	if err := change.Apply(ctx, m.Txn); err != nil {
		return err
	}
	if err := creation.activate(); err != nil {
		_, targets := change.stepsAndTargets()
		dropErr := m.dropConfigs(context.WithoutCancel(ctx), poolFile, conf, targets)
		if _, statErr := os.Lstat(poolFile); poolFile != "" && statErr == nil {
			return &poolKeptError{pool: poolFile, user: e.User, err: errors.Join(err, dropErr)}
		}
		return errors.Join(err, dropErr)
	}
	m.reloadSiteJails(ctx)
	return nil
}

// Fail2ban expands log path globs when it reloads. Site lifecycle operations
// can succeed even when Fail2ban is stopped.
func (m *Manager) reloadSiteJails(ctx context.Context) {
	if _, err := os.Stat(sys.NewRoot(m.State.Root).Path(isolation.Fail2banJail)); err == nil {
		_, _ = m.runner().Run(ctx, sys.Cmd{Name: "fail2ban-client", Args: []string{"reload"}})
	}
}

func (m *Manager) reportWrite(path string, edit txn.Step) txn.Step {
	return func() (func() error, bool, error) {
		undo, changed, err := edit()
		if changed && err == nil {
			m.ok("Wrote " + path)
		}
		return undo, changed, err
	}
}

// PoolName is the PHP-FPM pool file name of an isolated site, in its PHP
// version's pool directory.
func PoolName(domain string) string { return "meow-" + domain + ".conf" }

// IsolatedPoolFile returns the PHP-FPM pool config path for an isolated site.
func IsolatedPoolFile(poolDir, domain string) string {
	return filepath.Join(poolDir, PoolName(domain))
}

// IsolatedSock returns the PHP-FPM socket path for an isolated site.
func IsolatedSock(sockDir, ver, id string) string {
	return filepath.Join(sockDir, "meow-"+id+"-"+strings.ReplaceAll(ver, ".", "")+".sock")
}

func (m *Manager) isolatedPoolFile(ver, domain string) string {
	return IsolatedPoolFile(m.poolDir(ver), domain)
}

// serving is the CLI's description of an isolated site's serving
// configuration; fill adds what serves the vhost.
func (m *Manager) serving(e isolation.Entry, paths isolation.Paths, siteType, phpVer string) Serving {
	return Serving{Entry: e, Paths: paths, Type: siteType, PHP: phpVer, SockDir: m.sockDir(phpVer), VhostDir: m.Layout.VhostDir()}
}

func (m *Manager) rotateFile(domain string) string {
	return sys.NewRoot(m.State.Root).Path("etc/logrotate.d/meow-" + domain)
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

// Retirement describes the identity and disposition of the isolated site.
type Retirement struct {
	HostID      string // expected generation, when known
	User        string // legacy panel record without a host ID
	CreationKey string // compensates only for this creation attempt
	DeleteFiles bool
	Panel       bool // the panel must be allowed to delete the vhost
	Adopted     bool // the panel record owns an installer vhost
	// DeleteDatabase drops the database and account created with the site
	// once the site is retired. Only ledger-owned objects are dropped.
	DeleteDatabase bool
}

// InvalidRetirementError is a retirement request that breaks the identity
// rules of Retirement.Validate. Message is safe to show to the requester.
type InvalidRetirementError struct{ Message string }

func (e *InvalidRetirementError) Error() string { return e.Message }

// Validate rejects a request that could retire or purge a replacement site
// or compensate for another creation attempt. A creation cleanup names only
// its key; a panel request that deletes files or the database must pin the
// site identity it checked.
func (r Retirement) Validate() error {
	if r.HostID != "" && !isolation.ValidID(r.HostID) {
		return &InvalidRetirementError{"invalid site identity"}
	}
	if r.CreationKey != "" && (!isolation.ValidCreationKey(r.CreationKey) ||
		(r.HostID != "") != r.DeleteDatabase || r.User != "" || r.DeleteFiles || r.Adopted) {
		return &InvalidRetirementError{"invalid creation cleanup"}
	}
	if r.Panel && r.HostID == "" {
		if r.DeleteFiles {
			return &InvalidRetirementError{"file deletion requires a site identity"}
		}
		if r.DeleteDatabase {
			return &InvalidRetirementError{"database deletion requires a site identity"}
		}
	}
	return nil
}

// Retired reports the database part of a retirement. The site is removed
// whatever it says.
type Retired struct {
	// Database is the database and account that were dropped (no password).
	Database *db.Provisioned
	// DatabaseKept is why the drop failed; the objects stay in place.
	DatabaseKept *DatabaseKeptError
	// Notices are what the removal left in place and why (a hand-edited
	// snippet file, a failed sweep of older snippet files); the CLI prints
	// them as warnings.
	Notices []string
}

// DatabaseKeptError is a database drop that failed after the site was
// removed. The removal stands; the database or account may remain.
type DatabaseKeptError struct {
	Domain, Name, User string // Name and User are empty when the lookup failed
	Err                error
}

func (e *DatabaseKeptError) Error() string {
	if e.Name == "" {
		return fmt.Sprintf("%s is removed, but its database was not dropped: %v", e.Domain, e.Err)
	}
	return fmt.Sprintf("%s is removed, but database %s or user %s may be only partly dropped: %v", e.Domain, e.Name, e.User, e.Err)
}

func (e *DatabaseKeptError) Unwrap() error { return e.Err }

// DatabaseCreation is the creation identity a site's database credentials
// are saved under: the panel's creation key, or the registry entry ID for a
// site the CLI created.
func DatabaseCreation(e isolation.Entry) string { return cmp.Or(e.CreationKey, e.ID) }

// LinkedDatabase returns the database and account created with the site,
// without the password. ok is false when the site has none.
func LinkedDatabase(store *secrets.Store, e isolation.Entry) (db.Provisioned, bool, error) {
	if store == nil {
		return db.Provisioned{}, false, nil
	}
	p, ok, err := db.ReadSiteCredentials(store, e.Domain, DatabaseCreation(e))
	p.Pass = ""
	return p, ok, err
}

var ErrSiteIdentityChanged = errors.New("site identity has changed")

// Retire removes serving state and then retires the account. A missing
// registry entry acknowledges a retry after a successful host removal.
func (m *Manager) Retire(ctx context.Context, domain string, opts Retirement) (Retired, error) {
	if err := opts.Validate(); err != nil {
		return Retired{}, err
	}
	reg := isolation.RegistryAt(m.State.Root)
	if _, ok, err := reg.Get(domain); err != nil || !ok {
		return Retired{}, err
	}
	lockCtx, unlock, err := isolation.LockLifecycle(ctx, m.State.Root, domain)
	if err != nil {
		return Retired{}, err
	}
	defer unlock()
	ctx = lockCtx
	entry, ok, err := reg.Get(domain)
	if err != nil || !ok {
		return Retired{}, err
	}
	if opts.CreationKey != "" && entry.CreationKey != opts.CreationKey {
		return Retired{}, nil
	}
	if opts.HostID != "" && entry.ID != opts.HostID ||
		opts.Panel && opts.HostID == "" && opts.User != entry.User {
		return Retired{}, ErrSiteIdentityChanged
	}
	return m.retire(ctx, entry, opts)
}

// retire retires the site and then, when asked, drops its database: a
// failed drop never undoes the removal.
func (m *Manager) retire(ctx context.Context, e isolation.Entry, opts Retirement) (Retired, error) {
	notices, err := m.retireSite(ctx, e, opts)
	if err != nil {
		return Retired{}, err
	}
	retired := Retired{}
	if opts.DeleteDatabase {
		retired = m.dropDatabase(ctx, e)
	}
	retired.Notices = notices
	return retired, nil
}

// dropDatabase drops the database and account created with the site, under
// the site database lock that DropSite takes.
func (m *Manager) dropDatabase(ctx context.Context, e isolation.Entry) Retired {
	kept := &DatabaseKeptError{Domain: e.Domain}
	if m.DB == nil {
		kept.Err = errors.New("no database server is configured")
		return Retired{DatabaseKept: kept}
	}
	p, ok, err := m.DB.DropSite(ctx, e.Domain, DatabaseCreation(e))
	switch {
	case err != nil:
		kept.Name, kept.User, kept.Err = p.Name, p.User, err
		return Retired{DatabaseKept: kept}
	case !ok:
		return Retired{}
	}
	p.Pass = ""
	return Retired{Database: &p}
}

// retireSite takes out everything that names the site's user and only then
// the account: a PHP pool of a missing user stops every site on its version.
func (m *Manager) retireSite(ctx context.Context, e isolation.Entry, opts Retirement) (notices []string, err error) {
	purge := opts.DeleteFiles
	if purge {
		if err := isolation.CheckPurge(m.State.Root, e.Domain); err != nil {
			return nil, err
		}
	}

	if m.Txn == nil {
		return nil, errors.New("transaction manager is required")
	}
	paths, err := isolation.PathsFor(m.State.Root, e.Domain)
	if err != nil {
		return nil, err
	}
	files, err := m.isolatedPools(e.Domain)
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, p := range m.Env.PHP {
		if slices.Contains(files, m.isolatedPoolFile(p.Ver, e.Domain)) {
			targets = append(targets, "php-fpm:"+p.Ver)
		}
	}
	var snippetSteps []txn.Step
	var keptSnippets []string
	conf := m.Layout.Vhost(e.Domain)
	vhost, err := m.vhosts().Read(e.Domain)
	if err != nil {
		return nil, err
	}
	if opts.Panel {
		if err := MayDelete(Parse(vhost), vhost != "", opts.Adopted); err != nil {
			return nil, err
		}
	}
	_, statErr := os.Lstat(conf)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return nil, statErr
	}
	ownedVhost := Parse(vhost).Meow
	if ownedVhost {
		files = append(files, conf)
		// Stop routing to the site before reloading PHP-FPM without its pools.
		targets = append([]string{"nginx"}, targets...)
	} else if statErr == nil {
		if purge || opts.Panel {
			return nil, ErrConflict
		}
		m.warn("%s is not a meow-lemp vhost; it is kept", conf)
	}
	if ownedVhost || errors.Is(statErr, fs.ErrNotExist) {
		dir := m.BasicAuthDir
		if dir == "" {
			dir = filepath.Join(m.Layout.Dir, "lemp-htpasswd")
		}
		files = append(files, filepath.Join(dir, e.Domain))
		// The snippet files only a vhost of the site includes go with it.
		if snippetSteps, keptSnippets, err = m.siteSnippets(e.Domain); err != nil {
			notices = append(notices, "Could not check the site's snippet files, so they are kept: "+err.Error())
		}
		if len(snippetSteps) > 0 && !ownedVhost {
			targets = append([]string{"nginx"}, targets...)
		}
	}
	files = append(files, m.rotateFile(e.Domain))
	schedules := siteschedule.At(m.State.Root)
	if m.ScheduleDir != "" {
		schedules.Dir = m.ScheduleDir
	}
	if err := schedules.Retire(e.Domain, paths.Code, func(cron []string) error {
		paths := append(files, cron...)
		steps := make([]txn.Step, 0, len(paths))
		for _, path := range paths {
			if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			steps = append(steps, txn.RootRemove(filepath.Dir(path), filepath.Base(path)))
		}
		steps = append(steps, snippetSteps...)
		return m.Txn.Transact(ctx, false, steps, targets...)
	}); err != nil {
		return nil, err
	}
	for _, f := range keptSnippets {
		notices = append(notices, f+" was edited by hand (it lacks the panel's snippet header), so it is kept; remove it once nothing includes it.")
	}
	if swept, err := m.sweepSnippets(ctx); err != nil {
		notices = append(notices, "Could not remove the snippet files of sites deleted earlier: "+err.Error())
	} else if len(swept) > 0 {
		m.info("Removed snippet files of sites deleted earlier: %s", strings.Join(swept, ", "))
	}
	for _, n := range notices {
		m.warn("%s", n)
	}
	if err := m.accounts().Retire(ctx, e.Domain, e.ID, purge); err != nil {
		if purge {
			return nil, fmt.Errorf("site %s is no longer served; retry deletion to finish removing its account and folder: %w", e.Domain, err)
		}
		// A process of the user may not have gone yet.
		return nil, fmt.Errorf("%w\n%s is no longer served, but user %s is not removed yet; run 'meow site remove %s' again.", err, e.Domain, e.User, e.Domain)
	}
	if purge {
		m.reloadSiteJails(ctx)
		m.ok(fmt.Sprintf("Removed %s and %s", e.Domain, paths.Base))
		return notices, nil
	}
	m.ok(fmt.Sprintf("Removed %s. Files remain in %s", e.Domain, paths.Base))
	return notices, nil
}

// fix re-applies the layout of a site and renders its pool again, which
// picks up conf.d/php.ini.
func (m *Manager) fix(ctx context.Context, site Entry) error {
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
	if err := m.Provisioner().Repair(ctx, e.Domain); err != nil {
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
	vhost, err := m.vhosts().Read(e.Domain)
	if err != nil {
		return err
	}
	pool := m.isolatedPoolFile(site.PHP, e.Domain)
	tuning, err := readPoolTuning(pool, e.Domain, Parse(vhost).Managed)
	if err != nil {
		return err
	}
	body, err := m.isolatedPool(m.serving(e, paths, site.Type, site.PHP), tuning)
	if err != nil {
		return err
	}
	change := ServingChange{
		Pool: ServingPoolChange{
			Version: site.PHP,
			Edit:    txn.RootWrite(filepath.Dir(pool), filepath.Base(pool), body, 0o644),
		},
	}
	return change.Apply(ctx, m.Txn)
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

func (m *Manager) isolatedPool(serving Serving, tuning *PoolTuning) (string, error) {
	body, ignored, err := serving.Pool(tuning)
	if err != nil {
		return "", err
	}
	for _, line := range ignored {
		m.warn("%s: ignored %q", serving.Paths.PHPIni, line)
	}
	return body, nil
}

// dropConfigs deletes the committed vhost and pool ("" = none) and reloads
// targets. They are deleted under the configuration lock but outside the
// snapshot: a check that fails on someone else's config must not put them back.
func (m *Manager) dropConfigs(ctx context.Context, poolFile, conf string, targets []string) error {
	// With no files snapshotted, a failed check has nothing to roll back.
	if err := m.Txn.Begin(ctx); err != nil {
		return err
	}
	var errs []error
	for _, f := range []string{poolFile, conf} {
		if f != "" {
			errs = append(errs, removeIfExists(f))
		}
	}
	return errors.Join(append(errs, m.Txn.Commit(ctx, false, targets...))...)
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
