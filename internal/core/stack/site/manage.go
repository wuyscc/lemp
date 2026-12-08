//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/site.sh)

package site

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/render"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	"meow/templates"
)

// DomainPattern matches a valid lowercase FQDN with at least two labels
// (RFC 1035 label length <= 63).
const DomainPattern = `(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])`

var (
	domainRe    = regexp.MustCompile(`^` + DomainPattern + `$`)
	validRootRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
	nonAlnumRe  = regexp.MustCompile(`[^a-z0-9]`)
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

func trimRoot(p string) string {
	if p == "" {
		return ""
	}
	t := strings.TrimRight(p, "/")
	if t == "" {
		return "/"
	}
	return t
}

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
	return filepath.Join(m.State.Root, dir)
}

func (m *Manager) sitePHPSock(ver, domain string) string {
	return PoolSockPath(m.sockDir(ver), ver, domain)
}

func (m *Manager) sitePoolFile(ver, domain string) string {
	return PoolConfPath(m.poolDir(ver), domain)
}

func (m *Manager) ensureSiteUser(ctx context.Context, siteUser string) error {
	if m.drySkip("Creating system user " + siteUser) {
		return nil
	}
	return sys.EnsureSystemUser(ctx, m.runner(), siteUser, "")
}

func (m *Manager) removeSiteUser(ctx context.Context, siteUser string) error {
	if m.drySkip("Removing system user " + siteUser) {
		return nil
	}
	return sys.RemoveSystemUser(ctx, m.runner(), siteUser)
}

// Distro is what site management needs from the distro adapter.
type Distro interface {
	PHPSock(ver string) string
	PHPPoolFile(ver string) string
	SELinuxPath(ctx context.Context, dir, typ string) error
}

// DBProvisioner provisions a per-site database and user.
type DBProvisioner interface {
	Provision(ctx context.Context, name string) (db.Provisioned, error)
}

// PMA is what site management needs from the phpMyAdmin module.
type PMA interface {
	Installed() bool
	EnsureSnippet(phpVer string) (string, error)
}

// Site describes a provisioned site passed to AppHook and returned in AddResult.
type Site struct {
	Domain  string
	Base    string
	DocRoot string
	PHP     string
	DBName  string
	DBUser  string
	DBPass  string
	User    string // the account of an isolated site; empty for others
}

// AddOptions configures Manager.Add.
type AddOptions struct {
	Domain  string
	Type    string
	PHP     string
	Root    string
	DB      bool
	PMA     bool
	AppHook func(ctx context.Context, s Site) error

	Isolated bool   // give the site its own account and tree under /meow
	User     string // the account of an isolated site; empty picks one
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
	Yes     bool
	Confirm func(domain string) (bool, error)
}

// FixOptions configures Manager.Fix.
type FixOptions struct {
	Yes     bool
	Confirm func(entries []Entry) (bool, error)
}

// Manager manages the lifecycle of meow-lemp sites.
type Manager struct {
	Runner  sys.Runner
	UI      *ui.UI
	Distro  Distro
	Layout  nginx.Layout
	State   state.Store
	Txn     *txn.Txn
	Env     state.Env
	PHPCfg  php.Cfg
	DB      DBProvisioner
	DBOwned db.Ownership
	Creds   *secrets.Store
	PMA     PMA

	Isolation *isolation.Host                             // nil: isolated sites are unavailable
	Accounts  isolation.Accounts                          // nil = the local Provisioner
	Lookup    func(name string) (uid, gid int, err error) // nil = os/user
}

func (m *Manager) webUser() string {
	if m.Env.WebUser != "" {
		return m.Env.WebUser
	}
	return nginx.WebUser
}

func (m *Manager) vhosts() Vhosts {
	return Vhosts{Dir: m.Layout.VhostDir(), SitesRoot: m.GetRoot()}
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

func (m *Manager) run(ctx context.Context, desc string, c sys.Cmd) error {
	if m.drySkip(fmt.Sprintf("%s: %s", desc, c)) {
		return nil
	}
	m.info("%s", desc)
	_, err := m.runner().Run(ctx, c)
	return err
}

func (m *Manager) cmdRunner(desc string) sys.Runner {
	return sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		return sys.Result{}, m.run(ctx, desc, c)
	})
}

func (m *Manager) mkdirAll(dir string, mode os.FileMode) error {
	if m.UI != nil {
		return m.UI.MkdirAll(dir, mode)
	}
	return os.MkdirAll(dir, mode)
}

