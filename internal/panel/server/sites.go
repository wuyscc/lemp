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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"

	"meow/internal/panel/api"
	"meow/internal/core/state"
	"meow/internal/panel/helper"
)

// Helper is the root helper client (*helper.Client); tests use a fake.
type Helper interface {
	Call(ctx context.Context, action string, args, out any) error
}

// helperTimeout bounds one mutation (several helper calls). It is detached
// from the request so a client disconnect cannot stop a half-applied change.
const helperTimeout = 3 * time.Minute

func init() {
	api.Register("domain", helper.ValidDomain, fmt.Sprintf("must be a lowercase domain name (at most %d chars)", helper.MaxDomainLen))
	api.Register("site_root", helper.ValidRoot, "must be a relative path of letters, digits, '.', '_' and '-' segments")
	api.Register("redirect_from", helper.ValidRedirectFrom, "must be an absolute path like /old-page")
	api.Register("redirect_to", helper.ValidRedirectTo, "must be an absolute path or an http(s) URL")
	api.Register("monitor_path", validMonitorPath, "must start with / and use URL path characters only (at most 200)")
	api.Register("auth_user", helper.ValidAuthUser, "must be 1-32 letters, digits, '.', '_' or '-'")
	api.Register("auth_password", func(s string) bool { return authPasswordBounds.Contains(len(s)) },
		fmt.Sprintf("must be %d-%d characters", authPasswordBounds.Min, authPasswordBounds.Max))
	api.Register("pm", func(s string) bool { return slices.Contains(helper.PMs, s) },
		"must be one of: "+strings.Join(helper.PMs, ", "))
}

