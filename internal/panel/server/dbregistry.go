package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// databaseRegistry coordinates SQLite records with live changes made by the
// helper. All mutations run under one lock, including adoption and sync.
// A successful helper call and its local write can be separate steps.
type databaseRegistry struct {
	db  *sql.DB
	env *state.Env
	h   *rpc.Client
	mu  sync.Mutex
}

func (d *databaseRegistry) engine() string {
	return d.env.DB.Engine
}

// Database is a panel-managed database. Grants list the panel users with access.
type Database struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Charset       string    `json:"charset"`
	Collation     string    `json:"collation"`
	Grants        []dbGrant `json:"grants"`
	Site          *dbSite   `json:"site"`
	CreatedAt     time.Time `json:"created_at"`
	deletionState registryDeletionState
}

// dbSite is the site a database was created with.
type dbSite struct {
	ID     int64  `json:"id"`
	Domain string `json:"domain"`
}

// linkSites sets Site on the databases that belong to a PHP site. It is best
// effort: a helper failure leaves the databases unlinked rather than failing
// the list.
func (d *databaseRegistry) linkSites(ctx context.Context, list []*Database) {
	if len(list) == 0 || d.h == nil {
		return
	}
	rows, err := d.db.Query(`SELECT id, domain FROM sites WHERE php_version != ''`)
	if err != nil {
		return
	}
	var all []dbSite
	for rows.Next() {
		var s dbSite
		if rows.Scan(&s.ID, &s.Domain) == nil {
			all = append(all, s)
		}
	}
	rows.Close()
	byName := map[string]*Database{}
	for _, x := range list {
		byName[x.Name] = x
	}
	for _, s := range all {
		ref, err := d.h.SiteLinkedDatabase(ctx, s.Domain)
		if err != nil || ref == nil {
			continue
		}
		if x := byName[ref.Name]; x != nil {
			site := s
			x.Site = &site
		}
	}
}

type dbGrant struct {
	UserID            int64  `json:"user_id"`
	User              string `json:"user"`
	Host              string `json:"host"`
	Privileges        string `json:"privileges"`
	userDeletionState registryDeletionState
}

