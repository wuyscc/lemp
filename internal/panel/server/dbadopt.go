package server

import (
	"context"
	"database/sql"
	"slices"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

// liveDatabase and friends show the server's real contents against the panel's registry.
type liveDatabase struct {
	Name       string `json:"name"`
	Charset    string `json:"charset"`
	Collation  string `json:"collation"`
	Registered bool   `json:"registered"` // in the panel registry
	Adoptable  bool   `json:"adoptable"`  // not registered and the name passes the validator
}

type liveUser struct {
	User       string `json:"user"`
	Host       string `json:"host"`
	Registered bool   `json:"registered"`
	Adoptable  bool   `json:"adoptable"`
}

type liveGrant struct {
	Database   string   `json:"database"`
	User       string   `json:"user"`
	Host       string   `json:"host"`
	Privileges []string `json:"privileges"`
}

type liveServer struct {
	Databases []liveDatabase `json:"databases"`
	Users     []liveUser     `json:"users"`
	Grants    []liveGrant    `json:"grants"`
}

type adoptReq struct {
	Type string `json:"type" validate:"required,oneof=database user"`
	Name string `json:"name" validate:"required,max=64"`
	Host string `json:"host" validate:"omitempty,db_host"` // users only; default localhost
}

type registeredObjects struct {
	databases map[string]bool
	users     map[string]bool
}

func (r registeredObjects) hasUser(name, host string) bool {
	return r.users[db.OwnedUser(name, host)]
}

func validRegistryUser(name, host string) bool {
	return db.ValidUser(name) && db.ValidHost(host)
}

// registered reads both kinds of object in one registry snapshot, using the
// sync transaction when the newly imported objects need to be visible.
func registered(ctx context.Context, registry interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (registeredObjects, error) {
	r := registeredObjects{databases: map[string]bool{}, users: map[string]bool{}}
	rows, err := registry.QueryContext(ctx, `SELECT name, NULL FROM databases UNION ALL SELECT name, host FROM db_users`)
	if err != nil {
		return registeredObjects{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var host sql.NullString
		if err := rows.Scan(&name, &host); err != nil {
			return registeredObjects{}, err
		}
		if host.Valid {
			r.users[db.OwnedUser(name, host.String)] = true
		} else {
			r.databases[name] = true
		}
	}
	return r, rows.Err()
}

// live lists the real server through the rpc.
func (d *dbs) live(c fiber.Ctx) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	inventory, err := d.h.DBList(ctx)
	if err != nil {
		return helperErr(err)
	}
	registry, err := registered(ctx, d.db)
	if err != nil {
		return err
	}
	return api.OK(c, registry.project(inventory))
}

func (r registeredObjects) project(inventory rpc.DBListResult) liveServer {
	out := liveServer{
		Databases: make([]liveDatabase, 0, len(inventory.Databases)),
		Users:     make([]liveUser, 0, len(inventory.Users)),
		Grants:    make([]liveGrant, 0, len(inventory.Grants)),
	}
	for _, x := range inventory.Databases {
		reg := r.databases[x.Name]
		out.Databases = append(out.Databases, liveDatabase{x.Name, x.Charset, x.Collation, reg, !reg && db.ValidName(x.Name)})
	}
	for _, u := range inventory.Users {
		reg := r.hasUser(u.User, u.Host)
		ok := !reg && validRegistryUser(u.User, u.Host)
		out.Users = append(out.Users, liveUser{u.User, u.Host, reg, ok})
	}
	for _, g := range inventory.Grants {
		out.Grants = append(out.Grants, liveGrant{g.DB, g.User, g.Host, g.Privileges})
	}
	return out
}

func (d *dbs) syncRegistry(c fiber.Ctx) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	view, err := mutateResult(&d.mu, d.reconcileRegistry)
	if err != nil {
		return err
	}
	return api.OK(c, view)
}

func (d *dbs) reconcileRegistry(ctx context.Context) (liveServer, error) {
	inventory, err := d.h.DBList(ctx)
	if err != nil {
		return liveServer{}, helperErr(err)
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return liveServer{}, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, x := range inventory.Databases {
		if !x.Managed || !db.ValidName(x.Name) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name) DO NOTHING`, x.Name, x.Charset, x.Collation, now); err != nil {
			return liveServer{}, err
		}
	}
	for _, u := range inventory.Users {
		if !u.Managed || !validRegistryUser(u.User, u.Host) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO db_users (name, host, created_at, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name, host) DO NOTHING`, u.User, u.Host, now, now); err != nil {
			return liveServer{}, err
		}
	}
	if err := importGrants(ctx, tx, inventory.Grants); err != nil {
		return liveServer{}, err
	}
	registry, err := registered(ctx, tx)
	if err != nil {
		return liveServer{}, err
	}
	if err := tx.Commit(); err != nil {
		return liveServer{}, err
	}
	return registry.project(inventory), nil
}

