package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"

	"meow/internal/core/stack/db"
	coresite "meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/wwwalias"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// helperTimeout bounds one mutation (several helper calls). It is detached
// from the request so a client disconnect cannot stop a half-applied change.
const helperTimeout = 3 * time.Minute

type Site struct {
	hostID      string
	purgeID     string
	Database    *db.Provisioned `json:"database,omitempty"` // returned only by a creation with a database
	ID          int64           `json:"id"`
	Domain      string          `json:"domain"`
	User        string          `json:"user"`
	Dir         string          `json:"dir"`
	Status      string          `json:"status"`
	PHPVersion  string          `json:"php_version"`
	Root        string          `json:"root"`
	DocRoot     string          `json:"doc_root"`
	Redirects   []rpc.Redirect  `json:"redirects"`
	SSL         bool            `json:"ssl"`
	HTTPPort    int             `json:"http_port"`
	HTTPSPort   int             `json:"https_port"`
	AppType     string          `json:"-"`
	AppOrigin   string          `json:"-"`
	Imported    bool            `json:"imported"`     // installer vhost adopted as is; the first save re-renders it
	BasicAuth   *siteAuth       `json:"basic_auth"`   // null = off
	Monitor     bool            `json:"monitor"`      // opt-in uptime probe of the site's own domain
	MonitorPath string          `json:"monitor_path"` // path (and query) the probe requests
	Snippets    []SiteSnippet   `json:"snippets"`     // enabled nginx snippets; site saves keep them
	Pool        pool            `json:"pool"`
	Ini         map[string]int  `json:"ini"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	WWW         *bool           `json:"www,omitempty"`         // the vhost also serves www.<domain>; set by GET /sites/:id and PUT /sites/:id/www
	WWWDNS      string          `json:"www_dns,omitempty"`     // whether www.<domain> resolves: resolves, missing or unknown (same reads as WWW)
	WWWSkipped  bool            `json:"www_skipped,omitempty"` // PUT /sites/:id re-enabling the site: www.<domain> has no DNS record, so the new vhost left it out
	WWWNotice   string          `json:"www_notice,omitempty"`  // PUT /sites/:id/www: www was turned on but its DNS record is missing or could not be checked
	authHash    string
	resetEdited bool  // write the vhost over a hand-edited file (set per request, never stored)
	setWWW      *bool // serve www.<domain> or not (set per request; the vhost is the record)
}

type siteAuth struct {
	User string `json:"user"`
}

type pool struct {
	PM          string `json:"pm" validate:"pm"`
	MaxChildren int    `json:"max_children"`
}

var defaultPool = pool{PM: "ondemand", MaxChildren: 5}

type redirectReq struct {
	From string `json:"from" validate:"required,redirect_from"`
	To   string `json:"to" validate:"required,redirect_to"`
	Code int    `json:"code" validate:"oneof=301 302"`
}

type basicAuthReq struct {
	User     string `json:"user" validate:"required,auth_user"`
	Password string `json:"password" validate:"omitempty,auth_password"` // "" keeps the stored one
}

// siteReq is the body of POST /sites and PUT /sites/:id (domain cannot change).
type siteReq struct {
	DB          bool           `json:"db"`
	DBName      string         `json:"db_name" validate:"max=32"`
	DBUser      string         `json:"db_user" validate:"max=32"`
	Domain      string         `json:"domain" validate:"required,domain"`
	User        string         `json:"user" validate:"omitempty,site_user"`
	Status      string         `json:"status" validate:"omitempty,oneof=active disabled"`
	PHPVersion  string         `json:"php_version" validate:"max=8"`
	Root        string         `json:"root" validate:"site_root"`
	Redirects   []redirectReq  `json:"redirects" validate:"dive"`
	SSL         *bool          `json:"ssl"`
	HTTPPort    *int           `json:"http_port"`
	HTTPSPort   *int           `json:"https_port"`
	LetsEncrypt *httpsRequest  `json:"lets_encrypt" validate:"omitempty"`
	Monitor     bool           `json:"monitor"`
	MonitorPath string         `json:"monitor_path" validate:"omitempty,monitor_path"` // "" = /
	BasicAuth   *basicAuthReq  `json:"basic_auth"`
	Pool        *pool          `json:"pool"`
	Ini         map[string]int `json:"ini"`
	// ResetEdited discards hand edits of the site's vhost and renders it from the template again.
	ResetEdited bool `json:"reset_edited"`
	// WWW sets whether the vhost also serves www.<domain>. Null keeps what the
	// vhost does; a new vhost then serves www only when that name resolves.
	WWW *bool `json:"www"`
}

type sites struct {
	db  *sql.DB
	env *state.Env
	h   *rpc.Client
	mu  sync.Mutex // serialises mutations so DB and helper state stay in step
	// registry is locked after mu while a site removal drops the site's
	// database, so its registry rows go in step; nil in tests that need none.
	registry *databaseRegistry
}

const siteCols = `id, domain, user, dir, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, http_port, https_port, app_type, app_origin, created_at, updated_at, host_id, purge_id`

var siteSort = []string{"domain", "status", "php_version", "created_at", "updated_at"}

func (s *sites) scan(row interface{ Scan(...any) error }) (*Site, error) {
	var st Site
	var redirects, user, ini, snips string
	var created, updated int64
	err := row.Scan(&st.ID, &st.Domain, &st.User, &st.Dir, &st.Status, &st.PHPVersion, &st.Root, &redirects, &user, &st.authHash,
		&st.Pool.PM, &st.Pool.MaxChildren, &ini, &st.SSL, &st.Imported, &st.Monitor, &st.MonitorPath, &snips, &st.HTTPPort, &st.HTTPSPort, &st.AppType, &st.AppOrigin, &created, &updated, &st.hostID, &st.purgeID)
	if err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(redirects), &st.Redirects)
	json.Unmarshal([]byte(ini), &st.Ini)
	json.Unmarshal([]byte(snips), &st.Snippets)
	if st.Snippets == nil {
		st.Snippets = []SiteSnippet{}
	}
	if user != "" {
		st.BasicAuth = &siteAuth{User: user}
	}
	base := st.Dir
	if base == "" {
		base = path.Join("/meow", st.Domain)
	}
	st.DocRoot = path.Join(base, "public_html", st.Root)
	st.CreatedAt, st.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return &st, nil
}

func (s *sites) get(id string) (*Site, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, notFound()
	}
	st, err := s.scan(s.db.QueryRow(`SELECT `+siteCols+` FROM sites WHERE id = ?`, n))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound()
	}
	return st, err
}

func notFound() error { return api.Err(fiber.StatusNotFound, "not_found", "site not found") }

func (s *sites) list(c fiber.Ctx) error {
	q, err := api.ParseList(c, siteSort, []string{"status", "php"}, "domain")
	if err != nil {
		return err
	}
	where, args := []string{"1=1"}, []any{}
	if q.Q != "" {
		where = append(where, `domain LIKE ? ESCAPE '\'`)
		args = append(args, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q.Q)+"%")
	}
	if v, ok := q.Filter["status"]; ok {
		where, args = append(where, "status = ?"), append(args, v)
	}
	if v, ok := q.Filter["php"]; ok {
		if v == "none" {
			v = ""
		}
		where, args = append(where, "php_version = ?"), append(args, v)
	}
	w := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE `+w, args...).Scan(&total); err != nil {
		return err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := s.db.Query(`SELECT `+siteCols+` FROM sites WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []*Site{}
	for rows.Next() {
		st, err := s.scan(rows)
		if err != nil {
			return err
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return api.List(c, out, q, total)
}

// siteDetail is GET /sites/:id: the site plus the database created with it.
type siteDetail struct {
	*Site
	// Database is null when the site has none that meow still owns, or when
	// the helper cannot answer.
	Database *rpc.SiteDatabaseRef `json:"database"`
}

func (s *sites) show(c fiber.Ctx) error {
	st, err := s.get(c.Params("id"))
	if err != nil {
		return err
	}
	s.readWWW(c.Context(), st)
	return api.OK(c, siteDetail{Site: st, Database: s.linkedDatabase(st)})
}

// linkedDatabase reads the database created with the site. A site that is
// not on the host has none; a helper failure is logged and reads as none.
func (s *sites) linkedDatabase(st *Site) *rpc.SiteDatabaseRef {
	if st.User == "" && st.hostID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolHelperTimeout)
	defer cancel()
	ref, err := s.h.SiteLinkedDatabase(ctx, st.Domain)
	if err != nil {
		log.Printf("site %s: read linked database: %v", st.Domain, err)
		return nil
	}
	return ref
}