// DBUser is a panel-managed database user. Password is set only in the
// response that generated it; the panel never stores it.
type DBUser struct {
	ID            int64       `json:"id"`
	Name          string      `json:"name"`
	Host          string      `json:"host"`
	Grants        []userGrant `json:"grants"`
	Password      string      `json:"password,omitempty"`
	deletionState registryDeletionState
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type userGrant struct {
	DatabaseID            int64  `json:"database_id"`
	Database              string `json:"database"`
	Privileges            string `json:"privileges"`
	databaseDeletionState registryDeletionState
}

func dbNotFound(what string) error {
	return api.Err(fiber.StatusNotFound, "not_found", what+" not found")
}

// dbHelperErr maps an existing live object to a conflict on its name.
func dbHelperErr(err error, field string) error {
	var he *rpc.Error
	if errors.As(err, &he) && rpc.DBConflictCode(he.Code) {
		log.Printf("helper call failed: %v", err)
		return conflict(field, "already exists on the database server")
	}
	return helperErr(err)
}

func (d *databaseRegistry) needEngine() error {
	if d.engine() == "" {
		return api.Err(fiber.StatusConflict, "db_not_installed", "no database server is installed")
	}
	return nil
}

func (d *databaseRegistry) getDB(id string) (*Database, error) {
	n, ok := parseID(id)
	if !ok {
		return nil, dbNotFound("database")
	}
	x := &Database{}
	var created int64
	err := d.db.QueryRow(`SELECT id, name, charset, collation, created_at, deletion_state FROM databases WHERE id = ?`, n).
		Scan(&x.ID, &x.Name, &x.Charset, &x.Collation, &created, &x.deletionState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, dbNotFound("database")
	}
	if err != nil {
		return nil, err
	}
	x.CreatedAt = time.Unix(created, 0).UTC()
	return x, d.loadDBGrants(x)
}

func (d *databaseRegistry) loadDBGrants(x *Database) error {
	rows, err := d.db.Query(`SELECT u.id, u.name, u.host, g.privileges, u.deletion_state FROM db_grants g JOIN db_users u ON u.id = g.user_id
		WHERE g.database_id = ? ORDER BY u.name`, x.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	x.Grants = []dbGrant{}
	for rows.Next() {
		var g dbGrant
		if err := rows.Scan(&g.UserID, &g.User, &g.Host, &g.Privileges, &g.userDeletionState); err != nil {
			return err
		}
		x.Grants = append(x.Grants, g)
	}
	return rows.Err()
}

func (d *databaseRegistry) listDBs(q api.ListQuery) ([]*Database, int, error) {
	where, args := []string{"1=1"}, []any{}
	if q.Q != "" {
		where, args = append(where, `name LIKE ? ESCAPE '\'`), append(args, likeArg(q.Q))
	}
	if v, ok := q.Filter["charset"]; ok {
		where, args = append(where, "charset = ?"), append(args, v)
	}
	if v, ok := q.Filter["user_id"]; ok {
		where, args = append(where, "id IN (SELECT database_id FROM db_grants WHERE user_id = ?)"), append(args, v)
	}
	w := strings.Join(where, " AND ")
	var total int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := d.db.Query(`SELECT id, name, charset, collation, created_at FROM databases WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return nil, 0, err
	}
	out := []*Database{}
	for rows.Next() {
		x := &Database{}
		var created int64
		if err := rows.Scan(&x.ID, &x.Name, &x.Charset, &x.Collation, &created); err != nil {
			rows.Close()
			return nil, 0, err
		}
		x.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, x := range out {
		if err := d.loadDBGrants(x); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

func (d *databaseRegistry) createDatabase(in dbReq) (*Database, error) {
	if in.Charset == "" {
		in.Charset = "utf8mb4"
	}
	if in.Collation == "" {
		in.Collation = db.Charsets[in.Charset][0]
	}
	if !db.ValidCollation(in.Charset, in.Collation) {
		return nil, invalid(api.FieldError{Field: "collation", Message: "is not supported for charset " + in.Charset})
	}
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (*Database, error) {
		var n int
		if err := d.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE name = ?`, in.Name).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, conflict("name", "already exists")
		}
		var id int64
		plan := newStepPlan(ctx, helperErr)
		plan.callWithErr("create database "+in.Name,
			func(err error) error { return dbHelperErr(err, "name") },
			func(ctx context.Context) error {
				return d.h.DBCreate(ctx, rpc.DBCreateArgs{Name: in.Name, Charset: in.Charset, Collation: in.Collation})
			},
			func(ctx context.Context) error {
				return d.h.DBDrop(ctx, rpc.DBNameArgs{Name: in.Name})
			})
		plan.do("insert database row", func() error {
			res, err := d.db.Exec(`INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)`,
				in.Name, in.Charset, in.Collation, time.Now().Unix())
			if err == nil {
				id, _ = res.LastInsertId()
			}
			return err
		}, nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		return d.getDB(strconv.FormatInt(id, 10))
	})
}

