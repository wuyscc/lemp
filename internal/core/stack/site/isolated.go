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

func (m *Manager) provisioner() isolation.Provisioner {
	var labels isolation.Labeler
	if m.Distro != nil {
		labels = m.Distro
	}
	return isolation.Provisioner{Runner: m.runner(), Root: m.State.Root, Labels: labels, Lookup: m.Lookup}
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
	if m.drySkip(fmt.Sprintf("isolated site %s: type=%s php=%s db=%v pma=%v -> %s, %s", domain, siteType, phpv, opts.DB, opts.PMA, docroot, conf)) {
		return AddResult{Site: s, Vhost: conf}, nil
	}

	m.title("Site " + domain)
	if siteType != "static" {
		// A PHP version installed after "isolation enable" lacks it.
		if err := m.Isolation.EnsureOPcache(ctx, phpv); err != nil {
			return AddResult{}, err
		}
	}
	prov := m.provisioner()
	e, _, err := prov.Provision(ctx, domain, opts.User)
	if err != nil {
		return AddResult{}, err
	}
	s.User = e.User
	if err := m.fillIsolated(ctx, opts, prov, e, paths, &s, siteType, conf); err != nil {
		// Provision left public_html empty, so all that is in it now is ours.
		// Still undo when the failure is the user pressing Ctrl-C.
		undo := context.WithoutCancel(ctx)
		var kept *poolKeptError
		if errors.As(err, &kept) {
			// A pool whose user is gone stops every site on its PHP version.
			return AddResult{}, errors.Join(err, isolation.EmptyDir(paths.Code))
		}
		return AddResult{}, errors.Join(err, isolation.EmptyDir(paths.Code), prov.Remove(undo, domain))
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
	// Settings an earlier site of this domain left are kept.
	if _, err := os.Lstat(paths.PHPIni); errors.Is(err, fs.ErrNotExist) {
		if err := sys.WriteFile(paths.PHPIni, []byte(siteIniStarter), 0o640); err != nil {
			return err
		}
	} else if err != nil {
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
		sock = filepath.Join(m.sockDir(s.PHP), "meow-"+e.ID+"-"+strings.ReplaceAll(s.PHP, ".", "")+".sock")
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

	files := []string{conf}
	if poolFile != "" {
		if err := os.MkdirAll(filepath.Dir(poolFile), 0o755); err != nil {
			return err
		}
		files = []string{poolFile, conf}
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
	return nil
}

func (m *Manager) isolatedPoolFile(ver, domain string) string {
	return filepath.Join(m.poolDir(ver), "meow-"+domain+".conf")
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
	// Debian's cron cleans only its own session directory.
	admin := append([]PoolIni{{Key: "session.gc_probability", Value: "1"}}, pairs...)
	return RenderPool(PoolConfig{
		Domain:      e.Domain,
		Name:        "meow-" + e.Domain,
		User:        e.User,
		ListenGroup: isolation.WebUser,
		Sock:        sock,
		PM:          "ondemand",
		MaxChildren: 5,
		OpenBasedir: paths.Code + "/:" + paths.Tmp + "/:" + paths.Sessions + "/",
		SessionDir:  paths.Sessions,
		TmpDir:      paths.Tmp,
		ErrorLog:    filepath.Join(paths.PHPLogs, "error.log"),
		AdminIni:    admin,
	}), nil
}

// dropConfigs deletes the committed vhost and pool ("" = none) and reloads
// targets. They are deleted outside the transaction: a check that fails on
// someone else's config must not put them back.
func (m *Manager) dropConfigs(ctx context.Context, poolFile, conf string, targets []string) error {
	var errs []error
	for _, f := range []string{poolFile, conf} {
		if f == "" {
			continue
		}
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	// With no files snapshotted, a failed check has nothing to roll back.
	if err := m.Txn.Begin(); err != nil {
		return errors.Join(append(errs, err)...)
	}
	return errors.Join(append(errs, m.Txn.Commit(ctx, false, targets...))...)
}
