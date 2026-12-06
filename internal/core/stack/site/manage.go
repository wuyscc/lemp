//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/site.sh)

package site

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"meow/internal/core/prompt"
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

// ValidRoot reports whether p is an absolute path of plain characters without
// "..", not "/", and not under /etc, /root, /usr, or /opt/meow-lemp.
func ValidRoot(p string) bool {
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

// Distro is what site management needs from the distro adapter.
type Distro interface {
	PHPSock(ver string) string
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
}

// Manager manages the lifecycle of meow-lemp sites.
type Manager struct {
	Runner   sys.Runner
	UI       *ui.UI
	Prompter *prompt.Prompter
	Distro   Distro
	Layout   nginx.Layout
	State    state.Store
	Txn      *txn.Txn
	Env      state.Env
	PHPCfg   php.Cfg
	DB       DBProvisioner
	DBOwned  db.Ownership
	Creds    *secrets.Store
	PMA      PMA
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

func (m *Manager) run(ctx context.Context, desc string, c sys.Cmd) error {
	if m.Runner != nil {
		if m.drySkip(fmt.Sprintf("%s: %s", desc, c)) {
			return nil
		}
		m.info("%s", desc)
		_, err := m.Runner.Run(ctx, c)
		return err
	}
	if m.UI != nil {
		return m.UI.Run(ctx, desc, c)
	}
	return errors.New("runner is not configured")
}

func (m *Manager) mkdirAll(dir string, mode os.FileMode) error {
	if m.UI != nil {
		return m.UI.MkdirAll(dir, mode)
	}
	return os.MkdirAll(dir, mode)
}

func (m *Manager) askYN(name, question string, defYes bool) (bool, error) {
	if m.Prompter == nil {
		return false, prompt.ErrNoInput
	}
	return m.Prompter.AskYN(name, question, defYes)
}

func (m *Manager) dbOwnership() db.Ownership {
	if m.DBOwned != nil {
		return m.DBOwned
	}
	switch s := m.DB.(type) {
	case db.Server:
		return s.Ledger
	case *db.Server:
		if s != nil {
			return s.Ledger
		}
	}
	return nil
}

func (m *Manager) credsStore() *secrets.Store {
	if m.Creds != nil {
		return m.Creds
	}
	switch s := m.DB.(type) {
	case db.Server:
		return s.Creds
	case *db.Server:
		if s != nil {
			return s.Creds
		}
	}
	return nil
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
	ledger := m.dbOwnership()
	if ledger == nil {
		return domain, nil
	}
	owned, err := ledger.Snapshot()
	if err != nil {
		return "", err
	}
	if !slices.Contains(owned.DBs, short) {
		return domain, nil
	}
	if cs := m.credsStore(); cs != nil {
		if existing, ok, err := cs.Get(n + "_db_name"); err == nil && ok && existing == short {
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
	if err := m.run(ctx, "Setting ownership on "+base, sys.Cmd{
		Name: "chown", Args: []string{"-R", "root:" + webUser, base},
	}); err != nil {
		return err
	}
	if err := m.run(ctx, "Setting directory permissions on "+base, sys.Cmd{
		Name: "find", Args: []string{base, "-type", "d", "-exec", "chmod", "750", "{}", "+"},
	}); err != nil {
		return err
	}
	if err := m.run(ctx, "Setting file permissions on "+base, sys.Cmd{
		Name: "find", Args: []string{base, "-type", "f", "-exec", "chmod", "640", "{}", "+"},
	}); err != nil {
		return err
	}
	writable := writableDirs(siteType)
	for _, d := range writable {
		dir := filepath.Join(base, d)
		if err := m.mkdirAll(dir, 0o750); err != nil {
			return err
		}
		if err := m.run(ctx, "Setting writable ownership on "+dir, sys.Cmd{
			Name: "chown", Args: []string{"-R", webUser + ":" + webUser, dir},
		}); err != nil {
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
	siteType := opts.Type
	if siteType == "" {
		siteType = "php"
	}
	if !Types[siteType] {
		return AddResult{}, fmt.Errorf("Unknown site type: %s (use: php static wordpress laravel)", siteType)
	}
	root := trimRoot(opts.Root)
	if root != "" && !ValidRoot(root) {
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
		if m.DB == nil {
			return AddResult{}, errors.New("database provisioner is not configured")
		}
		dbKey, err := m.resolveDBKey(domain)
		if err != nil {
			return AddResult{}, err
		}
		prov, err := m.DB.Provision(ctx, dbKey)
		if err != nil {
			return AddResult{}, err
		}
		s.DBName, s.DBUser, s.DBPass = prov.Name, prov.User, prov.Pass
	}

	if err := os.MkdirAll(docroot, 0o755); err != nil {
		return AddResult{}, err
	}
	if opts.AppHook != nil {
		if err := opts.AppHook(ctx, s); err != nil {
			return AddResult{}, err
		}
	} else if matches, _ := filepath.Glob(filepath.Join(docroot, "index.*")); len(matches) == 0 {
		if siteType == "static" {
			if err := os.WriteFile(filepath.Join(docroot, "index.html"), []byte("meow-lemp OK\n"), 0o644); err != nil {
				return AddResult{}, err
			}
		} else {
			if err := os.WriteFile(filepath.Join(docroot, "index.php"), []byte("<?php echo 'meow-lemp OK - PHP ' . PHP_VERSION; // delete this test file\n"), 0o644); err != nil {
				return AddResult{}, err
			}
		}
	}

	if err := m.FixPermissions(ctx, base, siteType); err != nil {
		return AddResult{}, err
	}
	if err := m.PHPCfg.EnsureSnippet(m.defaultPHP()); err != nil {
		return AddResult{}, err
	}
	var snip string
	if opts.PMA {
		var err error
		snip, err = m.PMA.EnsureSnippet(phpv)
		if err != nil {
			return AddResult{}, err
		}
	}

	pmaLine := ""
	if snip != "" {
		pmaLine = "    include " + snip + ";"
	}
	sock := ""
	if m.Distro != nil {
		sock = m.Distro.PHPSock(phpv)
	}
	body, err := render.FS(templates.FS, "vhost-"+siteType+".conf", map[string]string{
		"DOMAIN":   domain,
		"NAMES":    domain + " www." + domain,
		"DOCROOT":  docroot,
		"SOCK":     sock,
		"PMA":      pmaLine,
		"SNIPPETS": m.Layout.Snippets(),
	})
	if err != nil {
		return AddResult{}, err
	}

	if m.Txn == nil {
		return AddResult{}, errors.New("transaction manager is required")
	}
	if err := m.Txn.Begin(conf); err != nil {
		return AddResult{}, err
	}
	if err := m.vhosts().Write(domain, siteType, phpv, base, body); err != nil {
		_ = m.Txn.Rollback()
		return AddResult{}, err
	}
	m.ok("Wrote " + conf)
	if err := m.Txn.Commit(ctx, false, "nginx"); err != nil {
		return AddResult{}, err
	}

	if m.UI != nil {
		pmaURL := ""
		if opts.PMA {
			pmaURL = "http://" + domain + "/pma/"
		}
		credsPath := ""
		if s.DBName != "" {
			if cs := m.credsStore(); cs != nil {
				credsPath = cs.Path
			}
		}
		typeDesc := siteType
		if phpv != "" {
			typeDesc += ", PHP " + phpv
		}
		m.UI.Summary("Site "+domain,
			"URL", "http://"+domain+"/",
			"Type", typeDesc,
			"Files", docroot,
			"Database", s.DBName,
			"DB user", s.DBUser,
			"phpMyAdmin", pmaURL,
			"Credentials", credsPath,
		)
	}
	return AddResult{Site: s, Vhost: conf}, nil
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
		entries = append(entries, Entry{
			Domain: d,
			Type:   typ,
			PHP:    phpVer,
			Root:   root,
		})
	}
	return entries, nil
}

// Remove deletes domain's nginx vhost inside a transaction (files and DBs stay).
func (m *Manager) Remove(ctx context.Context, domain string) error {
	d := strings.ToLower(strings.TrimSpace(domain))
	if !ValidDomain(d) {
		return fmt.Errorf("invalid domain: %q", domain)
	}
	vh := m.vhosts()
	if !vh.IsOurs(d) {
		return fmt.Errorf("%s is not a meow-lemp site.", d)
	}
	ok, err := m.askYN("REMOVE", fmt.Sprintf("Remove the nginx site %s? (files and databases are kept)", d), false)
	if err != nil {
		return err
	}
	if !ok {
		m.info("Cancelled.")
		return nil
	}
	conf := m.Layout.Vhost(d)
	if m.drySkip("remove " + conf) {
		return nil
	}
	base, _ := vh.Get(d, "root")
	if m.Txn == nil {
		return errors.New("transaction manager is required")
	}
	if err := m.Txn.Begin(conf); err != nil {
		return err
	}
	if err := os.Remove(conf); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = m.Txn.Rollback()
		return err
	}
	if err := m.Txn.Commit(ctx, false, "nginx"); err != nil {
		return err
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
	if !ValidRoot(p) {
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
func (m *Manager) Fix(ctx context.Context, domain string) error {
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
		base, err := vh.Get(d, "root")
		if err != nil || !ValidRoot(base) {
			m.warn("%s: root '%s' is not a valid site path; skipped", d, base)
			continue
		}
		st, err := os.Stat(base)
		if err != nil || !st.IsDir() {
			m.warn("%s: %s does not exist; skipped", d, base)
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
	if m.drySkip(fmt.Sprintf("reset owner root:%s, files 640, directories 750 on %d site(s)", m.webUser(), len(todo))) {
		return nil
	}
	ok, err := m.askYN("FIX", fmt.Sprintf("Reset ownership and permissions on %d site(s)? Files become 640, directories 750.", len(todo)), true)
	if err != nil {
		return err
	}
	if !ok {
		m.info("Cancelled.")
		return nil
	}
	for _, e := range todo {
		if err := m.FixPermissions(ctx, e.Root, e.Type); err != nil {
			return err
		}
		m.ok("Fixed " + e.Domain)
	}
	return nil
}