type Site struct {
	ID          int64             `json:"id"`
	Domain      string            `json:"domain"`
	Status      string            `json:"status"`
	PHPVersion  string            `json:"php_version"`
	Root        string            `json:"root"`
	DocRoot     string            `json:"doc_root"`
	Redirects   []helper.Redirect `json:"redirects"`
	SSL         bool              `json:"ssl"`          // serve the domain's certificate over HTTPS
	Imported    bool              `json:"imported"`     // installer vhost adopted as is; the first save re-renders it
	BasicAuth   *siteAuth         `json:"basic_auth"`   // null = off
	Monitor     bool              `json:"monitor"`      // opt-in uptime probe of the site's own domain
	MonitorPath string            `json:"monitor_path"` // path (and query) the probe requests
	Snippets    []SiteSnippet     `json:"snippets"`     // enabled nginx snippets; site saves keep them
	Pool        pool              `json:"pool"`
	Ini         map[string]int    `json:"ini"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	authHash    string
	resetEdited bool // write the vhost over a hand-edited file (set per request, never stored)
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
	Domain      string         `json:"domain" validate:"required,domain"`
	Status      string         `json:"status" validate:"omitempty,oneof=active disabled"`
	PHPVersion  string         `json:"php_version" validate:"max=8"`
	Root        string         `json:"root" validate:"site_root"`
	Redirects   []redirectReq  `json:"redirects" validate:"dive"`
	SSL         bool           `json:"ssl"`
	Monitor     bool           `json:"monitor"`
	MonitorPath string         `json:"monitor_path" validate:"omitempty,monitor_path"` // "" = /
	BasicAuth   *basicAuthReq  `json:"basic_auth"`
	Pool        *pool          `json:"pool"`
	Ini         map[string]int `json:"ini"`
	// ResetEdited discards hand edits of the site's vhost and renders it from the template again.
	ResetEdited bool `json:"reset_edited"`
}

type sites struct {
	db  *sql.DB
	env *state.Env
	h   Helper
	mu  sync.Mutex // serialises mutations so DB and helper state stay in step
}

const siteCols = `id, domain, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, created_at, updated_at`

var siteSort = []string{"domain", "status", "php_version", "created_at", "updated_at"}

func (s *sites) scan(row interface{ Scan(...any) error }) (*Site, error) {
	var st Site
	var redirects, user, ini, snips string
	var created, updated int64
	err := row.Scan(&st.ID, &st.Domain, &st.Status, &st.PHPVersion, &st.Root, &redirects, &user, &st.authHash,
		&st.Pool.PM, &st.Pool.MaxChildren, &ini, &st.SSL, &st.Imported, &st.Monitor, &st.MonitorPath, &snips, &created, &updated)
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
	st.DocRoot = path.Join(s.env.SitesRoot, st.Domain, st.Root)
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

func (s *sites) show(c fiber.Ctx) error {
	st, err := s.get(c.Params("id"))
	if err != nil {
		return err
	}
	return api.OK(c, st)
}

// build validates what tags cannot and turns a request into a Site; prev is
// the stored site on update (for the kept password hash).
func (s *sites) build(in siteReq, prev *Site) (*Site, error) {
	var bad []api.FieldError
	st := &Site{Domain: in.Domain, Status: in.Status, PHPVersion: in.PHPVersion, Root: in.Root, SSL: in.SSL,
		Monitor: in.Monitor, MonitorPath: in.MonitorPath, resetEdited: in.ResetEdited, Redirects: []helper.Redirect{}, Pool: defaultPool, Ini: map[string]int{}, Snippets: []SiteSnippet{}}
	if st.Status == "" {
		st.Status = "active"
	}
	if st.MonitorPath == "" {
		st.MonitorPath = "/"
	}
	if prev != nil {
		st.ID, st.CreatedAt = prev.ID, prev.CreatedAt
		st.Snippets = prev.Snippets
		if in.Domain != prev.Domain {
			bad = append(bad, api.FieldError{Field: "domain", Message: "cannot be changed"})
		}
	}
	if st.PHPVersion != "" && !s.hasPHP(st.PHPVersion) {
		bad = append(bad, api.FieldError{Field: "php_version", Message: "is not installed"})
	}
	if len(in.Redirects) > helper.MaxRedirects {
		bad = append(bad, api.FieldError{Field: "redirects", Message: fmt.Sprintf("must have at most %d entries", helper.MaxRedirects)})
	}
	seen := map[string]bool{}
	for i, r := range in.Redirects {
		if seen[r.From] {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("redirects[%d].from", i), Message: "is duplicated"})
		}
		seen[r.From] = true
		st.Redirects = append(st.Redirects, helper.Redirect{From: r.From, To: r.To, Code: r.Code})
	}
	if in.Pool != nil {
		if in.Pool.MaxChildren < helper.MinChildren || in.Pool.MaxChildren > helper.MaxChildren {
			bad = append(bad, api.FieldError{
				Field:   "pool.max_children",
				Message: fmt.Sprintf("must be between %d and %d", helper.MinChildren, helper.MaxChildren),
			})
		}
		st.Pool = *in.Pool
	}
	if k, m := helper.CheckIni(in.Ini); k != "" {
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
	return st, nil
}

func (s *sites) hasPHP(v string) bool {
	for _, p := range s.env.PHP {
		if p.Ver == v {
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
	st, err := s.createSite(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: st})
}

func (s *sites) createSite(in siteReq) (*Site, error) {
	st, err := s.build(in, nil)
	if err != nil {
		return nil, err
	}
	return mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE domain = ?`, st.Domain).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, &api.Error{Status: fiber.StatusConflict, Code: "conflict", Message: "a site with this domain already exists",
				Fields: []api.FieldError{{Field: "domain", Message: "already exists"}}}
		}
		var id int64
		plan := newStepPlan(ctx, s.h, helperErr)
		s.planTransition(plan, nil, st)
		plan.do("insert site row", func() error {
			now := time.Now().Unix()
			res, err := s.db.Exec(`INSERT INTO sites (domain, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(s.values(st), now, now)...)
			if err == nil {
				id, _ = res.LastInsertId()
			}
			return err
		}, nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		return s.get(strconv.FormatInt(id, 10))
	})
}

func (s *sites) update(c fiber.Ctx) error {
	in, err := api.Bind[siteReq](c)
	if err != nil {
		return err
	}
	st, err := s.updateSite(c.Params("id"), in)
	if err != nil {
		return err
	}
	return api.OK(c, st)
}

func (s *sites) updateSite(id string, in siteReq) (*Site, error) {
	return mutateResult(&s.mu, func(ctx context.Context) (*Site, error) {
		prev, err := s.get(id)
		if err != nil {
			return nil, err
		}
		st, err := s.build(in, prev)
		if err != nil {
			return nil, err
		}
		plan := newStepPlan(ctx, s.h, helperErr)
		s.planTransition(plan, prev, st)
		plan.do("update site row", func() error {
			_, err := s.db.Exec(`UPDATE sites SET domain = ?, status = ?, php_version = ?, root = ?, redirects = ?, auth_user = ?, auth_hash = ?,
		pm = ?, max_children = ?, ini = ?, ssl = ?, imported = ?, monitor = ?, monitor_path = ?, snippets = ?, updated_at = ? WHERE id = ?`, append(s.values(st), time.Now().Unix(), prev.ID)...)
			return err
		}, nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		return s.get(id)
	})
}

// importable lists the installer's vhosts the panel does not manage yet.
func (s *sites) importable(ctx context.Context) ([]helper.ScannedSite, error) {
	var res helper.SiteScanResult
	if err := s.h.Call(ctx, helper.ActionSiteScan, struct{}{}, &res); err != nil {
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
	out := []helper.ScannedSite{}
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
		cands, err := s.importable(ctx)
		if err != nil {
			return nil, err
		}
		byDomain := map[string]helper.ScannedSite{}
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
		now := time.Now().Unix()
		for _, d := range domains {
			c := byDomain[d]
			st := &Site{Domain: d, Status: "active", PHPVersion: c.PHP, Root: c.Root, SSL: c.SSL, Imported: true, MonitorPath: "/",
				Redirects: []helper.Redirect{}, Pool: defaultPool, Ini: map[string]int{}, Snippets: []SiteSnippet{}}
			if _, err := tx.Exec(`INSERT INTO sites (domain, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(s.values(st), now, now)...); err != nil {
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
	})
}

// remove deletes the vhost and pool; the site's files under sites_root stay.
func (s *sites) remove(c fiber.Ctx) error {
	if err := s.deleteSite(c.Params("id")); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (s *sites) deleteSite(id string) error {
	return mutate(&s.mu, func(ctx context.Context) error {
		prev, err := s.get(id)
		if err != nil {
			return err
		}
		hadCron := cronCount(s.db, prev.ID) > 0
		plan := newStepPlan(ctx, s.h, helperErr)
		s.planTransition(plan, prev, nil)
		plan.do("delete site row", func() error {
			_, err := s.db.Exec(`DELETE FROM sites WHERE id = ?`, prev.ID)
			return err
		}, nil)
		if err := plan.run(); err != nil {
			return err
		}
		if hadCron {
			dropCron(ctx, s.h, prev)
		}
		return nil
	})
}

func (s *sites) values(st *Site) []any {
	r, _ := json.Marshal(st.Redirects)
	i, _ := json.Marshal(st.Ini)
	sn, _ := json.Marshal(st.Snippets)
	user := ""
	if st.BasicAuth != nil {
		user = st.BasicAuth.User
	}
	return []any{st.Domain, st.Status, st.PHPVersion, st.Root, string(r), user, st.authHash, st.Pool.PM, st.Pool.MaxChildren, string(i), st.SSL, st.Imported, st.Monitor, st.MonitorPath, string(sn)}
}

// files reports what an active site needs: a vhost and maybe a pool. An
// imported site's vhost is the installer's, and it runs on the installer's
// shared pool: the panel manages neither until the site is saved.
func files(st *Site) (vhost bool, php string) {
	if st == nil || st.Status != "active" {
		return false, ""
	}
	return true, st.PHPVersion
}

// planTransition appends the helper steps (and their inverses) needed to move
// the host config from old to new (either may be nil). An imported site's
// vhost is left without an inverse: the panel cannot recreate the installer's
// unmanaged file once overwritten or removed.
func (s *sites) planTransition(plan *stepPlan, old, new *Site) {
	ov, op := files(old)
	nv, np := files(new)
	adopt := old != nil && old.Imported
	if adopt {
		op = "" // no panel pool exists for it
	}
	if np != "" {
		undoAction, undoArgs := helper.ActionPHPDeletePool, any(helper.DeletePoolArgs{Domain: new.Domain, PHP: np})
		if op == np {
			undoAction, undoArgs = helper.ActionPHPWritePool, poolArgs(old, op)
		}
		plan.call("write php pool "+new.Domain, helper.ActionPHPWritePool, poolArgs(new, np), undoAction, undoArgs)
	}
	if nv {
		var undoAction string
		var undoArgs any
		switch {
		case adopt:
			// installer's vhost cannot be restored once replaced
		case ov:
			undoAction, undoArgs = helper.ActionNginxWriteVhost, vhostArgs(old, op, false)
		default:
			undoAction, undoArgs = helper.ActionNginxDeleteVhost, helper.DeleteVhostArgs{Domain: new.Domain}
		}
		plan.call("write nginx vhost "+new.Domain, helper.ActionNginxWriteVhost, vhostArgs(new, np, adopt), undoAction, undoArgs)
	} else if ov {
		var undoAction string
		var undoArgs any
		if !adopt {
			undoAction, undoArgs = helper.ActionNginxWriteVhost, vhostArgs(old, op, false)
		}
		plan.call("delete nginx vhost "+old.Domain, helper.ActionNginxDeleteVhost, helper.DeleteVhostArgs{Domain: old.Domain, Adopt: adopt}, undoAction, undoArgs)
	}
	if op != "" && op != np {
		plan.call("delete php pool "+old.Domain, helper.ActionPHPDeletePool, helper.DeletePoolArgs{Domain: old.Domain, PHP: op},
			helper.ActionPHPWritePool, poolArgs(old, op))
	}
}

func poolArgs(st *Site, php string) helper.PoolArgs {
	return helper.PoolArgs{Domain: st.Domain, PHP: php, PM: st.Pool.PM, MaxChildren: st.Pool.MaxChildren, Ini: st.Ini}
}

// vhostArgs is what the helper needs to render a site's vhost.
func vhostArgs(st *Site, php string, adopt bool) helper.VhostArgs {
	a := helper.VhostArgs{Domain: st.Domain, PHP: php, Root: st.Root, Redirects: st.Redirects, SSL: st.SSL, Adopt: adopt,
		ResetEdited: st.resetEdited, Snippets: snippetNames(st.Snippets)}
	if st.BasicAuth != nil {
		a.BasicAuth = &helper.BasicAuth{User: st.BasicAuth.User, Hash: st.authHash}
	}
	return a
}

// helperErr maps helper failures to fixed API errors; the helper's message
// (command output, paths) is logged, never sent to the browser.
func helperErr(err error) error {
	log.Printf("helper call failed: %v", err)
	var he *helper.Error
	if !errors.As(err, &he) {
		return api.Err(fiber.StatusBadGateway, "helper_unavailable", "the privileged helper is unavailable")
	}
	switch he.Code {
	case helper.CodeNginxTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "nginx_test_failed", "nginx rejected the configuration; the change was rolled back")
	case helper.CodePHPTestFailed:
		return api.Err(fiber.StatusUnprocessableEntity, "php_test_failed", "PHP-FPM rejected the configuration; the change was rolled back")
	case helper.CodeDBFailed:
		return api.Err(fiber.StatusBadGateway, "db_failed", "the database server rejected the operation")
	case helper.CodeConflict:
		if strings.Contains(he.Message, "edited by hand") {
			return api.Err(fiber.StatusConflict, "vhost_user_edited", "the site's nginx config was edited by hand; reset it to the template to let the panel manage it again")
		}
		return api.Err(fiber.StatusConflict, "vhost_conflict", "an nginx config for this domain exists that the panel does not manage; import the site first")
	case helper.CodeInvalidArgs, helper.CodePathEscape:
		if he.Message == "ssl needs an installed certificate" {
			return api.Err(fiber.StatusUnprocessableEntity, "no_certificate", "HTTPS needs an installed certificate for this domain")
		}
		return api.Err(fiber.StatusUnprocessableEntity, "helper_rejected", "the helper rejected the request")
	}
	return api.Err(fiber.StatusBadGateway, "helper_failed", "the privileged helper failed to apply the change")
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