// resolveDBKey returns the identifier to pass to DB.Provision for domain.
// If the 32-char truncated sanitized name is already owned by a different
// domain, it appends a deterministic 4-hex-char SHA-256 suffix (<27>_<4hex>).
func (m *Manager) resolveDBKey(domain string) (string, error) {
	n := nonAlnumRe.ReplaceAllString(strings.ToLower(domain), "_")
	short := n
	if len(short) > db.MaxIdent {
		short = short[:db.MaxIdent]
	}
	if m.DBOwned == nil {
		return domain, nil
	}
	owned, err := m.DBOwned.Snapshot()
	if err != nil {
		return "", err
	}
	if !slices.Contains(owned.DBs, short) {
		return domain, nil
	}
	if m.Creds != nil {
		if existing, ok, err := m.Creds.Get(n + "_db_name"); err == nil && ok && existing == short {
			return domain, nil
		}
	}
	sum := sha256.Sum256([]byte(domain))
	suffix := hex.EncodeToString(sum[:2])
	prefixLen := db.MaxIdent - 5 // 27 chars + "_" + 4 hex = 32
	if len(short) > prefixLen {
		short = short[:prefixLen]
	}
	return short + "_" + suffix, nil
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func writableDirs(siteType string) []string {
	switch siteType {
	case "laravel":
		return []string{"storage", "bootstrap/cache"}
	case "wordpress":
		return []string{"wp-content"}
	default:
		return nil
	}
}

// FixPermissions applies meow-lemp's ownership, file/dir modes, and SELinux
// contexts to base for siteType.
func (m *Manager) FixPermissions(ctx context.Context, base, siteType string) error {
	webUser := m.webUser()
	if err := sys.SetWebTreePerms(ctx, m.cmdRunner("Setting permissions on "+base), base, "root", webUser, "750", "640"); err != nil {
		return err
	}
	writable := writableDirs(siteType)
	for _, d := range writable {
		dir := filepath.Join(base, d)
		if err := m.mkdirAll(dir, 0o750); err != nil {
			return err
		}
		if err := sys.ChownR(ctx, m.cmdRunner("Setting writable ownership on "+dir), dir, webUser, webUser); err != nil {
			return err
		}
		if err := m.run(ctx, "Setting writable permissions on "+dir, sys.Cmd{
			Name: "chmod", Args: []string{"-R", "u=rwX,g=rwX,o=", dir},
		}); err != nil {
			return err
		}
	}
	if m.Distro == nil {
		return nil
	}
	sitesRoot := strings.TrimRight(m.GetRoot(), "/")
	if sitesRoot != "" && strings.HasPrefix(base, sitesRoot+"/") {
		return m.Distro.SELinuxPath(ctx, base, "")
	}
	if err := m.Distro.SELinuxPath(ctx, base, "httpd_sys_content_t"); err != nil {
		return err
	}
	for _, d := range writable {
		if err := m.Distro.SELinuxPath(ctx, filepath.Join(base, d), ""); err != nil {
			return err
		}
	}
	return nil
}

// Add validates options, creates the docroot, optionally provisions a DB and
// runs AppHook, ensures snippets, writes the vhost inside a transaction, and
// reloads nginx.
func (m *Manager) Add(ctx context.Context, opts AddOptions) (AddResult, error) {
	domain := strings.ToLower(strings.TrimSpace(opts.Domain))
	if !ValidDomain(domain) {
		return AddResult{}, fmt.Errorf("invalid domain: %q", opts.Domain)
	}
	if opts.User != "" && !opts.Isolated {
		return AddResult{}, errors.New("--user needs --isolated.")
	}
	if opts.Isolated && opts.Root != "" {
		return AddResult{}, errors.New("--isolated sites live under /meow; --root cannot be used with it.")
	}
	if opts.Isolated && opts.PMA {
		return AddResult{}, errors.New(pmaIsolatedRefusal)
	}
	siteType := opts.Type
	if siteType == "" {
		siteType = "php"
	}
	if !Types[siteType] {
		return AddResult{}, fmt.Errorf("Unknown site type: %s (use: php static wordpress laravel)", siteType)
	}
	root := trimRoot(opts.Root)
	if root != "" && !ValidAbsBaseDir(root) {
		return AddResult{}, errors.New("--root must be an absolute path without '..', not / and not under /etc, /root, /usr or /opt/meow-lemp.")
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
	if opts.DB && m.Env.DB.Engine == "" {
		return AddResult{}, errors.New("--db needs a database; none was installed.")
	}
	if opts.PMA && (m.PMA == nil || !m.PMA.Installed()) {
		return AddResult{}, errors.New("phpMyAdmin is not installed. Run 'meow pma install' first.")
	}
	conf := m.Layout.Vhost(domain)
	if _, err := os.Stat(conf); err == nil {
		return AddResult{}, fmt.Errorf("%s already exists.", conf)
	}
	if opts.Isolated {
		return m.addIsolated(ctx, opts, domain, siteType, phpv, conf)
	}
	// The isolated site <d> has the pool file and section meow-<d>, in any
	// PHP version.
	if d, isolated, err := isolation.RegistryAt(m.State.Root).PoolHolder(domain); err != nil {
		return AddResult{}, err
	} else if isolated {
		return AddResult{}, fmt.Errorf("%s would share the PHP pool of the isolated site %s; choose another name.", domain, d)
	}

	base := root
	if base == "" {
		base = filepath.Join(m.GetRoot(), domain)
	}
	docroot := filepath.Join(base, "public")
	s := Site{Domain: domain, Base: base, DocRoot: docroot, PHP: phpv}

	if m.drySkip(fmt.Sprintf("site %s: type=%s php=%s db=%v pma=%v -> %s, %s", domain, siteType, phpv, opts.DB, opts.PMA, docroot, conf)) {
		return AddResult{Site: s, Vhost: conf}, nil
	}

	m.title("Site " + domain)
	if opts.DB {
		if err := m.provisionDB(ctx, &s); err != nil {
			return AddResult{}, err
		}
	}

	if err := os.MkdirAll(docroot, 0o750); err != nil {
		return AddResult{}, err
	}
	if err := writeContent(ctx, opts.AppHook, s, siteType); err != nil {
		return AddResult{}, err
	}

	siteUser, err := m.newSiteUser(domain)
	if err != nil {
		return AddResult{}, err
	}
	if err := m.ensureSiteUser(ctx, siteUser); err != nil {
		return AddResult{}, err
	}
	if err := m.FixPermissions(ctx, base, siteType); err != nil {
		return AddResult{}, err
	}
	if err := sys.ChownR(ctx, m.cmdRunner("Setting isolated ownership on "+base), base, siteUser, m.webUser()); err != nil {
		return AddResult{}, err
	}
	if err := m.run(ctx, "Setting docroot permissions on "+docroot, sys.Cmd{
		Name: "chmod", Args: []string{"0750", docroot},
	}); err != nil {
		return AddResult{}, err
	}
	if err := m.PHPCfg.EnsureSnippet(m.defaultPHP()); err != nil {
		return AddResult{}, err
	}
	pmaLine, err := m.pmaLine(opts.PMA, phpv)
	if err != nil {
		return AddResult{}, err
	}
	sock := ""
	var poolFile string
	if siteType != "static" {
		sock = m.sitePHPSock(phpv, domain)
		poolFile = m.sitePoolFile(phpv, domain)
	} else if m.Distro != nil {
		sock = m.Distro.PHPSock(phpv)
	}
	body, err := m.renderVhost(siteType, domain, docroot, sock, pmaLine,
		"/var/log/nginx/"+domain+".access.log", "/var/log/nginx/"+domain+".error.log", "")
	if err != nil {
		return AddResult{}, err
	}

	if m.Txn == nil {
		return AddResult{}, errors.New("transaction manager is required")
	}
	var txnFiles []string
	var commitTargets []string
	if poolFile != "" {
		if err := os.MkdirAll(filepath.Dir(poolFile), 0o755); err != nil {
			return AddResult{}, err
		}
		txnFiles = []string{poolFile, conf}
		commitTargets = []string{"php-fpm:" + phpv, "nginx"}
	} else {
		txnFiles = []string{conf}
		commitTargets = []string{"nginx"}
	}
	if err := m.Txn.Begin(txnFiles...); err != nil {
		return AddResult{}, err
	}
	if poolFile != "" {
		poolBody := RenderPool(PoolConfig{
			Domain:          domain,
			User:            siteUser,
			ListenUser:      m.webUser(),
			Sock:            sock,
			PM:              "dynamic",
			MaxChildren:     5,
			StartServers:    2,
			MinSpareServers: 1,
			MaxSpareServers: 3,
			MaxRequests:     500,
		})
		if err := sys.WriteFile(poolFile, []byte(poolBody), 0o644); err != nil {
			_ = m.Txn.Rollback()
			return AddResult{}, err
		}
		m.ok("Wrote " + poolFile)
	}
	if err := m.vhosts().Write(domain, siteType, phpv, base, body); err != nil {
		_ = m.Txn.Rollback()
		return AddResult{}, err
	}
	m.ok("Wrote " + conf)
	if err := m.Txn.Commit(ctx, false, commitTargets...); err != nil {
		return AddResult{}, err
	}

	m.summary(s, siteType, opts.PMA)
	return AddResult{Site: s, Vhost: conf}, nil
}

func (m *Manager) provisionDB(ctx context.Context, s *Site) error {
	if m.DB == nil {
		return errors.New("database provisioner is not configured")
	}
	dbKey, err := m.resolveDBKey(s.Domain)
	if err != nil {
		return err
	}
	prov, err := m.DB.Provision(ctx, dbKey)
	if err != nil {
		return err
	}
	s.DBName, s.DBUser, s.DBPass = prov.Name, prov.User, prov.Pass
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

func (m *Manager) pmaLine(pma bool, phpv string) (string, error) {
	if !pma {
		return "", nil
	}
	snip, err := m.PMA.EnsureSnippet(phpv)
	if err != nil || snip == "" {
		return "", err
	}
	return "    include " + snip + ";", nil
}

func (m *Manager) renderVhost(siteType, domain, docroot, sock, pmaLine, accessLog, errorLog, custom string) (string, error) {
	return render.FS(templates.FS, "vhost-"+siteType+".conf", map[string]string{
		"DOMAIN":    domain,
		"NAMES":     domain + " www." + domain,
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
		credsPath = m.Creds.Path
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

// List returns every meow-lemp vhost with its domain, type, PHP version, and root.
func (m *Manager) List() ([]Entry, error) {
	vh := m.vhosts()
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
		// The registry is root's alone; others see the list without the users.
		iso, _, err := m.isolatedSite(d)
		if err != nil && !errors.Is(err, fs.ErrPermission) {
			return nil, err
		}
		entries = append(entries, Entry{
			Domain: d,
			Type:   typ,
			PHP:    phpVer,
			Root:   root,
			User:   iso.User,
		})
	}
	return entries, nil
}

// Remove deletes domain's nginx vhost inside a transaction (files and DBs stay).
func (m *Manager) Remove(ctx context.Context, domain string, opts RemoveOptions) error {
	d := strings.ToLower(strings.TrimSpace(domain))
	if !ValidDomain(d) {
		return fmt.Errorf("invalid domain: %q", domain)
	}
	vh := m.vhosts()
	iso, isolated, err := m.isolatedSite(d)
	if err != nil {
		return err
	}
	// An isolated site whose vhost is already gone can still be removed.
	if !isolated && !vh.IsOurs(d) {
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
	if m.drySkip("remove " + conf) {
		return nil
	}
	if isolated {
		return m.removeIsolated(ctx, iso)
	}
	base, _ := vh.Get(d, "root")
	siteUser := m.userOf(d)
	shared, err := m.userTaken(siteUser, d)
	if err != nil {
		return err
	}
	// meow-<d>.conf is the pool of the isolated site <d>, never this site's:
	// Add refuses the name, but the panel does not.
	specs := []PoolSpec{DefaultPoolSpec, PanelPoolSpec}
	if holder, isolated, err := isolation.RegistryAt(m.State.Root).PoolHolder(d); err != nil {
		return err
	} else if isolated {
		m.warn("%s is the PHP pool of the isolated site %s; it is kept", DefaultPoolSpec.ConfFile(d), holder)
		specs = []PoolSpec{PanelPoolSpec}
	}
	// Installer and panel pools both name the user, so both must go with it.
	var pools, commitTargets []string
	for _, p := range m.Env.PHP {
		found := false
		for _, spec := range specs {
			file := filepath.Join(m.poolDir(p.Ver), spec.ConfFile(d))
			if _, err := os.Stat(file); err == nil {
				pools, found = append(pools, file), true
			}
		}
		if found {
			commitTargets = append(commitTargets, "php-fpm:"+p.Ver)
		}
	}
	commitTargets = append(commitTargets, "nginx")
	if m.Txn == nil {
		return errors.New("transaction manager is required")
	}
	txnFiles := append(pools, conf)
	if err := m.Txn.Begin(txnFiles...); err != nil {
		return err
	}
	for _, file := range txnFiles {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = m.Txn.Rollback()
			return err
		}
	}
	if err := m.Txn.Commit(ctx, false, commitTargets...); err != nil {
		return err
	}
	if !shared {
		if err := m.removeSiteUser(ctx, siteUser); err != nil {
			return err
		}
	}
	m.ok(fmt.Sprintf("Removed %s. Files remain in %s", d, base))
	return nil
}

// GetRoot returns the default base directory for new sites.
func (m *Manager) GetRoot() string {
	if m.State.SitesRootEnv != "" {
		return m.State.SitesRootEnv
	}
	if r := m.State.Get("sites_root"); r != "" {
		return r
	}
	if m.Env.SitesRoot != "" {
		return m.Env.SitesRoot
	}
	return "/var/www"
}

// SetRoot validates newPath, creates it, persists sites_root, and updates SELinux labels.
func (m *Manager) SetRoot(ctx context.Context, newPath string) error {
	p := trimRoot(newPath)
	if !ValidAbsBaseDir(p) {
		return errors.New("The root must be an absolute path without '..', not / and not under /etc, /root, /usr or /opt/meow-lemp.")
	}
	if m.drySkip("default site root -> " + p) {
		return nil
	}
	if err := os.MkdirAll(p, 0o755); err != nil {
		return err
	}
	if err := m.State.Set("sites_root", p); err != nil {
		return err
	}
	if m.Distro != nil {
		if err := m.Distro.SELinuxPath(ctx, p, ""); err != nil {
			return err
		}
	}
	m.ok(fmt.Sprintf("New sites go under %s/DOMAIN (existing sites are unchanged)", p))
	return nil
}

// Fix re-applies ownership, permissions, and SELinux labels on domain (or all
// meow-lemp sites when domain is empty).
func (m *Manager) Fix(ctx context.Context, domain string, opts FixOptions) error {
	only := strings.ToLower(strings.TrimSpace(domain))
	vh := m.vhosts()
	if only != "" && (!ValidDomain(only) || !vh.IsOurs(only)) {
		return fmt.Errorf("%s is not a meow-lemp site.", only)
	}
	var candidates []string
	if only != "" {
		candidates = []string{only}
	} else {
		var err error
		candidates, err = vh.List()
		if err != nil {
			return err
		}
	}
	registered, err := isolation.RegistryAt(m.State.Root).List()
	if err != nil {
		return err
	}
	var todo []Entry
	for _, d := range candidates {
		siteType, err := vh.Get(d, "type")
		if err != nil {
			continue
		}
		if !Types[siteType] {
			if only != "" {
				return fmt.Errorf("%s is a %s vhost, not a site.", d, siteType)
			}
			continue
		}
		iso, isolated, err := m.isolatedSite(d)
		if err != nil {
			return err
		}
		if isolated {
			paths, err := isolation.PathsFor(m.State.Root, d)
			if err != nil {
				return err
			}
			phpVer, err := vh.Get(d, "php")
			if err != nil {
				return err
			}
			todo = append(todo, Entry{Domain: d, Type: siteType, PHP: phpVer, Root: paths.Code, User: iso.User})
			continue
		}
		base, err := vh.Get(d, "root")
		if err != nil || !ValidAbsBaseDir(base) {
			m.warn("%s: root '%s' is not a valid site path; skipped", d, base)
			continue
		}
		st, err := os.Stat(base)
		if err != nil || !st.IsDir() {
			m.warn("%s: %s does not exist; skipped", d, base)
			continue
		}
		// The reset below is recursive and would take over isolated sites.
		if home := isolation.Home(m.State.Root); len(registered) > 0 && (within(base, home) || within(home, base)) {
			m.warn("%s: %s overlaps the isolated sites in %s; skipped", d, base, home)
			continue
		}
		todo = append(todo, Entry{Domain: d, Type: siteType, Root: base})
	}
	if len(todo) == 0 {
		m.info("No sites to fix.")
		return nil
	}
	for _, e := range todo {
		m.info("%s: %s (%s)", e.Domain, e.Root, e.Type)
	}
	if m.drySkip(fmt.Sprintf("reset owners (group %s), files 640, directories 750 on %d site(s)", m.webUser(), len(todo))) {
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
		if e.User != "" {
			if err := m.fixIsolated(ctx, e); err != nil {
				return err
			}
			m.ok("Fixed " + e.Domain)
			continue
		}
		// Read before FixPermissions resets the owner it may be derived from.
		siteUser := ExistingUser(m.poolDirs(), e.Domain, e.Root)
		if err := m.FixPermissions(ctx, e.Root, e.Type); err != nil {
			return err
		}
		if siteUser != "" {
			if err := sys.ChownR(ctx, m.cmdRunner("Setting isolated ownership on "+e.Root), e.Root, siteUser, m.webUser()); err != nil {
				return err
			}
		}
		m.ok("Fixed " + e.Domain)
	}
	return nil
}
