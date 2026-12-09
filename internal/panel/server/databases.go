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

// Database is a panel-managed database. Grants list the panel users with access.
type Database struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Charset   string    `json:"charset"`
	Collation string    `json:"collation"`
	Grants    []dbGrant `json:"grants"`
	CreatedAt time.Time `json:"created_at"`
}

type dbGrant struct {
	UserID     int64  `json:"user_id"`
	User       string `json:"user"`
	Host       string `json:"host"`
	Privileges string `json:"privileges"`
}

// DBUser is a panel-managed database user. Password is set only in the
// response that generated it; the panel never stores it.
type DBUser struct {
	ID        int64       `json:"id"`
	Name      string      `json:"name"`
	Host      string      `json:"host"`
	Grants    []userGrant `json:"grants"`
	Password  string      `json:"password,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

type userGrant struct {
	DatabaseID int64  `json:"database_id"`
	Database   string `json:"database"`
	Privileges string `json:"privileges"`
}

type dbReq struct {
	Name      string `json:"name" validate:"required,db_name"`
	Charset   string `json:"charset" validate:"omitempty,oneof=utf8mb4 latin1"`
	Collation string `json:"collation" validate:"max=64"` // "" = charset default
}

type grantReq struct {
	DatabaseID int64  `json:"database_id" validate:"required,min=1"`
	Privileges string `json:"privileges" validate:"required,max=400,db_privileges"` // preset or privilege list; stored canonical
}

type dbUserReq struct {
	Name     string     `json:"name" validate:"required,db_user"`
	Host     string     `json:"host" validate:"omitempty,db_host"` // default localhost
	Password string     `json:"password" validate:"omitempty,db_password"`
	Generate bool       `json:"generate_password"`
	Grants   []grantReq `json:"grants" validate:"max=100,dive"`
}

type dbPasswordReq struct {
	Password string `json:"password" validate:"omitempty,db_password"`
	Generate bool   `json:"generate_password"`
}

type grantsReq struct {
	Grants []grantReq `json:"grants" validate:"max=100,dive"`
}

type dbs struct {
	db  *sql.DB
	env *state.Env
	h   *rpc.Client
	mu  sync.Mutex // serialises mutations so registry and server stay in step
}

var (
	dbSort     = []string{"name", "charset", "created_at"}
	dbUserSort = []string{"name", "host", "created_at", "updated_at"}
)

func dbNotFound(what string) error {
	return api.Err(fiber.StatusNotFound, "not_found", what+" not found")
}

func invalid(fields ...api.FieldError) error {
	return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: fields}
}

func conflict(field, msg string) error {
	return &api.Error{Status: fiber.StatusConflict, Code: "conflict", Message: "the " + field + " already exists",
		Fields: []api.FieldError{{Field: field, Message: msg}}}
}

// dbHelperErr maps "already exists on the server" to 409 on field; the
// rest as helperErr.
func dbHelperErr(err error, field string) error {
	var he *rpc.Error
	if errors.As(err, &he) && rpc.DBConflictCode(he.Code) {
		log.Printf("helper call failed: %v", err)
		return conflict(field, "already exists on the database server")
	}
	return helperErr(err)
}

func (d *dbs) needEngine() error {
	if d.env.DB.Engine == "" {
		return api.Err(fiber.StatusConflict, "db_not_installed", "no database server is installed")
	}
	return nil
}

func ctxHelper() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), helperTimeout)
}

func likeArg(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func parseID(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0
}

// --- server info ---

func (d *dbs) info(c fiber.Ctx) error {
	return api.OK(c, struct {
		Engine string `json:"engine"`
		db.Rules
	}{d.env.DB.Engine, db.GetRules()})
}

// --- databases ---

func (d *dbs) getDB(id string) (*Database, error) {
	n, ok := parseID(id)
	if !ok {
		return nil, dbNotFound("database")
	}
	x := &Database{}
	var created int64
	err := d.db.QueryRow(`SELECT id, name, charset, collation, created_at FROM databases WHERE id = ?`, n).
		Scan(&x.ID, &x.Name, &x.Charset, &x.Collation, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, dbNotFound("database")
	}
	if err != nil {
		return nil, err
	}
	x.CreatedAt = time.Unix(created, 0).UTC()
	return x, d.loadDBGrants(x)
}

func (d *dbs) loadDBGrants(x *Database) error {
	rows, err := d.db.Query(`SELECT u.id, u.name, u.host, g.privileges FROM db_grants g JOIN db_users u ON u.id = g.user_id
		WHERE g.database_id = ? ORDER BY u.name`, x.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	x.Grants = []dbGrant{}
	for rows.Next() {
		var g dbGrant
		if err := rows.Scan(&g.UserID, &g.User, &g.Host, &g.Privileges); err != nil {
			return err
		}
		x.Grants = append(x.Grants, g)
	}
	return rows.Err()
}

func (d *dbs) listDBs(c fiber.Ctx) error {
	q, err := api.ParseList(c, dbSort, []string{"charset", "user_id"}, "name")
	if err != nil {
		return err
	}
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
		return err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := d.db.Query(`SELECT id, name, charset, collation, created_at FROM databases WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return err
	}
	out := []*Database{}
	for rows.Next() {
		x := &Database{}
		var created int64
		if err := rows.Scan(&x.ID, &x.Name, &x.Charset, &x.Collation, &created); err != nil {
			rows.Close()
			return err
		}
		x.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, x := range out {
		if err := d.loadDBGrants(x); err != nil {
			return err
		}
	}
	return api.List(c, out, q, total)
}

