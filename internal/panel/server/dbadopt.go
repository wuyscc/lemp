package server

import (
	"context"
	"database/sql"
	"errors"
	"log"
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
	selected := rpc.DBListResult{
		Databases: slices.DeleteFunc(slices.Clone(inventory.Databases), func(x rpc.DBListDatabase) bool {
			return !x.Managed || !db.ValidName(x.Name)
		}),
		Users: slices.DeleteFunc(slices.Clone(inventory.Users), func(u rpc.DBListUser) bool {
			return !u.Managed || !validRegistryUser(u.User, u.Host)
		}),
		Grants: inventory.Grants,
	}
	result, err := d.importRegistry(ctx, selected, nil)
	if err != nil {
		return liveServer{}, err
	}
	return result.objects.project(inventory), nil
}

// adopt registers an existing server object with the panel and claims it in
// the ownership ledger.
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
		inventory, err := d.h.DBList(ctx)
		if err != nil {
			return nil, helperErr(err)
		}
		selected := rpc.DBListResult{Grants: inventory.Grants}
		var args rpc.DBAdoptArgs
		switch in.Type {
		case "database":
			i := slices.IndexFunc(inventory.Databases, func(x rpc.DBListDatabase) bool { return x.Name == in.Name })
			if i < 0 {
				return nil, dbNotFound("database on the server")
			}
			selected.Databases = inventory.Databases[i : i+1]
			args = rpc.DBAdoptArgs{DB: in.Name}
		default:
			i := slices.IndexFunc(inventory.Users, func(x rpc.DBListUser) bool { return x.User == in.Name && x.Host == in.Host })
			if i < 0 {
				return nil, dbNotFound("user on the server")
			}
			selected.Users = inventory.Users[i : i+1]
			args = rpc.DBAdoptArgs{User: in.Name, Host: in.Host}
		}
		imported, err := d.importRegistry(ctx, selected, &args)
		if err != nil {
			return nil, err
		}
		s := strconv.FormatInt(imported.adoptedID, 10)
		if in.Type == "database" {
			return d.getDB(s)
		}
		return d.getUser(s)
	})
}

type registryImportResult struct {
	objects   registeredObjects // snapshot for sync
	adoptedID int64             // new row for explicit adoption
}

// importRegistry writes selected objects and their grants together. Adoption
// records ownership first so a helper call never holds the SQLite connection.
// If the local write fails, adoption can repeat the idempotent claim, or sync
// can import the object from the ledger.
func (d *dbs) importRegistry(ctx context.Context, selected rpc.DBListResult, adopt *rpc.DBAdoptArgs) (registryImportResult, error) {
	if adopt != nil {
		if err := d.h.DBAdopt(ctx, *adopt); err != nil {
			return registryImportResult{}, helperErr(err)
		}
	}
	result, err := d.writeRegistryImport(ctx, selected, adopt != nil)
	if err != nil && adopt != nil {
		log.Printf("save adopted database registry entry: %v", err)
		return registryImportResult{}, api.Err(fiber.StatusInternalServerError, "internal",
			"Ownership was recorded, but the panel could not save the registry entry. Retry adoption or sync the database registry.")
	}
	return result, err
}

func (d *dbs) writeRegistryImport(ctx context.Context, selected rpc.DBListResult, adopting bool) (registryImportResult, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return registryImportResult{}, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var result registryImportResult
	for _, x := range selected.Databases {
		err := tx.QueryRowContext(ctx, `INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name) DO NOTHING RETURNING id`, x.Name, x.Charset, x.Collation, now).Scan(&result.adoptedID)
		if err != nil && (adopting || !errors.Is(err, sql.ErrNoRows)) {
			return registryImportResult{}, err
		}
	}
	for _, u := range selected.Users {
		err := tx.QueryRowContext(ctx, `INSERT INTO db_users (name, host, created_at, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name, host) DO NOTHING RETURNING id`, u.User, u.Host, now, now).Scan(&result.adoptedID)
		if err != nil && (adopting || !errors.Is(err, sql.ErrNoRows)) {
			return registryImportResult{}, err
		}
	}
	if err := importGrants(ctx, tx, selected.Grants); err != nil {
		return registryImportResult{}, err
	}
	if !adopting {
		result.objects, err = registered(ctx, tx)
		if err != nil {
			return registryImportResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return registryImportResult{}, err
	}
	return result, nil
}

// importGrants registers live grants whose database and user are both in the
// registry and not yet recorded there.
func importGrants(ctx context.Context, registry *sql.Tx, grants []rpc.DBListGrant) error {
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