// readWWW fills st.WWW from the site's vhost and st.WWWDNS from a lookup of
// www.<domain>. A disabled site has no vhost. When the helper cannot answer,
// both stay unset rather than failing the read.
func (s *sites) readWWW(ctx context.Context, st *Site) {
	if st.Status != "active" {
		st.WWW = new(false)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, toolHelperTimeout)
	defer cancel()
	res, err := s.h.SiteWWW(ctx, rpc.SiteWWWArgs{Domain: st.Domain, CheckDNS: true})
	if err != nil {
		log.Printf("site %s: read www alias: %v", st.Domain, err)
		return
	}
	st.WWW, st.WWWDNS = &res.WWW, res.DNS
}

type wwwReq struct {
	Enabled *bool `json:"enabled" validate:"required"`
}

// setWWW turns the www.<domain> alias of an active site on or off. When the
// vhost already does what is asked, nothing is written or reloaded. Turning
// www on never depends on DNS: when www.<domain> has no record, or the lookup
// fails, www stays on and WWWNotice says so.
func (s *sites) setWWW(c fiber.Ctx) error {
	in, err := api.Bind[wwwReq](c)
	if err != nil {
		return err
	}
	st, err := mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		current, err := s.get(c.Params("id"))
		if err != nil {
			return nil, err
		}
		if current.Status != "active" {
			return nil, api.Err(fiber.StatusUnprocessableEntity, "no_site", "Enable the site before changing www.")
		}
		now, err := s.h.SiteWWW(ctx, rpc.SiteWWWArgs{Domain: current.Domain})
		if err != nil {
			return nil, helperErr(err)
		}
		if now.WWW == *in.Enabled {
			return current, nil
		}
		next := *current
		next.Imported, next.setWWW = false, in.Enabled
		if err := s.saveSiteChange(ctx, current, &next); err != nil {
			return nil, err
		}
		return s.get(c.Params("id"))
	})
	if err != nil {
		return err
	}
	s.readWWW(c.Context(), st)
	if *in.Enabled && st.WWW != nil && *st.WWW {
		st.WWWNotice = wwwNotice(st.Domain, st.WWWDNS)
	}
	return api.OK(c, st)
}