func (d *dbs) showDB(c fiber.Ctx) error {
	x, err := d.getDB(c.Params("id"))
	if err != nil {
		return err
	}
	return api.OK(c, x)
}

func (d *dbs) createDB(c fiber.Ctx) error {
	in, err := api.Bind[dbReq](c)
	if err != nil {
		return err
	}
	if in.Charset == "" {
		in.Charset = "utf8mb4"
	}
	if in.Collation == "" {
		in.Collation = db.Charsets[in.Charset][0]
	}
	if !db.ValidCollation(in.Charset, in.Collation) {
		return invalid(api.FieldError{Field: "collation", Message: "is not supported for charset " + in.Charset})
	}
	x, err := d.createDatabase(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: x})
}

func (d *dbs) createDatabase(in dbReq) (*Database, error) {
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

// removeDB drops a registered database. ?confirm= must equal its name.
// Grants are revoked first: DROP DATABASE keeps them, and a later database
// with the same name would inherit them.
func (d *dbs) removeDB(c fiber.Ctx) error {
	if err := d.deleteDatabase(c.Params("id"), c.Query("confirm")); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (d *dbs) deleteDatabase(id, confirm string) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	return mutate(&d.mu, func(ctx context.Context) error {
		x, err := d.getDB(id)
		if err != nil {
			return err
		}
		if confirm != x.Name {
			return invalid(api.FieldError{Field: "confirm", Message: "must equal the database name"})
		}
		// Each revoke's inverse is recorded before its call, so one that fails
		// part-way is restored too.
		plan := newStepPlan(ctx, helperErr)
		for _, g := range x.Grants {
			g := g
			plan.callReversible("revoke "+x.Name+" from "+g.User+"@"+g.Host,
				func(ctx context.Context) error {
					return d.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: x.Name, User: g.User, Host: g.Host})
				},
				func(ctx context.Context) error {
					return d.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: x.Name, User: g.User, Host: g.Host, Privileges: g.Privileges})
				})
		}
		plan.call("drop database "+x.Name,
			func(ctx context.Context) error { return d.h.DBDrop(ctx, rpc.DBNameArgs{Name: x.Name}) },
			nil)
		if err := plan.run(); err != nil {
			return err
		}
		if _, err := d.db.Exec(`DELETE FROM databases WHERE id = ?`, x.ID); err != nil {
			log.Printf("databases: %s dropped on the server but registry delete failed: %v", x.Name, err)
			return err
		}
		return nil
	})
}

// --- users ---

