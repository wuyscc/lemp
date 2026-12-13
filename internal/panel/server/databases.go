package server

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/panel/api"
)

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
	registry databaseRegistry
	sites    *siteRecords // to link databases to their sites
}

var (
	dbSort     = []string{"name", "charset", "created_at"}
	dbUserSort = []string{"name", "host", "created_at", "updated_at"}
)

func invalid(fields ...api.FieldError) error {
	return &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: fields}
}

func conflict(field, msg string) error {
	return &api.Error{Status: fiber.StatusConflict, Code: "conflict", Message: "the " + field + " already exists",
		Fields: []api.FieldError{{Field: field, Message: msg}}}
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

// dbServerInfo is the body of GET /db-server.
type dbServerInfo struct {
	Engine string `json:"engine"`
	db.Rules
	RemoteAccess *remoteAccess `json:"remote_access"` // null: no server, or the helper could not say
}

func (d *dbs) info(c fiber.Ctx) error {
	return api.OK(c, dbServerInfo{d.registry.engine(), db.GetRules(), d.remoteAccess()})
}

func (d *dbs) listDBs(c fiber.Ctx) error {
	q, err := api.ParseList(c, dbSort, []string{"charset", "user_id"}, "name")
	if err != nil {
		return err
	}
	out, total, err := d.registry.listDBs(q)
	if err != nil {
		return dbRegistryErr(err)
	}
	if len(out) > 0 {
		if sites, err := d.sites.all(actingUser(c)); err == nil {
			d.registry.linkSites(c.Context(), sites, out)
		}
	}
	return api.List(c, out, q, total)
}

func (d *dbs) showDB(c fiber.Ctx) error {
	x, err := d.registry.getDB(c.Params("id"))
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, x)
}

func (d *dbs) createDB(c fiber.Ctx) error {
	in, err := api.Bind[dbReq](c)
	if err != nil {
		return err
	}
	x, err := d.registry.createDatabase(in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: x})
}

func (d *dbs) removeDB(c fiber.Ctx) error {
	if err := d.registry.deleteDatabase(c.Params("id"), c.Query("confirm")); err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (d *dbs) listUsers(c fiber.Ctx) error {
	q, err := api.ParseList(c, dbUserSort, []string{"host", "database_id"}, "name")
	if err != nil {
		return err
	}
	out, total, err := d.registry.listUsers(q)
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.List(c, out, q, total)
}

func (d *dbs) showUser(c fiber.Ctx) error {
	u, err := d.registry.getUser(c.Params("id"))
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, u)
}

func (d *dbs) createUser(c fiber.Ctx) error {
	in, err := api.Bind[dbUserReq](c)
	if err != nil {
		return err
	}
	u, err := d.registry.createDBUser(in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: u})
}

func (d *dbs) setPassword(c fiber.Ctx) error {
	in, err := api.Bind[dbPasswordReq](c)
	if err != nil {
		return err
	}
	u, err := d.registry.setDBUserPassword(c.Params("id"), in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, u)
}

func (d *dbs) putGrants(c fiber.Ctx) error {
	in, err := api.Bind[grantsReq](c)
	if err != nil {
		return err
	}
	u, err := d.registry.setDBUserGrants(c.Params("id"), in.Grants)
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, u)
}

func (d *dbs) removeUser(c fiber.Ctx) error {
	if err := d.registry.deleteDBUser(c.Params("id")); err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (d *dbs) live(c fiber.Ctx) error {
	view, err := d.registry.liveRegistry()
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, view)
}

func (d *dbs) syncRegistry(c fiber.Ctx) error {
	view, err := d.registry.syncRegistry()
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, view)
}

func (d *dbs) adopt(c fiber.Ctx) error {
	in, err := api.Bind[adoptReq](c)
	if err != nil {
		return err
	}
	out, err := d.registry.adoptObject(in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

// needEngine is requireEngine as an API error, for the remote access
// handlers in dbnetwork.go.
func (d *databaseRegistry) needEngine() error {
	return dbRegistryErr(d.requireEngine())
}

// dbRegistryErr is the HTTP adapter of the database registry: it turns a
// *dbRegistryError into the API error the handlers send (a helper failure
// through helperErr) and passes any other error through unchanged.
func dbRegistryErr(err error) error {
	var re *dbRegistryError
	if !errors.As(err, &re) {
		return err
	}
	var out error
	switch re.kind {
	case dbErrNotInstalled:
		out = api.Err(fiber.StatusConflict, "db_not_installed", "no database server is installed")
	case dbErrNotFound:
		out = api.Err(fiber.StatusNotFound, "not_found", re.what+" not found")
	case dbErrInvalid:
		fields := make([]api.FieldError, len(re.fields))
		for i, f := range re.fields {
			fields[i] = api.FieldError{Field: f.Field, Message: f.Message}
		}
		out = invalid(fields...)
	case dbErrExists:
		out = conflict(re.fields[0].Field, re.fields[0].Message)
	case dbErrPendingDeletion:
		out = api.Err(fiber.StatusConflict, "conflict",
			"A database or account involved in this change has a pending deletion. Retry that deletion or sync the database registry.")
	case dbErrDropUnconfirmed:
		out = api.Err(fiber.StatusBadGateway, "helper_failed",
			"The database server did not confirm the drop. Retry deletion or sync the database registry to check its status.")
	case dbErrDropUnverified:
		out = api.Err(fiber.StatusConflict, "conflict",
			"The panel cannot confirm the drop. Check the object on the database server before continuing.")
	case dbErrAdoptNotSaved:
		out = api.Err(fiber.StatusInternalServerError, "internal",
			"Ownership was recorded, but the panel could not save the registry entry. Retry adoption or sync the database registry.")
	case dbErrDeleteNotSaved:
		out = api.Err(fiber.StatusInternalServerError, "internal",
			"The drop succeeded, but the panel could not save the change. Retry deletion or sync the database registry.")
	case dbErrHelper:
		out = helperErr(re.cause)
	default:
		return err
	}
	if re.note != "" {
		return unfinishedNote(out, re.note)
	}
	return out
}