func (d *databaseRegistry) getUser(id string) (*DBUser, error) {
	n, ok := parseID(id)
	if !ok {
		return nil, dbNotFound("database user")
	}
	u := &DBUser{}
	var created, updated int64
	err := d.db.QueryRow(`SELECT id, name, host, created_at, updated_at, deletion_state FROM db_users WHERE id = ?`, n).
		Scan(&u.ID, &u.Name, &u.Host, &created, &updated, &u.deletionState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, dbNotFound("database user")
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt, u.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return u, d.loadUserGrants(u)
}

func (d *databaseRegistry) loadUserGrants(u *DBUser) error {
	rows, err := d.db.Query(`SELECT x.id, x.name, g.privileges, x.deletion_state FROM db_grants g JOIN databases x ON x.id = g.database_id
		WHERE g.user_id = ? ORDER BY x.name`, u.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	u.Grants = []userGrant{}
	for rows.Next() {
		var g userGrant
		if err := rows.Scan(&g.DatabaseID, &g.Database, &g.Privileges, &g.databaseDeletionState); err != nil {
			return err
		}
		u.Grants = append(u.Grants, g)
	}
	return rows.Err()
}

func (d *databaseRegistry) listUsers(q api.ListQuery) ([]*DBUser, int, error) {
	where, args := []string{"1=1"}, []any{}
	if q.Q != "" {
		where, args = append(where, `name LIKE ? ESCAPE '\'`), append(args, likeArg(q.Q))
	}
	if v, ok := q.Filter["host"]; ok {
		where, args = append(where, "host = ?"), append(args, v)
	}
	if v, ok := q.Filter["database_id"]; ok {
		where, args = append(where, "id IN (SELECT user_id FROM db_grants WHERE database_id = ?)"), append(args, v)
	}
	w := strings.Join(where, " AND ")
	var total int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := d.db.Query(`SELECT id, name, host, created_at, updated_at FROM db_users WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return nil, 0, err
	}
	out := []*DBUser{}
	for rows.Next() {
		u := &DBUser{}
		var created, updated int64
		if err := rows.Scan(&u.ID, &u.Name, &u.Host, &created, &updated); err != nil {
			rows.Close()
			return nil, 0, err
		}
		u.CreatedAt, u.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	for _, u := range out {
		if err := d.loadUserGrants(u); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// password resolves the password/generate_password pair: exactly one is set.
func password(pw string, generate bool) (string, error) {
	switch {
	case generate && pw != "":
		return "", invalid(api.FieldError{Field: "password", Message: "must be empty when generate_password is true"})
	case generate:
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!#$&*+~-"
		bound := big.NewInt(int64(len(alphabet)))
		for {
			candidate := make([]byte, 26)
			for i := range candidate {
				index, err := rand.Int(rand.Reader, bound)
				if err != nil {
					return "", err
				}
				candidate[i] = alphabet[index.Int64()]
			}
			value := string(candidate)
			if strings.ContainsAny(value, alphabet[:26]) && strings.ContainsAny(value, alphabet[26:52]) &&
				strings.ContainsAny(value, alphabet[52:62]) && strings.ContainsAny(value, alphabet[62:]) {
				return value, nil
			}
		}
	case pw == "":
		return "", invalid(api.FieldError{Field: "password", Message: "is required unless generate_password is true"})
	}
	return pw, nil
}

// canonGrants rewrites each grant's privileges to the canonical form (preset
// name, or the allowlisted list in fixed order) so equal sets compare equal.
func canonGrants(gs []grantReq) []grantReq {
	out := slices.Clone(gs)
	for i := range out {
		if p, err := db.ParsePrivileges(out[i].Privileges); err == nil { // validated by Bind
			out[i].Privileges, _ = p.Canonical()
		}
	}
	return out
}

// resolveGrants validates that each requested database is active and appears once.
// It returns the live database names indexed by panel ID.
func (d *databaseRegistry) resolveGrants(gs []grantReq) (map[int64]string, error) {
	names := map[int64]string{}
	var bad []api.FieldError
	for i, g := range gs {
		if _, dup := names[g.DatabaseID]; dup {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("grants[%d].database_id", i), Message: "is duplicated"})
			continue
		}
		var name string
		err := d.db.QueryRow(`SELECT name FROM databases WHERE id = ? AND deletion_state = ?`, g.DatabaseID, registryDeletionNone).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("grants[%d].database_id", i), Message: "does not exist"})
			continue
		}
		if err != nil {
			return nil, err
		}
		names[g.DatabaseID] = name
	}
	if len(bad) > 0 {
		return nil, invalid(bad...)
	}
	return names, nil
}

func (d *databaseRegistry) createDBUser(in dbUserReq) (*DBUser, error) {
	if in.Host == "" {
		in.Host = "localhost"
	}
	pw, err := password(in.Password, in.Generate)
	if err != nil {
		return nil, err
	}
	in.Grants = canonGrants(in.Grants)
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (*DBUser, error) {
		names, err := d.resolveGrants(in.Grants)
		if err != nil {
			return nil, err
		}
		var n int
		if err := d.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE name = ? AND host = ?`, in.Name, in.Host).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, conflict("name", "already exists")
		}
		// Dropping the user also drops whatever grants were applied.
		plan := newStepPlan(ctx, helperErr)
		plan.callWithErr("create user "+in.Name+"@"+in.Host,
			func(err error) error { return dbHelperErr(err, "name") },
			func(ctx context.Context) error {
				return d.h.DBUserCreate(ctx, rpc.DBUserArgs{User: in.Name, Host: in.Host, Password: pw})
			},
			func(ctx context.Context) error {
				return d.h.DBUserDrop(ctx, rpc.DBUserRef{User: in.Name, Host: in.Host})
			})
		for _, g := range in.Grants {
			g := g
			dbName := names[g.DatabaseID]
			plan.call("grant "+dbName+" to "+in.Name+"@"+in.Host,
				func(ctx context.Context) error {
					return d.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: dbName, User: in.Name, Host: in.Host, Privileges: g.Privileges})
				},
				nil)
		}
		var id int64
		plan.do("insert user row", func() (err error) { id, err = d.insertUser(in); return err }, nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		user, err := d.getUser(strconv.FormatInt(id, 10))
		if err != nil {
			return nil, err
		}
		if in.Generate {
			user.Password = pw
		}
		return user, nil
	})
}

