package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
)

// siteRecords is the one owner of the panel's sites table and of the panel
// site mutex. Every read of a site record goes through find, findDomain,
// list or all, which take the acting user (nil: the panel itself, such as a
// worker or a re-read inside a change); per-owner access belongs here and
// nowhere else. Every user sees every site today. The one exception is
// taken, the uniqueness check, which takes no user.
//
// The panel site mutex (mu) serialises changes so the record and the host
// stay in step: a change runs under mutateSites, mutate or lock, and a write
// runs inside one. It is one process-wide mutex covering all sites, not the
// per-domain site lifecycle lock the helper and CLI take (docs/adr/0001-locking.md).
// insert, remove and taken join a transaction the caller opened, so a site
// record and the rows that hang off it commit together.
type siteRecords struct {
	db *sql.DB
	mu sync.Mutex
}

func newSiteRecords(db *sql.DB) *siteRecords { return &siteRecords{db: db} }

const siteCols = `id, domain, user, dir, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, http_port, https_port, app_type, app_origin, created_at, updated_at, host_id, purge_id`

// siteSort are the fields list may sort by.
var siteSort = []string{"domain", "status", "php_version", "created_at", "updated_at"}

// find reads the site with the given id; an id that is not a number or not
// a site is the 404 notFound.
func (r *siteRecords) find(u *auth.User, id string) (*Site, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, notFound()
	}
	return r.findTx(context.Background(), r.db, u, n)
}

// findTx is find by numeric id inside the caller's transaction, for a read
// that must see the record and another table in the same snapshot.
func (r *siteRecords) findTx(ctx context.Context, q rowQuerier, _ *auth.User, id int64) (*Site, error) {
	return oneSite(q.QueryRowContext(ctx, `SELECT `+siteCols+` FROM sites WHERE id = ?`, id))
}

// findDomain reads the site serving domain, or notFound.
func (r *siteRecords) findDomain(ctx context.Context, _ *auth.User, domain string) (*Site, error) {
	return oneSite(r.db.QueryRowContext(ctx, `SELECT `+siteCols+` FROM sites WHERE domain = ?`, domain))
}

// rowQuerier is a *sql.DB or a *sql.Tx.
type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func oneSite(row *sql.Row) (*Site, error) {
	st, err := scanSite(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound()
	}
	return st, err
}

// list is one page of the sites matching q (domain search, status and php
// filters, a siteSort field) and the number of matches.
func (r *siteRecords) list(_ *auth.User, q api.ListQuery) ([]*Site, int, error) {
	where, args := []string{"1=1"}, []any{}
	if q.Q != "" {
		where, args = append(where, `domain LIKE ? ESCAPE '\'`), append(args, likeArg(q.Q))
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
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	out, err := r.query(`SELECT `+siteCols+` FROM sites WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	return out, total, err
}

// all reads every site, in id order.
func (r *siteRecords) all(_ *auth.User) ([]*Site, error) {
	return r.query(`SELECT ` + siteCols + ` FROM sites ORDER BY id`)
}

func (r *siteRecords) query(q string, args ...any) ([]*Site, error) {
	rows, err := r.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Site{}
	for rows.Next() {
		st, err := scanSite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func scanSite(row interface{ Scan(...any) error }) (*Site, error) {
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

// taken reports whether a site serves domain, inside the caller's transaction.
// It is deliberately unfiltered by user: a domain must be unique for everyone.
func (r *siteRecords) taken(ctx context.Context, tx *sql.Tx, domain string) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sites WHERE domain = ?)`, domain).Scan(&found)
	return found, err
}

// insert records st inside the caller's transaction and returns its id.
func (r *siteRecords) insert(ctx context.Context, tx *sql.Tx, st *Site) (int64, error) {
	now := time.Now().Unix()
	res, err := tx.ExecContext(ctx, `INSERT INTO sites (domain, user, dir, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, http_port, https_port, app_type, app_origin, created_at, updated_at, host_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(siteValues(st), now, now, st.hostID)...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// update saves next's settings over the record with id. The host identity
// columns are left alone (see setHostID and setPurgeID).
func (r *siteRecords) update(ctx context.Context, id int64, next *Site) error {
	_, err := r.db.ExecContext(ctx, `UPDATE sites SET domain = ?, user = ?, dir = ?, status = ?, php_version = ?, root = ?, redirects = ?, auth_user = ?, auth_hash = ?,
		pm = ?, max_children = ?, ini = ?, ssl = ?, imported = ?, monitor = ?, monitor_path = ?, snippets = ?, http_port = ?, https_port = ?, app_type = ?, app_origin = ?, updated_at = ? WHERE id = ?`, append(siteValues(next), time.Now().Unix(), id)...)
	return err
}

// setSnippets writes only the enabled snippets of the site with id; the
// other columns belong to site saves.
func (r *siteRecords) setSnippets(id int64, list []SiteSnippet) error {
	raw, _ := json.Marshal(list)
	_, err := r.db.Exec(`UPDATE sites SET snippets = ?, updated_at = ? WHERE id = ?`, string(raw), time.Now().Unix(), id)
	return err
}

// setHostID pins the host identity a later removal must name.
func (r *siteRecords) setHostID(ctx context.Context, id int64, hostID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE sites SET host_id = ? WHERE id = ?`, hostID, id)
	return err
}

// setPurgeID marks the site's folder deletion as pending for that host identity.
func (r *siteRecords) setPurgeID(ctx context.Context, id int64, purgeID string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE sites SET purge_id = ? WHERE id = ?`, purgeID, id)
	return err
}

// remove deletes the record of st, matched by id and domain, inside the
// caller's transaction; removed is false when no such record was there.
func (r *siteRecords) remove(ctx context.Context, tx *sql.Tx, st *Site) (removed bool, err error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM sites WHERE id = ? AND domain = ?`, st.ID, st.Domain)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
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

// mutateSites runs fn under the panel site mutex with a detached helper timeout
// context (see mutateResult) and returns its result.
func mutateSites[T any](r *siteRecords, fn func(context.Context) (T, error)) (T, error) {
	return mutateResult(&r.mu, fn)
}

// mutate is mutateSites for a change with no result.
func (r *siteRecords) mutate(fn func(context.Context) error) error {
	return mutate(&r.mu, fn)
}

// lock takes the panel site mutex for a change that brings its own context, and
// returns the unlock.
func (r *siteRecords) lock() (unlock func()) {
	r.mu.Lock()
	return r.mu.Unlock
}
