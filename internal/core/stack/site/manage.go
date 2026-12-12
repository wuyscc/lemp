//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/site.sh)

package site

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/render"
	"meow/internal/core/resolver"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	"meow/internal/core/wwwalias"
	"meow/templates"
)

// DomainPattern matches a valid lowercase FQDN with at least two labels
// (RFC 1035 label length <= 63).
const DomainPattern = `(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])`

var (
	domainRe    = regexp.MustCompile(`^` + DomainPattern + `$`)
	validRootRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
)

var forbiddenRoots = []string{"/etc", "/root", "/usr", "/opt/meow-lemp"}

// ValidDomain reports whether d is a valid lowercase domain name.
func ValidDomain(d string) bool {
	return domainRe.MatchString(d)
}

// ValidAbsBaseDir reports whether p is an absolute path of plain characters
// without "..", not "/", and not under /etc, /root, /usr, or /opt/meow-lemp.
func ValidAbsBaseDir(p string) bool {
	if !validRootRe.MatchString(p) {
		return false
	}
	if strings.ReplaceAll(p, "/", "") == "" {
		return false
	}
	if strings.Contains("/"+p+"/", "/../") {
		return false
	}
	for _, d := range forbiddenRoots {
		if p == d || strings.HasPrefix(p, d+"/") {
			return false
		}
	}
	return true
}

// Deprecated: Use ValidAbsBaseDir.
func ValidRoot(p string) bool { return ValidAbsBaseDir(p) }

func (m *Manager) sockDir(ver string) string {
	if m.Distro != nil {
		return filepath.Dir(m.Distro.PHPSock(ver))
	}
	for _, p := range m.Env.PHP {
		if p.Ver == ver && p.SockDir != "" {
			return p.SockDir
		}
	}
	return "/run/php"
}

func (m *Manager) poolDir(ver string) string {
	var dir string
	if m.Distro != nil {
		dir = filepath.Dir(m.Distro.PHPPoolFile(ver))
	} else {
		for _, p := range m.Env.PHP {
			if p.Ver == ver && p.PoolDir != "" {
				dir = p.PoolDir
				break
			}
		}
	}
	if dir == "" {
		if m.Env.Family == "rhel" {
			vv := strings.ReplaceAll(ver, ".", "")
			dir = "/etc/opt/remi/php" + vv + "/php-fpm.d"
		} else {
			dir = "/etc/php/" + ver + "/fpm/pool.d"
		}
	}
	// The helper supplies resolved pool directories when using a test root.
	if m.State.Root != "" && filepath.IsAbs(dir) {
		if rel, err := filepath.Rel(m.State.Root, dir); err == nil && filepath.IsLocal(rel) {
			return dir
		}
	}
	return filepath.Join(m.State.Root, dir)
}

// Distro is what site management needs from the distro adapter.
type Distro interface {
	PHPSock(ver string) string
	PHPPoolFile(ver string) string
	SELinuxPath(ctx context.Context, dir, typ string) error
}

// DBProvisioner provisions a per-site database and user, and drops them
// again when the site is removed with its database.
type DBProvisioner interface {
	Provision(ctx context.Context, domain string, options ...db.SiteOptions) (db.Provisioned, error)
	DropSite(ctx context.Context, domain, creation string) (db.Provisioned, bool, error)
}

// Site describes a provisioned site passed to AppHook and returned in AddResult.
type Site struct {
	Domain          string
	Base            string
	DocRoot         string
	PHP             string
	DBName          string
	DBUser          string
	DBPass          string
	DBCredentialKey string
	User            string // the account of an isolated site; empty for others
}

// AddOptions configures Manager.Add.
type AddOptions struct {
	Domain           string
	Type             string
	PHP              string
	DB               bool
	DBNames          db.SiteOptions
	User             string // the account of the site; empty picks one
	WWW              *bool  // serve www.<domain> too; nil includes it only when it resolves
	AppHook          func(ctx context.Context, s Site) error
	PanelCreationKey string // correlates a panel application install with its site record
}

// AddResult is returned by Manager.Add.
type AddResult struct {
	Site  Site
	Vhost string
}

// Entry is one site returned by Manager.List.
type Entry struct {
	Domain string
	Type   string
	PHP    string
	Root   string
	User   string // the account of an isolated site; empty for others
}

// RemoveOptions configures Manager.Remove.
type RemoveOptions struct {
	Yes         bool
	DeleteFiles bool
	// DeleteDatabase also drops the database and account created with the
	// site, after the site is removed.
	DeleteDatabase bool
	Confirm        func(domain string) (bool, error)
}