func (d *databaseRegistry) insertUser(in dbUserReq) (int64, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	res, err := tx.Exec(`INSERT INTO db_users (name, host, created_at, updated_at) VALUES (?, ?, ?, ?)`, in.Name, in.Host, now, now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := insertUserGrants(tx, id, in.Grants); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (d *databaseRegistry) setDBUserPassword(id string, in dbPasswordReq) (*DBUser, error) {
	pw, err := password(in.Password, in.Generate)
	if err != nil {
		return nil, err
	}
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (*DBUser, error) {
		u, err := d.getMutableUser(id)
		if err != nil {
			return nil, err
		}
		if err := d.h.DBUserSetPassword(ctx, rpc.DBUserArgs{User: u.Name, Host: u.Host, Password: pw}); err != nil {
			return nil, helperErr(err)
		}
		if _, err := d.db.Exec(`UPDATE db_users SET updated_at = ? WHERE id = ?`, time.Now().Unix(), u.ID); err != nil {
			return nil, err
		}
		user, err := d.getUser(id)
		if err != nil {
			return nil, err
		}
		if in.Generate {
			user.Password = pw
		}
		return user, nil
	})
}

// setDBUserGrants replaces the live grants before saving the registry.
// If a step fails, previously attempted grant changes are restored.
func (d *databaseRegistry) setDBUserGrants(id string, grants []grantReq) (*DBUser, error) {
	grants = canonGrants(grants)
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (*DBUser, error) {
		u, err := d.getMutableUser(id)
		if err != nil {
			return nil, err
		}
		names, err := d.resolveGrants(grants)
		if err != nil {
			return nil, err
		}
		old := make(map[int64]userGrant, len(u.Grants))
		for _, grant := range u.Grants {
			if err := grant.databaseDeletionState.requireActive(); err != nil {
				return nil, err
			}
			old[grant.DatabaseID] = grant
		}
		want := map[int64]string{}
		for _, g := range grants {
			want[g.DatabaseID] = g.Privileges
		}
		// Each change's inverse is recorded before its call, so a call that
		// fails part-way is restored too.
		restore := func(dbID int64, name string) func(context.Context) error {
			if g, ok := old[dbID]; ok {
				privs := g.Privileges
				return func(ctx context.Context) error {
					return d.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: name, User: u.Name, Host: u.Host, Privileges: privs})
				}
			}
			return func(ctx context.Context) error {
				return d.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: name, User: u.Name, Host: u.Host})
			}
		}
		plan := newStepPlan(ctx, helperErr)
		for _, g := range grants {
			if old[g.DatabaseID].Privileges == g.Privileges {
				continue
			}
			g := g
			name := names[g.DatabaseID]
			plan.callReversible("set grant on "+name+" for "+u.Name+"@"+u.Host,
				func(ctx context.Context) error {
					return d.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: name, User: u.Name, Host: u.Host, Privileges: g.Privileges})
				},
				restore(g.DatabaseID, name))
		}
		for _, g := range u.Grants {
			if _, keep := want[g.DatabaseID]; keep {
				continue
			}
			g := g
			plan.callReversible("revoke grant on "+g.Database+" for "+u.Name+"@"+u.Host,
				func(ctx context.Context) error {
					return d.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: g.Database, User: u.Name, Host: u.Host})
				},
				restore(g.DatabaseID, g.Database))
		}
		plan.do("replace grant rows", func() error { return d.replaceGrants(u.ID, grants) }, nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		return d.getUser(id)
	})
}

func (d *databaseRegistry) getMutableUser(id string) (*DBUser, error) {
	u, err := d.getUser(id)
	if err != nil {
		return nil, err
	}
	if err := u.deletionState.requireActive(); err != nil {
		return nil, err
	}
	return u, nil
}

func (d *databaseRegistry) replaceGrants(userID int64, gs []grantReq) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM db_grants WHERE user_id = ?`, userID); err != nil {
		return err
	}
	if err := insertUserGrants(tx, userID, gs); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE db_users SET updated_at = ? WHERE id = ?`, time.Now().Unix(), userID); err != nil {
		return err
	}
	return tx.Commit()
}

func insertUserGrants(tx *sql.Tx, userID int64, grants []grantReq) error {
	for _, grant := range grants {
		if _, err := tx.Exec(`INSERT INTO db_grants (database_id, user_id, privileges) VALUES (?, ?, ?)`,
			grant.DatabaseID, userID, grant.Privileges); err != nil {
			return err
		}
	}
	return nil
}
