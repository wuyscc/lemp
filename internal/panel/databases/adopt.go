package databases

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"slices"
	"strconv"
	"time"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// LiveDatabase and friends show the server's real contents against the panel's registry.
type LiveDatabase struct {
	Name       string `json:"name"`
	Charset    string `json:"charset"`
	Collation  string `json:"collation"`
	Registered bool   `json:"registered"` // in the panel registry
	Adoptable  bool   `json:"adoptable"`  // not registered and the name passes the validator
}

type LiveUser struct {
	User       string `json:"user"`
	Host       string `json:"host"`
	Registered bool   `json:"registered"`
	Adoptable  bool   `json:"adoptable"`
}

type LiveGrant struct {
	Database   string   `json:"database"`
	User       string   `json:"user"`
	Host       string   `json:"host"`
	Privileges []string `json:"privileges"`
}

type LiveServer struct {
	Databases []LiveDatabase `json:"databases"`
	Users     []LiveUser     `json:"users"`
	Grants    []LiveGrant    `json:"grants"`
}

// AdoptRequest is the input for adopting an unmanaged database or user.
type AdoptRequest struct {
	Type RegistryKind `json:"type" validate:"required,oneof=database user"`
	Name string       `json:"name" validate:"required,max=64"`
	Host string       `json:"host" validate:"omitempty,db_host"` // users only; default localhost
}

// RegistryKind identifies whether a registry object is a database or user.
type RegistryKind string

const (
	RegistryDatabase RegistryKind = "database"
	RegistryUser     RegistryKind = "user"
)

// registryObject identifies a database by name and an account by both name
// and host. The same identity is used for discovery, sync, and adoption.
type registryObject struct {
	kind       RegistryKind
	name, host string
}

func (o registryObject) valid() bool {
	switch o.kind {
	case RegistryDatabase:
		return db.ValidName(o.name)
	case RegistryUser:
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
	reg := make(registeredObjects)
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
			reg[registryObject{kind: RegistryUser, name: name, host: host.String}] = true
		} else {
			reg[registryObject{kind: RegistryDatabase, name: name}] = true
		}
	}
	return reg, rows.Err()
}

// LiveRegistry inspects the live database server and compares it to the panel registry.
func (r *Registry) LiveRegistry() (LiveServer, error) {
	if err := r.requireEngine(); err != nil {
		return LiveServer{}, err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	inventory, err := r.listRegistryInventory(ctx)
	if err != nil {
		return LiveServer{}, err
	}
	reg, err := registered(ctx, r.db)
	if err != nil {
		return LiveServer{}, err
	}
	return inventory.project(reg), nil
}

type registryInventory rpc.DBListResult

func (r *Registry) listRegistryInventory(ctx context.Context) (registryInventory, error) {
	inventory, err := r.h.DBList(ctx)
	if err != nil {
		return registryInventory{}, helperFailure(err)
	}
	return registryInventory(inventory), nil
}

func (inventory registryInventory) project(reg registeredObjects) LiveServer {
	out := LiveServer{
		Databases: make([]LiveDatabase, 0, len(inventory.Databases)),
		Users:     make([]LiveUser, 0, len(inventory.Users)),
		Grants:    make([]LiveGrant, 0, len(inventory.Grants)),
	}
	for _, x := range inventory.Databases {
		object := registryObject{kind: RegistryDatabase, name: x.Name}
		isReg := reg[object]
		out.Databases = append(out.Databases, LiveDatabase{x.Name, x.Charset, x.Collation, isReg, !isReg && object.valid()})
	}
	for _, u := range inventory.Users {
		object := registryObject{kind: RegistryUser, name: u.User, host: u.Host}
		isReg := reg[object]
		out.Users = append(out.Users, LiveUser{u.User, u.Host, isReg, !isReg && object.valid()})
	}
	for _, g := range inventory.Grants {
		out.Grants = append(out.Grants, LiveGrant{g.DB, g.User, g.Host, g.Privileges})
	}
	return out
}

func (inventory registryInventory) ownedForImport() registryInventory {
	return registryInventory{
		Databases: slices.DeleteFunc(slices.Clone(inventory.Databases), func(x rpc.DBListDatabase) bool {
			object := registryObject{kind: RegistryDatabase, name: x.Name}
			return !x.Managed || !object.valid()
		}),
		Users: slices.DeleteFunc(slices.Clone(inventory.Users), func(u rpc.DBListUser) bool {
			object := registryObject{kind: RegistryUser, name: u.User, host: u.Host}
			return !u.Managed || !object.valid()
		}),
	}
}

func (inventory registryInventory) selectObject(object registryObject) (registryInventory, rpc.DBAdoptArgs, error) {
	selected := registryInventory{Grants: inventory.Grants}
	if object.kind == RegistryDatabase {
		i := slices.IndexFunc(inventory.Databases, func(x rpc.DBListDatabase) bool { return x.Name == object.name })
		if i < 0 {
			return registryInventory{}, rpc.DBAdoptArgs{}, notFound("database on the server")
		}
		selected.Databases = inventory.Databases[i : i+1]
		return selected, rpc.DBAdoptArgs{DB: object.name}, nil
	}
	i := slices.IndexFunc(inventory.Users, func(u rpc.DBListUser) bool { return u.User == object.name && u.Host == object.host })
	if i < 0 {
		return registryInventory{}, rpc.DBAdoptArgs{}, notFound("user on the server")
	}
	selected.Users = inventory.Users[i : i+1]
	return selected, rpc.DBAdoptArgs{User: object.name, Host: object.host}, nil
}

// SyncRegistry finalizes pending deletions and imports owned objects into SQLite.
func (r *Registry) SyncRegistry() (LiveServer, error) {
	if err := r.requireEngine(); err != nil {
		return LiveServer{}, err
	}
	return mutateResult(&r.mu, func(ctx context.Context) (LiveServer, error) {
		inventory, err := r.listRegistryInventory(ctx)
		if err != nil {
			return LiveServer{}, err
		}
		objects, err := r.importOwnedObjects(ctx, inventory)
		if err != nil {
			return LiveServer{}, err
		}
		return inventory.project(objects), nil
	})
}

func (in AdoptRequest) object() registryObject {
	object := registryObject{kind: in.Type, name: in.Name}
	if object.kind == RegistryUser {
		object.host = in.Host
		if object.host == "" {
			object.host = "localhost"
		}
	}
	return object
}

// AdoptObject claims ownership of an existing database or user and imports it.
func (r *Registry) AdoptObject(in AdoptRequest) (any, error) {
	object := in.object()
	if !object.valid() {
		return nil, invalid(FieldError{Field: "name", Message: "is not a valid or allowed " + string(object.kind) + " name (reserved and system names cannot be adopted)"})
	}
	if err := r.requireEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&r.mu, func(ctx context.Context) (any, error) {
		reg, err := registered(ctx, r.db)
		if err != nil {
			return nil, err
		}
		if reg[object] {
			return nil, exists("name", "is already managed by the panel")
		}
		inventory, err := r.listRegistryInventory(ctx)
		if err != nil {
			return nil, err
		}
		selected, claim, err := inventory.selectObject(object)
		if err != nil {
			return nil, err
		}
		id, err := r.importClaimedObject(ctx, selected, claim)
		if err != nil {
			return nil, err
		}
		s := strconv.FormatInt(id, 10)
		if object.kind == RegistryDatabase {
			return r.GetDB(s)
		}
		return r.GetUser(s)
	})
}