// wwwNotice says why a www alias that is on may not be reachable yet.
func wwwNotice(domain, dns string) string {
	switch dns {
	case rpc.WWWDNSMissing:
		return wwwalias.NoRecord.Text(domain)
	case rpc.WWWDNSUnknown:
		return wwwalias.Unchecked.Text(domain)
	}
	return ""
}

// build validates what tags cannot and turns a request into a Site; prev is
// the stored site on update (for the kept password hash).
func (s *sites) build(in siteReq, prev *Site) (*Site, error) {
	var bad []api.FieldError
	st := &Site{Domain: in.Domain, Status: in.Status, PHPVersion: in.PHPVersion, Root: in.Root,
		Monitor: in.Monitor, MonitorPath: in.MonitorPath, resetEdited: in.ResetEdited, setWWW: in.WWW, Redirects: []rpc.Redirect{}, Pool: defaultPool, Ini: map[string]int{}, Snippets: []SiteSnippet{}}
	if prev == nil && st.setWWW == nil {
		// A new site serves its domain only; www is an explicit choice.
		st.setWWW = new(bool)
	}
	if st.Status == "" {
		st.Status = "active"
	}
	if st.MonitorPath == "" {
		st.MonitorPath = "/"
	}
	st.HTTPPort, st.HTTPSPort = coresite.Ports(0, 0)
	if prev != nil {
		st.HTTPPort, st.HTTPSPort, st.AppType, st.AppOrigin = prev.HTTPPort, prev.HTTPSPort, prev.AppType, prev.AppOrigin
		st.SSL = prev.SSL
		st.ID, st.CreatedAt = prev.ID, prev.CreatedAt
		st.User, st.Dir = prev.User, prev.Dir
		st.Snippets = prev.Snippets
		if in.Domain != prev.Domain {
			bad = append(bad, api.FieldError{Field: "domain", Message: "cannot be changed"})
		}
	} else {
		st.User = in.User
	}
	if in.SSL != nil {
		st.SSL = *in.SSL
	}
	if in.HTTPPort != nil {
		st.HTTPPort = *in.HTTPPort
	}
	if in.HTTPSPort != nil {
		st.HTTPSPort = *in.HTTPSPort
	}
	if field, msg := coresite.PortError(st.HTTPPort, st.HTTPSPort); field != "" {
		bad = append(bad, api.FieldError{Field: field, Message: msg})
	}
	if in.LetsEncrypt != nil {
		switch {
		case prev != nil:
			bad = append(bad, api.FieldError{Field: "lets_encrypt", Message: "use the site HTTPS setup endpoint"})
		case st.Status != "active" || st.SSL:
			bad = append(bad, api.FieldError{Field: "lets_encrypt", Message: "requires an active site with HTTPS setup pending"})
		case !rpc.ValidEmail(in.LetsEncrypt.Email):
			bad = append(bad, api.FieldError{Field: "lets_encrypt.email", Message: "must be a valid email address"})
		}
	}
	if st.PHPVersion != "" && !s.hasPHP(st.PHPVersion) {
		bad = append(bad, api.FieldError{Field: "php_version", Message: "is not installed"})
	}
	if len(in.Redirects) > rpc.MaxRedirects {
		bad = append(bad, api.FieldError{Field: "redirects", Message: fmt.Sprintf("must have at most %d entries", rpc.MaxRedirects)})
	}
	seen := map[string]bool{}
	for i, r := range in.Redirects {
		if seen[r.From] {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("redirects[%d].from", i), Message: "is duplicated"})
		}
		seen[r.From] = true
		st.Redirects = append(st.Redirects, rpc.Redirect{From: r.From, To: r.To, Code: r.Code})
	}
	if in.Pool != nil {
		if in.Pool.MaxChildren < rpc.MinChildren || in.Pool.MaxChildren > rpc.MaxChildren {
			bad = append(bad, api.FieldError{
				Field:   "pool.max_children",
				Message: fmt.Sprintf("must be between %d and %d", rpc.MinChildren, rpc.MaxChildren),
			})
		}
		st.Pool = *in.Pool
	}
	if k, m := rpc.CheckIni(in.Ini); k != "" {
		bad = append(bad, api.FieldError{Field: "ini." + k, Message: m})
	}
	if in.Ini != nil {
		st.Ini = in.Ini
	}
	if a := in.BasicAuth; a != nil {
		st.BasicAuth = &siteAuth{User: a.User}
		switch {
		case a.Password != "":
			h, err := bcrypt.GenerateFromPassword([]byte(a.Password), bcrypt.DefaultCost)
			if err != nil {
				return nil, err
			}
			st.authHash = string(h)
		case prev != nil && prev.authHash != "":
			st.authHash = prev.authHash
		default:
			bad = append(bad, api.FieldError{Field: "basic_auth.password", Message: "is required"})
		}
	}
	if len(bad) > 0 {
		return nil, &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: bad}
	}
	if st.Status == "active" {
		st.recordAppOrigin()
	}
	return st, nil
}