func (d *dbs) getUser(id string) (*DBUser, error) {
	n, ok := parseID(id)
	if !ok {
		return nil, dbNotFound("database user")
	}
	u := &DBUser{}
	var created, updated int64
	err := d.db.QueryRow(`SELECT id, name, host, created_at, updated_at FROM db_users WHERE id = ?`, n).
		Scan(&u.ID, &u.Name, &u.Host, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, dbNotFound("database user")
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt, u.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return u, d.loadUserGrants(u)
}

func (d *dbs) loadUserGrants(u *DBUser) error {
	rows, err := d.db.Query(`SELECT x.id, x.name, g.privileges FROM db_grants g JOIN databases x ON x.id = g.database_id
		WHERE g.user_id = ? ORDER BY x.name`, u.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	u.Grants = []userGrant{}
	for rows.Next() {
		var g userGrant
		if err := rows.Scan(&g.DatabaseID, &g.Database, &g.Privileges); err != nil {
			return err
		}
		u.Grants = append(u.Grants, g)
	}
	return rows.Err()
}

func (d *dbs) listUsers(c fiber.Ctx) error {
	q, err := api.ParseList(c, dbUserSort, []string{"host", "database_id"}, "name")
	if err != nil {
		return err
	}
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
		return err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := d.db.Query(`SELECT id, name, host, created_at, updated_at FROM db_users WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return err
	}
	out := []*DBUser{}
	for rows.Next() {
		u := &DBUser{}
		var created, updated int64
		if err := rows.Scan(&u.ID, &u.Name, &u.Host, &created, &updated); err != nil {
			rows.Close()
			return err
		}
		u.CreatedAt, u.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, u := range out {
		if err := d.loadUserGrants(u); err != nil {
			return err
		}
	}
	return api.List(c, out, q, total)
}

func (d *dbs) showUser(c fiber.Ctx) error {
	u, err := d.getUser(c.Params("id"))
	if err != nil {
		return err
	}
	return api.OK(c, u)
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

// resolveGrants checks that every database exists and appears once; it
// returns database names by id.
func (d *dbs) resolveGrants(gs []grantReq) (map[int64]string, error) {
	names := map[int64]string{}
	var bad []api.FieldError
	for i, g := range gs {
		if _, dup := names[g.DatabaseID]; dup {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("grants[%d].database_id", i), Message: "is duplicated"})
			continue
		}
		var name string
		err := d.db.QueryRow(`SELECT name FROM databases WHERE id = ?`, g.DatabaseID).Scan(&name)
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

func (d *dbs) createUser(c fiber.Ctx) error {
	in, err := api.Bind[dbUserReq](c)
	if err != nil {
		return err
	}
	if in.Host == "" {
		in.Host = "localhost"
	}
	pw, err := password(in.Password, in.Generate)
	if err != nil {
		return err
	}
	in.Grants = canonGrants(in.Grants)
	u, err := d.createDBUser(in, pw)
	if err != nil {
		return err
	}
	if in.Generate {
		u.Password = pw
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: u})
}

func (d *dbs) createDBUser(in dbUserReq, pw string) (*DBUser, error) {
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
		return d.getUser(strconv.FormatInt(id, 10))
	})
}

func (d *dbs) insertUser(in dbUserReq) (int64, error) {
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
	for _, g := range in.Grants {
		if _, err := tx.Exec(`INSERT INTO db_grants (database_id, user_id, privileges) VALUES (?, ?, ?)`, g.DatabaseID, id, g.Privileges); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (d *dbs) setPassword(c fiber.Ctx) error {
	in, err := api.Bind[dbPasswordReq](c)
	if err != nil {
		return err
	}
	pw, err := password(in.Password, in.Generate)
	if err != nil {
		return err
	}
	u, err := d.setDBUserPassword(c.Params("id"), pw)
	if err != nil {
		return err
	}
	if in.Generate {
		u.Password = pw
	}
	return api.OK(c, u)
}

func (d *dbs) setDBUserPassword(id, pw string) (*DBUser, error) {
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (*DBUser, error) {
		u, err := d.getUser(id)
		if err != nil {
			return nil, err
		}
		if err := d.h.DBUserSetPassword(ctx, rpc.DBUserArgs{User: u.Name, Host: u.Host, Password: pw}); err != nil {
			return nil, helperErr(err)
		}
		if _, err := d.db.Exec(`UPDATE db_users SET updated_at = ? WHERE id = ?`, time.Now().Unix(), u.ID); err != nil {
			return nil, err
		}
		return d.getUser(id)
	})
}

// putGrants replaces the user's grants. On a helper failure the grants
// already changed are restored (best effort) and the registry is unchanged.
func (d *dbs) putGrants(c fiber.Ctx) error {
	in, err := api.Bind[grantsReq](c)
	if err != nil {
		return err
	}
	u, err := d.setDBUserGrants(c.Params("id"), canonGrants(in.Grants))
	if err != nil {
		return err
	}
	return api.OK(c, u)
}

func (d *dbs) setDBUserGrants(id string, grants []grantReq) (*DBUser, error) {
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (*DBUser, error) {
		u, err := d.getUser(id)
		if err != nil {
			return nil, err
		}
		names, err := d.resolveGrants(grants)
		if err != nil {
			return nil, err
		}
		old := map[int64]userGrant{}
		for _, g := range u.Grants {
			old[g.DatabaseID] = g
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

func (d *dbs) replaceGrants(userID int64, gs []grantReq) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM db_grants WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, g := range gs {
		if _, err := tx.Exec(`INSERT INTO db_grants (database_id, user_id, privileges) VALUES (?, ?, ?)`, g.DatabaseID, userID, g.Privileges); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE db_users SET updated_at = ? WHERE id = ?`, time.Now().Unix(), userID); err != nil {
		return err
	}
	return tx.Commit()
}

// removeUser drops a registered user (its grants go with it).
func (d *dbs) removeUser(c fiber.Ctx) error {
	if err := d.deleteDBUser(c.Params("id")); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (d *dbs) deleteDBUser(id string) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	return mutate(&d.mu, func(ctx context.Context) error {
		u, err := d.getUser(id)
		if err != nil {
			return err
		}
		if err := d.h.DBUserDrop(ctx, rpc.DBUserRef{User: u.Name, Host: u.Host}); err != nil {
			return helperErr(err)
		}
		if _, err := d.db.Exec(`DELETE FROM db_users WHERE id = ?`, u.ID); err != nil {
			log.Printf("databases: user %s dropped on the server but registry delete failed: %v", u.Name, err)
			return err
		}
		return nil
	})
}