// importClaimedObject records ownership before opening the SQLite transaction.
// If the registry write fails, adoption can repeat the idempotent claim, or
// sync can import the object from the ledger.
func (r *Registry) importClaimedObject(ctx context.Context, selected registryInventory, claim rpc.DBAdoptArgs) (int64, error) {
	if err := r.h.DBAdopt(ctx, claim); err != nil {
		return 0, helperFailure(err)
	}
	id, err := r.saveAdoptedObject(ctx, selected)
	if err != nil {
		log.Printf("save adopted database registry entry: %v", err)
		return 0, newErr(ErrAdoptNotSaved)
	}
	return id, nil
}

func (r *Registry) saveAdoptedObject(ctx context.Context, selected registryInventory) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := insertRegistryObjects(ctx, tx, selected)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, sql.ErrNoRows
	}
	if err := importGrants(ctx, tx, selected.Grants); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// importOwnedObjects completes recorded deletions before importing so an
// owned replacement receives a fresh registry ID in the same transaction.
func (r *Registry) importOwnedObjects(ctx context.Context, inventory registryInventory) (registeredObjects, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := completeRegistryDeletions(ctx, tx, inventory.Ownership); err != nil {
		return nil, err
	}
	if _, err := insertRegistryObjects(ctx, tx, inventory.ownedForImport()); err != nil {
		return nil, err
	}
	if err := importGrants(ctx, tx, inventory.Grants); err != nil {
		return nil, err
	}
	objects, err := registered(ctx, tx)
	if err != nil {
		return nil, err
	}
	return objects, tx.Commit()
}

// insertRegistryObjects fills missing rows without editing existing ones.
// It returns the last inserted ID, or zero when the whole selection existed.
func insertRegistryObjects(ctx context.Context, tx *sql.Tx, selected registryInventory) (int64, error) {
	now := time.Now().Unix()
	var id int64
	for _, x := range selected.Databases {
		err := tx.QueryRowContext(ctx, `INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name) DO NOTHING RETURNING id`, x.Name, x.Charset, x.Collation, now).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	for _, u := range selected.Users {
		err := tx.QueryRowContext(ctx, `INSERT INTO db_users (name, host, created_at, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name, host) DO NOTHING RETURNING id`, u.User, u.Host, now, now).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	return id, nil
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
				AND d.deletion_state = ? AND u.deletion_state = ?
			ON CONFLICT (database_id, user_id) DO NOTHING`, privs, g.DB, g.User, g.Host, registryDeletionNone, registryDeletionNone); err != nil {
			return err
		}
	}
	return nil
}