// FixOptions configures Manager.Fix.
type FixOptions struct {
	Yes     bool
	Confirm func(entries []Entry) (bool, error)
}

// Manager manages the lifecycle of meow-lemp sites.
type Manager struct {
	Runner sys.Runner
	UI     *ui.UI
	Distro Distro
	Layout nginx.Layout
	State  state.Store
	Txn    *txn.Txn
	Env    state.Env
	PHPCfg php.Cfg
	DB     DBProvisioner
	Creds  *secrets.Store

	BasicAuthDir string // defaults to the managed directory under the nginx configuration
	ScheduleDir  string // defaults to the host cron directory

	Resolver  resolver.Resolver                           // decides the www alias of a new site
	Isolation *isolation.Host                             // nil: isolated sites are unavailable
	Accounts  isolation.Accounts                          // nil = the local Provisioner
	Lookup    func(name string) (uid, gid int, err error) // nil = os/user
}

func (m *Manager) vhosts() Vhosts {
	return Vhosts{Dir: m.Layout.VhostDir()}
}

func (m *Manager) hasPHP(ver string) bool {
	if ver == "" {
		return false
	}
	for _, p := range m.Env.PHP {
		if p.Ver == ver {
			return true
		}
	}
	return false
}

func (m *Manager) defaultPHP() string {
	if len(m.Env.PHP) > 0 {
		return m.Env.PHP[0].Ver
	}
	return ""
}

func (m *Manager) drySkip(what string) bool {
	return m.UI != nil && m.UI.DrySkip(what)
}

func (m *Manager) title(s string) {
	if m.UI != nil {
		m.UI.Title(s)
	}
}

func (m *Manager) info(format string, args ...any) {
	if m.UI != nil {
		m.UI.Info(format, args...)
	}
}

func (m *Manager) ok(s string) {
	if m.UI != nil {
		m.UI.OK("%s", s)
	}
}

func (m *Manager) warn(format string, args ...any) {
	if m.UI != nil {
		m.UI.Warn(format, args...)
	}
}

func (m *Manager) runner() sys.Runner {
	if m.Runner != nil {
		return m.Runner
	}
	return sys.Exec{}
}

// Add validates options, creates the site account and folder tree, optionally
// provisions a DB and runs AppHook, ensures snippets, writes the vhost and
// pool inside a transaction, and reloads nginx and PHP-FPM.
func (m *Manager) Add(ctx context.Context, opts AddOptions) (AddResult, error) {
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	if !ValidDomain(domain) {
		return AddResult{}, fmt.Errorf("invalid domain: %q", opts.Domain)
	}
	siteType := opts.Type
	if siteType == "" {
		siteType = "php"
	}
	if !Types[siteType] {
		return AddResult{}, fmt.Errorf("Unknown site type: %s (use: php static wordpress laravel)", siteType)
	}
	phpv := opts.PHP
	if phpv == "" {
		phpv = m.defaultPHP()
	}
	if !m.hasPHP(phpv) {
		label := phpv
		if label == "" {
			label = "?"
		}
		return AddResult{}, fmt.Errorf("PHP %s is not installed.", label)
	}
	if err := opts.DBNames.Validate(); err != nil {
		return AddResult{}, err
	}
	if !opts.DB && (opts.DBNames.Name != "" || opts.DBNames.User != "") {
		return AddResult{}, errors.New("database names require database creation")
	}
	if opts.DB && m.Env.DB.Engine == "" {
		return AddResult{}, errors.New("--db needs a database; none was installed.")
	}
	if m.UI == nil || !m.UI.DryRun() {
		lockCtx, unlock, err := isolation.LockLifecycle(ctx, m.State.Root, domain)
		if err != nil {
			return AddResult{}, err
		}
		defer unlock()
		ctx = lockCtx
	}
	conf := m.Layout.Vhost(domain)
	if _, err := os.Stat(conf); err == nil {
		return AddResult{}, fmt.Errorf("%s already exists.", conf)
	}
	return m.add(ctx, opts, domain, siteType, phpv, conf)
}

func (m *Manager) provisionDB(ctx context.Context, s *Site, opts db.SiteOptions) error {
	if m.DB == nil {
		return errors.New("database provisioner is not configured")
	}
	prov, err := m.DB.Provision(ctx, s.Domain, opts)
	if err != nil {
		return err
	}
	s.DBName, s.DBUser, s.DBPass = prov.Name, prov.User, prov.Pass
	s.DBCredentialKey = db.SiteCredentialKey(s.Domain, opts.Creation)
	return nil
}