func (s *sites) hasPHP(v string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	vers, _ := s.currentPHPs(ctx)
	for _, p := range vers {
		if p.Version == v {
			return true
		}
	}
	return false
}

func (s *sites) create(c fiber.Ctx) error {
	in, err := api.Bind[siteReq](c)
	if err != nil {
		return err
	}
	if in.DB && c.Locals(tokenKey) != nil {
		return api.Err(fiber.StatusForbidden, "session_required", "Creating a site with database credentials requires a panel session")
	}
	st, err := s.createSite(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: st})
}

func (s *sites) update(c fiber.Ctx) error {
	in, err := api.Bind[siteReq](c)
	if err != nil {
		return err
	}
	if in.DB || in.DBName != "" || in.DBUser != "" {
		return api.FieldErr("db", "database setup is only available during site creation")
	}
	st, reenabled, err := s.updateSite(c.Params("id"), in)
	if err != nil {
		return err
	}
	if reenabled {
		// The new vhost detected www from DNS; say when that left it out.
		s.readWWW(c.Context(), st)
		if st.WWW != nil && *st.WWW {
			st.WWWNotice = wwwNotice(st.Domain, st.WWWDNS)
		} else if st.WWW != nil && in.WWW == nil && st.WWWDNS == rpc.WWWDNSMissing {
			st.WWWSkipped = true
		}
	}
	return api.OK(c, st)
}