// adopt registers an object that already exists on the server: it checks the
// name against the shared validator, writes the registry row, then records
// the object in the helper's ownership ledger. If the helper refuses, the row
// is removed again (runSteps: a failed removal is logged and named in the error
// as an unfinished rollback). Existing grants between registered
// objects are imported so the registry matches the server.
func (d *dbs) adopt(c fiber.Ctx) error {
	in, err := api.Bind[adoptReq](c)
	if err != nil {
		return err
	}
	if in.Host == "" {
		in.Host = "localhost"
	}
	if in.Type == "database" && !db.ValidName(in.Name) {
		return invalid(api.FieldError{Field: "name", Message: "is not a valid or allowed database name (reserved and system names cannot be adopted)"})
	}
	if in.Type == "user" && !validRegistryUser(in.Name, in.Host) {
		return invalid(api.FieldError{Field: "name", Message: "is not a valid or allowed user name (reserved and system names cannot be adopted)"})
	}
	out, err := d.adoptObject(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (d *dbs) adoptObject(in adoptReq) (any, error) {
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (any, error) {
		registry, err := registered(ctx, d.db)
		if err != nil {
			return nil, err
		}
		if (in.Type == "database" && registry.databases[in.Name]) || (in.Type == "user" && registry.hasUser(in.Name, in.Host)) {
			return nil, conflict("name", "is already managed by the panel")
		}
		l, err := d.h.DBList(ctx)
		if err != nil {
			return nil, helperErr(err)
		}
		now := time.Now().Unix()
		var insert, remove string
		var insertArgs []any
		var args rpc.DBAdoptArgs
		switch in.Type {
		case "database":
			i := slices.IndexFunc(l.Databases, func(x rpc.DBListDatabase) bool { return x.Name == in.Name })
			if i < 0 {
				return nil, dbNotFound("database on the server")
			}
			x := l.Databases[i]
			insert, remove = `INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)`, `DELETE FROM databases WHERE id = ?`
			insertArgs, args = []any{x.Name, x.Charset, x.Collation, now}, rpc.DBAdoptArgs{DB: in.Name}
		default:
			if !slices.ContainsFunc(l.Users, func(x rpc.DBListUser) bool { return x.User == in.Name && x.Host == in.Host }) {
				return nil, dbNotFound("user on the server")
			}
			insert, remove = `INSERT INTO db_users (name, host, created_at, updated_at) VALUES (?, ?, ?, ?)`, `DELETE FROM db_users WHERE id = ?`
			insertArgs, args = []any{in.Name, in.Host, now, now}, rpc.DBAdoptArgs{User: in.Name, Host: in.Host}
		}
		var id int64
		plan := newStepPlan(ctx, helperErr)
		plan.do("insert registry row for "+in.Name, func() error {
			res, err := d.db.Exec(insert, insertArgs...)
			if err == nil {
				id = lastID(res)
			}
			return err
		}, func(context.Context) error { _, err := d.db.Exec(remove, id); return err })
		plan.call("adopt "+in.Name+" on the server", func(ctx context.Context) error { return d.h.DBAdopt(ctx, args) }, nil)
		if err := plan.run(); err != nil {
			return nil, err
		}
		if err := importGrants(ctx, d.db, l.Grants); err != nil {
			return nil, err
		}
		s := strconv.FormatInt(id, 10)
		if in.Type == "database" {
			return d.getDB(s)
		}
		return d.getUser(s)
	})
}

func lastID(r sql.Result) int64 { id, _ := r.LastInsertId(); return id }

// importGrants registers live grants whose database and user are both in the
// registry and not yet recorded there.
func importGrants(ctx context.Context, registry interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, grants []rpc.DBListGrant) error {
	for _, g := range grants {
		privs, ok := db.ClassifyLive(g.Privileges)
		if !ok {
			continue
		}
		if _, err := registry.ExecContext(ctx, `INSERT INTO db_grants (database_id, user_id, privileges)
			SELECT d.id, u.id, ? FROM databases d, db_users u WHERE d.name = ? AND u.name = ? AND u.host = ?
			ON CONFLICT (database_id, user_id) DO NOTHING`, privs, g.DB, g.User, g.Host); err != nil {
			return err
		}
	}
	return nil
}