// writeContent runs hook, or else puts a test page in an empty docroot.
func writeContent(ctx context.Context, hook func(context.Context, Site) error, s Site, siteType string) error {
	if hook != nil {
		return hook(ctx, s)
	}
	if matches, _ := filepath.Glob(filepath.Join(s.DocRoot, "index.*")); len(matches) > 0 {
		return nil
	}
	if siteType == "static" {
		return os.WriteFile(filepath.Join(s.DocRoot, "index.html"), []byte("meow-lemp OK\n"), 0o644)
	}
	return os.WriteFile(filepath.Join(s.DocRoot, "index.php"), []byte("<?php echo 'meow-lemp OK - PHP ' . PHP_VERSION; // delete this test file\n"), 0o644)
}

// serverNames is a new site's server_name: domain, plus www.<domain> as the
// www alias rule decides.
func (m *Manager) serverNames(ctx context.Context, domain string, www *bool) string {
	alias := wwwalias.Name(domain)
	req := wwwalias.Request{Phase: wwwalias.NewSite, Explicit: www}
	if req.NeedsDNS() {
		req.DNS = m.Resolver.Lookup(ctx, alias).Status
	}
	d := wwwalias.Decide(req)
	if www == nil && !d.Serve {
		m.info("%s does not resolve, so the site serves %s only.", alias, domain)
	}
	if d.Serve {
		return domain + " " + alias
	}
	return domain
}

func (m *Manager) renderVhost(siteType, domain, names, docroot, sock, pmaLine, accessLog, errorLog, custom string) (string, error) {
	return render.FS(templates.FS, "vhost-"+siteType+".conf", map[string]string{
		"DOMAIN":    domain,
		"NAMES":     names,
		"DOCROOT":   docroot,
		"SOCK":      sock,
		"PMA":       pmaLine,
		"SNIPPETS":  m.Layout.Snippets(),
		"ACCESSLOG": accessLog,
		"ERRORLOG":  errorLog,
		"CUSTOM":    custom,
	})
}

func (m *Manager) summary(s Site, siteType string, pma bool) {
	if m.UI == nil {
		return
	}
	pmaURL := ""
	if pma {
		pmaURL = "http://" + s.Domain + "/pma/"
	}
	credsPath := ""
	if s.DBName != "" && m.Creds != nil {
		credsPath = "meow secret show " + s.DBCredentialKey
	}
	typeDesc := siteType
	if s.PHP != "" {
		typeDesc += ", PHP " + s.PHP
	}
	m.UI.Summary("Site "+s.Domain,
		"URL", "http://"+s.Domain+"/",
		"Type", typeDesc,
		"Files", s.DocRoot,
		"User", s.User,
		"Database", s.DBName,
		"DB user", s.DBUser,
		"phpMyAdmin", pmaURL,
		"Credentials", credsPath,
	)
}

// List returns every site from the registry (including disabled sites with no
// vhost), falling back to vhosts if the registry is unreadable.
func (m *Manager) List() ([]Entry, error) {
	vh := m.vhosts()
	reg, err := isolation.RegistryAt(m.State.Root).List()
	if err != nil {
		if !errors.Is(err, fs.ErrPermission) {
			return nil, err
		}
		domains, err := vh.List()
		if err != nil {
			return nil, err
		}
		entries := make([]Entry, 0, len(domains))
		for _, d := range domains {
			typ, err := vh.Get(d, "type")
			if err != nil {
				return nil, err
			}
			phpVer, err := vh.Get(d, "php")
			if err != nil {
				return nil, err
			}
			root, err := vh.Get(d, "root")
			if err != nil {
				return nil, err
			}
			entries = append(entries, Entry{Domain: d, Type: typ, PHP: phpVer, Root: root})
		}
		return entries, nil
	}
	entries := make([]Entry, 0, len(reg))
	seen := make(map[string]bool, len(reg))
	for _, iso := range reg {
		seen[iso.Domain] = true
		paths, err := isolation.PathsFor(m.State.Root, iso.Domain)
		if err != nil {
			return nil, err
		}
		typ, phpVer, root := "-", "-", paths.Code
		if vh.IsOurs(iso.Domain) {
			if t, err := vh.Get(iso.Domain, "type"); err == nil && t != "" {
				typ = t
			}
			if p, err := vh.Get(iso.Domain, "php"); err == nil && p != "" {
				phpVer = p
			}
			if r, err := vh.Get(iso.Domain, "root"); err == nil && r != "" {
				root = r
			}
		}
		entries = append(entries, Entry{
			Domain: iso.Domain,
			Type:   typ,
			PHP:    phpVer,
			Root:   root,
			User:   iso.User,
		})
	}
	if domains, err := vh.List(); err == nil {
		for _, d := range domains {
			if seen[d] {
				continue
			}
			if typ, err := vh.Get(d, "type"); err == nil && typ == "panel" {
				root, _ := vh.Get(d, "root")
				entries = append(entries, Entry{Domain: d, Type: typ, PHP: "-", Root: root})
			}
		}
	}
	return entries, nil
}

