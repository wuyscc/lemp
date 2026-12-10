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
	Type registryKind `json:"type" validate:"required,oneof=database user"`
	Name string       `json:"name" validate:"required,max=64"`
	Host string       `json:"host" validate:"omitempty,db_host"` // users only; default localhost
}

type registryKind string

const (
	registryDatabase registryKind = "database"
	registryUser     registryKind = "user"
)

// registryObject identifies a database by name and an account by both name
// and host. The same identity is used for discovery, sync, and adoption.
type registryObject struct {
	kind       registryKind
	name, host string
}

func (o registryObject) valid() bool {
	switch o.kind {
	case registryDatabase:
		return db.ValidName(o.name)
	case registryUser:
		return db.ValidUser(o.name) && db.ValidHost(o.host)
	default:
		return false
	}
}

type registeredObjects map[registryObject]bool

// registered reads both kinds of object in one registry snapshot, using the
// sync transaction when the newly imported objects need to be visible.
func registered(ctx context.Context, registry interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (registeredObjects, error) {
	r := make(registeredObjects)
	rows, err := registry.QueryContext(ctx, `SELECT name, NULL FROM databases UNION ALL SELECT name, host FROM db_users`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var host sql.NullString
		if err := rows.Scan(&name, &host); err != nil {
			return nil, err
		}
		if host.Valid {
			r[registryObject{kind: registryUser, name: name, host: host.String}] = true
		} else {
			r[registryObject{kind: registryDatabase, name: name}] = true
		}
	}
	return r, rows.Err()
}

func (d *dbs) live(c fiber.Ctx) error {
	view, err := d.liveRegistry()
	if err != nil {
		return err
	}
	return api.OK(c, view)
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

func (d *dbs) adopt(c fiber.Ctx) error {
	in, err := api.Bind[adoptReq](c)
	if err != nil {
		return err
	}
	out, err := d.adoptObject(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func (d *dbs) liveRegistry() (liveServer, error) {
	if err := d.needEngine(); err != nil {
		return liveServer{}, err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	inventory, err := d.listRegistryInventory(ctx)
	if err != nil {
		return liveServer{}, err
	}
	registry, err := registered(ctx, d.db)
	if err != nil {
		return liveServer{}, err
	}
	return inventory.project(registry), nil
}

type registryInventory rpc.DBListResult

func (d *dbs) listRegistryInventory(ctx context.Context) (registryInventory, error) {
	inventory, err := d.h.DBList(ctx)
	if err != nil {
		return registryInventory{}, helperErr(err)
	}
	return registryInventory(inventory), nil
}

func (inventory registryInventory) project(r registeredObjects) liveServer {
	out := liveServer{
		Databases: make([]liveDatabase, 0, len(inventory.Databases)),
		Users:     make([]liveUser, 0, len(inventory.Users)),
		Grants:    make([]liveGrant, 0, len(inventory.Grants)),
	}
	for _, x := range inventory.Databases {
		object := registryObject{kind: registryDatabase, name: x.Name}
		registered := r[object]
		out.Databases = append(out.Databases, liveDatabase{x.Name, x.Charset, x.Collation, registered, !registered && object.valid()})
	}
	for _, u := range inventory.Users {
		object := registryObject{kind: registryUser, name: u.User, host: u.Host}
		registered := r[object]
		out.Users = append(out.Users, liveUser{u.User, u.Host, registered, !registered && object.valid()})
	}
	for _, g := range inventory.Grants {
		out.Grants = append(out.Grants, liveGrant{g.DB, g.User, g.Host, g.Privileges})
	}
	return out
}

func (inventory registryInventory) ownedForImport() registryInventory {
	return registryInventory{
		Databases: slices.DeleteFunc(slices.Clone(inventory.Databases), func(x rpc.DBListDatabase) bool {
			object := registryObject{kind: registryDatabase, name: x.Name}
			return !x.Managed || !object.valid()
		}),
		Users: slices.DeleteFunc(slices.Clone(inventory.Users), func(u rpc.DBListUser) bool {
			object := registryObject{kind: registryUser, name: u.User, host: u.Host}
			return !u.Managed || !object.valid()
		}),
		Grants:    inventory.Grants,
		Ownership: inventory.Ownership,
	}
}

func (inventory registryInventory) selectObject(object registryObject) (registryInventory, rpc.DBAdoptArgs, error) {
	selected := registryInventory{Grants: inventory.Grants}
	if object.kind == registryDatabase {
		i := slices.IndexFunc(inventory.Databases, func(x rpc.DBListDatabase) bool { return x.Name == object.name })
		if i < 0 {
			return registryInventory{}, rpc.DBAdoptArgs{}, dbNotFound("database on the server")
		}
		selected.Databases = inventory.Databases[i : i+1]
		return selected, rpc.DBAdoptArgs{DB: object.name}, nil
	}
	i := slices.IndexFunc(inventory.Users, func(u rpc.DBListUser) bool { return u.User == object.name && u.Host == object.host })
	if i < 0 {
		return registryInventory{}, rpc.DBAdoptArgs{}, dbNotFound("user on the server")
	}
	selected.Users = inventory.Users[i : i+1]
	return selected, rpc.DBAdoptArgs{User: object.name, Host: object.host}, nil
}

func (d *dbs) reconcileRegistry(ctx context.Context) (liveServer, error) {
	inventory, err := d.listRegistryInventory(ctx)
	if err != nil {
		return liveServer{}, err
	}
	result, err := d.writeRegistryImport(ctx, inventory.ownedForImport(), false)
	if err != nil {
		return liveServer{}, err
	}
	return inventory.project(result.objects), nil
}

func (in adoptReq) object() registryObject {
	object := registryObject{kind: in.Type, name: in.Name}
	if object.kind == registryUser {
		object.host = in.Host
		if object.host == "" {
			object.host = "localhost"
		}
	}
	return object
}

func (d *dbs) adoptObject(in adoptReq) (any, error) {
	object := in.object()
	if !object.valid() {
		return nil, invalid(api.FieldError{Field: "name", Message: "is not a valid or allowed " + string(object.kind) + " name (reserved and system names cannot be adopted)"})
	}
	if err := d.needEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&d.mu, func(ctx context.Context) (any, error) {
		registry, err := registered(ctx, d.db)
		if err != nil {
			return nil, err
		}
		if registry[object] {
			return nil, conflict("name", "is already managed by the panel")
		}
		inventory, err := d.listRegistryInventory(ctx)
		if err != nil {
			return nil, err
		}
		selected, claim, err := inventory.selectObject(object)
		if err != nil {
			return nil, err
		}
		id, err := d.importClaimedObject(ctx, selected, claim)
		if err != nil {
			return nil, err
		}
		s := strconv.FormatInt(id, 10)
		if object.kind == registryDatabase {
			return d.getDB(s)
		}
		return d.getUser(s)
	})
}

type registryImportResult struct {
	objects   registeredObjects // snapshot for sync
	adoptedID int64             // new row for explicit adoption
}

// importClaimedObject records ownership before writing the selected object
// and its grants, so a helper call never holds the SQLite connection.
// If the local write fails, adoption can repeat the idempotent claim, or sync
// can import the object from the ledger.
func (d *dbs) importClaimedObject(ctx context.Context, selected registryInventory, claim rpc.DBAdoptArgs) (int64, error) {
	if err := d.h.DBAdopt(ctx, claim); err != nil {
		return 0, helperErr(err)
	}
	result, err := d.writeRegistryImport(ctx, selected, true)
	if err != nil {
		log.Printf("save adopted database registry entry: %v", err)
		return 0, api.Err(fiber.StatusInternalServerError, "internal",
			"Ownership was recorded, but the panel could not save the registry entry. Retry adoption or sync the database registry.")
	}
	return result.adoptedID, nil
}

func (d *dbs) writeRegistryImport(ctx context.Context, selected registryInventory, adopting bool) (registryImportResult, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return registryImportResult{}, err
	}
	defer tx.Rollback()
	if !adopting {
		if err := completeRegistryDeletions(ctx, tx, selected.Ownership); err != nil {
			return registryImportResult{}, err
		}
	}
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
				AND d.deletion_state = '' AND u.deletion_state = ''
			ON CONFLICT (database_id, user_id) DO NOTHING`, privs, g.DB, g.User, g.Host); err != nil {
			return err
		}
	}
	return nil
}