// importable lists the installer's vhosts the panel does not manage yet.
func (s *sites) importable(ctx context.Context) ([]rpc.ScannedSite, error) {
	res, err := s.h.SiteScan(ctx)
	if err != nil {
		return nil, helperErr(err)
	}
	rows, err := s.db.Query(`SELECT domain FROM sites`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := map[string]bool{}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		known[d] = true
	}
	out := []rpc.ScannedSite{}
	for _, c := range res.Sites {
		if !known[c.Domain] {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

func (s *sites) listImportable(c fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(context.Background(), helperTimeout)
	defer cancel()
	out, err := s.importable(ctx)
	if err != nil {
		return err
	}
	return api.OK(c, out)
}

type importReq struct {
	Domains []string `json:"domains" validate:"required,min=1,max=100,dive,domain"`
}

// importSites adopts installer vhosts: it records the parsed settings and
// leaves the vhost alone until the site is saved (see planTransition).
func (s *sites) importSites(c fiber.Ctx) error {
	in, err := api.Bind[importReq](c)
	if err != nil {
		return err
	}
	out, err := s.importScanned(in.Domains)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (s *sites) importScanned(domains []string) ([]*Site, error) {
	return mutateResult(&s.mu, func(ctx context.Context) ([]*Site, error) {
		return s.importScannedLocked(ctx, domains)
	})
}

func (s *sites) importScannedLocked(ctx context.Context, domains []string) ([]*Site, error) {
	cands, err := s.importable(ctx)
	if err != nil {
		return nil, err
	}
	byDomain := map[string]rpc.ScannedSite{}
	for _, c := range cands {
		byDomain[c.Domain] = c
	}
	var bad []api.FieldError
	seen := map[string]bool{}
	for i, d := range domains {
		if c, ok := byDomain[d]; !ok || !c.Importable || seen[d] {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("domains[%d]", i), Message: "is not an importable installer site"})
		}
		seen[d] = true
	}
	if len(bad) > 0 {
		return nil, &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: bad}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, d := range domains {
		if _, err := insertSite(ctx, tx, scannedSite(byDomain[d], true)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := make([]*Site, 0, len(domains))
	for _, d := range domains {
		st, err := s.scan(s.db.QueryRow(`SELECT `+siteCols+` FROM sites WHERE domain = ?`, d))
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

func scannedSite(c rpc.ScannedSite, imported bool) *Site {
	dir := c.Dir
	if dir == "" {
		dir = path.Join("/meow", c.Domain)
	}
	st := &Site{hostID: c.HostID, Domain: c.Domain, User: c.User, Dir: dir, Status: "active", PHPVersion: c.PHP, Root: c.Root, SSL: c.SSL, Imported: imported, MonitorPath: "/",
		Redirects: []rpc.Redirect{}, Pool: defaultPool, Ini: map[string]int{}, Snippets: []SiteSnippet{}, AppType: c.Type}
	st.HTTPPort, st.HTTPSPort = coresite.Ports(c.HTTPPort, c.HTTPSPort)
	st.recordAppOrigin()
	return st
}

func (s *sites) remove(c fiber.Ctx) error {
	flags := map[string]bool{}
	for _, name := range []string{"delete_files", "delete_database"} {
		flag := c.Query(name)
		if flag != "" && flag != "true" && flag != "false" {
			return api.Err(fiber.StatusUnprocessableEntity, "invalid_query", name+" must be true or false")
		}
		flags[name] = flag == "true"
	}
	removal, err := s.deleteSite(c.Params("id"), flags["delete_files"], flags["delete_database"])
	if err != nil {
		return err
	}
	return api.OK(c, removal)
}

func insertSite(ctx context.Context, tx *sql.Tx, st *Site) (int64, error) {
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx, `INSERT INTO sites (domain, user, dir, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, http_port, https_port, app_type, app_origin, created_at, updated_at, host_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(siteValues(st), now, now, st.hostID)...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func siteValues(st *Site) []any {
	r, _ := json.Marshal(st.Redirects)
	i, _ := json.Marshal(st.Ini)
	sn, _ := json.Marshal(st.Snippets)
	user := ""
	if st.BasicAuth != nil {
		user = st.BasicAuth.User
	}
	return []any{st.Domain, st.User, st.Dir, st.Status, st.PHPVersion, st.Root, string(r), user, st.authHash, st.Pool.PM, st.Pool.MaxChildren, string(i), st.SSL, st.Imported, st.Monitor, st.MonitorPath, string(sn), st.HTTPPort, st.HTTPSPort, st.AppType, st.AppOrigin}
}

func poolArgs(st *Site, php string) rpc.PoolArgs {
	return rpc.PoolArgs{Domain: st.Domain, PHP: php, PM: st.Pool.PM, MaxChildren: st.Pool.MaxChildren, Ini: st.Ini}
}

// vhostArgs is what the helper needs to render a site's vhost.
func vhostArgs(st *Site, php string, adopt bool) rpc.VhostArgs {
	a := rpc.VhostArgs{Domain: st.Domain, PHP: php, Root: st.Root, Redirects: st.Redirects, SSL: st.SSL, Adopt: adopt,
		ResetEdited: st.resetEdited, HTTPPort: st.HTTPPort, HTTPSPort: st.HTTPSPort, AppType: st.AppType, Snippets: snippetNames(st.Snippets), WWW: st.setWWW}
	if st.BasicAuth != nil {
		a.BasicAuth = &rpc.BasicAuth{User: st.BasicAuth.User, Hash: st.authHash}
	}
	return a
}

const monitorPathPattern = `^/[A-Za-z0-9._~%/:@!$&'()*+,;=?-]{0,199}$`

var monitorPathRe = regexp.MustCompile(monitorPathPattern)

func validMonitorPath(p string) bool { return monitorPathRe.MatchString(p) }

// SiteSnippet is one enabled snippet of a site with its resolved variables.
type SiteSnippet struct {
	Name string            `json:"name"`
	Vars map[string]string `json:"vars"`
}

func snippetNames(l []SiteSnippet) []string {
	var out []string
	for _, s := range l {
		out = append(out, s.Name)
	}
	return out
}

func (s *Site) recordAppOrigin() {
	if s.AppType == "wordpress" || s.AppType == "laravel" {
		s.AppOrigin = coresite.Origin(s.Domain, s.SSL, s.HTTPPort, s.HTTPSPort)
	}
}