// Remove confirms and retires a site through the CLI.
func (m *Manager) Remove(ctx context.Context, domain string, opts RemoveOptions) error {
	d := strings.ToLower(strings.TrimSpace(domain))
	if !ValidDomain(d) {
		return fmt.Errorf("invalid domain: %q", domain)
	}
	iso, isolated, err := m.isolatedSite(d)
	if err != nil {
		return err
	}
	if !isolated {
		return fmt.Errorf("%s is not a meow-lemp site.", d)
	}
	if !opts.Yes {
		if opts.Confirm == nil {
			return ui.ErrNoInput
		}
		ok, err := opts.Confirm(d)
		if err != nil {
			return err
		}
		if !ok {
			m.info("Cancelled.")
			return nil
		}
	}
	conf := m.Layout.Vhost(d)
	what := "remove " + conf
	if opts.DeleteFiles {
		what += " and " + filepath.Join(isolation.Home(m.State.Root), d)
	}
	if opts.DeleteDatabase {
		what += " and drop its database"
	}
	if m.drySkip(what) {
		return nil
	}
	lockCtx, unlock, err := isolation.LockLifecycle(ctx, m.State.Root, d)
	if err != nil {
		return err
	}
	defer unlock()
	ctx = lockCtx
	current, ok, err := m.isolatedSite(d)
	if err != nil {
		return err
	}
	if !ok || current.ID != iso.ID {
		return errors.New("site changed while awaiting confirmation")
	}
	retired, err := m.retire(ctx, current, Retirement{DeleteFiles: opts.DeleteFiles, DeleteDatabase: opts.DeleteDatabase})
	if err != nil || !opts.DeleteDatabase {
		return err
	}
	switch {
	case retired.DatabaseKept != nil:
		return retired.DatabaseKept
	case retired.Database != nil:
		m.ok(fmt.Sprintf("Dropped database %s and user %s", retired.Database.Name, retired.Database.User))
	default:
		m.info("%s had no database created with it; nothing to drop", d)
	}
	return nil
}

// Fix re-applies ownership, permissions, and SELinux labels on domain (or all
// meow-lemp sites when domain is empty).
func (m *Manager) Fix(ctx context.Context, domain string, opts FixOptions) error {
	only := strings.ToLower(strings.TrimSpace(domain))
	vh := m.vhosts()
	if only != "" && !ValidDomain(only) {
		return fmt.Errorf("%s is not a meow-lemp site.", only)
	}
	registered, err := isolation.RegistryAt(m.State.Root).List()
	if err != nil {
		return err
	}
	var todo []Entry
	for _, iso := range registered {
		if only != "" && iso.Domain != only {
			continue
		}
		paths, err := isolation.PathsFor(m.State.Root, iso.Domain)
		if err != nil {
			return err
		}
		siteType, phpVer := "php", ""
		if vh.IsOurs(iso.Domain) {
			if t, err := vh.Get(iso.Domain, "type"); err == nil && t != "" {
				siteType = t
			}
			if p, err := vh.Get(iso.Domain, "php"); err == nil {
				phpVer = p
			}
		}
		todo = append(todo, Entry{Domain: iso.Domain, Type: siteType, PHP: phpVer, Root: paths.Code, User: iso.User})
	}
	if only != "" && len(todo) == 0 {
		return fmt.Errorf("%s is not a meow-lemp site.", only)
	}
	if len(todo) == 0 {
		m.info("No sites to fix.")
		return nil
	}
	for _, e := range todo {
		m.info("%s: %s (%s)", e.Domain, e.Root, e.Type)
	}
	if m.drySkip(fmt.Sprintf("reset owners (group %s), files 640, directories 2750 on %d site(s)", isolation.WebUser, len(todo))) {
		return nil
	}
	if !opts.Yes {
		if opts.Confirm == nil {
			return ui.ErrNoInput
		}
		ok, err := opts.Confirm(todo)
		if err != nil {
			return err
		}
		if !ok {
			m.info("Cancelled.")
			return nil
		}
	}
	for _, e := range todo {
		if err := m.fix(ctx, e); err != nil {
			return err
		}
		m.ok("Fixed " + e.Domain)
	}
	return nil
}
