package server

import (
	"errors"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/stack/db"
	"meow/internal/panel/api"
	"meow/internal/panel/databases"
)

type grantsReq struct {
	Grants []databases.GrantRequest `json:"grants" validate:"max=100,dive"`
}

type dbs struct {
	registry *databases.Registry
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

func dbListQuery(q api.ListQuery) databases.ListQuery {
	return databases.ListQuery{
		Q:         q.Q,
		Filter:    q.Filter,
		SortField: q.Sort.Field,
		SortDesc:  q.Sort.Desc,
		PerPage:   q.PerPage,
		Offset:    q.Offset(),
	}
}

// dbServerInfo is the body of GET /db-server.
type dbServerInfo struct {
	Engine string `json:"engine"`
	db.Rules
	RemoteAccess *remoteAccess `json:"remote_access"` // null: no server, or the helper could not say
}

func (d *dbs) info(c fiber.Ctx) error {
	return api.OK(c, dbServerInfo{d.registry.Engine(), db.GetRules(), d.remoteAccess()})
}

func (d *dbs) listDBs(c fiber.Ctx) error {
	q, err := api.ParseList(c, dbSort, []string{"charset", "user_id"}, "name")
	if err != nil {
		return err
	}
	out, total, err := d.registry.ListDBs(dbListQuery(q))
	if err != nil {
		return dbRegistryErr(err)
	}
	if len(out) > 0 {
		if sites, err := d.sites.all(actingUser(c)); err == nil {
			refs := make([]databases.SiteRef, len(sites))
			for i, s := range sites {
				refs[i] = databases.SiteRef{ID: s.ID, Domain: s.Domain, PHPVersion: s.PHPVersion}
			}
			d.registry.LinkSites(c.Context(), refs, out)
		}
	}
	return api.List(c, out, q, total)
}

func (d *dbs) showDB(c fiber.Ctx) error {
	x, err := d.registry.GetDB(c.Params("id"))
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, x)
}

func (d *dbs) createDB(c fiber.Ctx) error {
	in, err := api.Bind[databases.CreateDBRequest](c)
	if err != nil {
		return err
	}
	x, err := d.registry.CreateDatabase(in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: x})
}

func (d *dbs) removeDB(c fiber.Ctx) error {
	if err := d.registry.DeleteDatabase(c.Params("id"), c.Query("confirm")); err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (d *dbs) listUsers(c fiber.Ctx) error {
	q, err := api.ParseList(c, dbUserSort, []string{"host", "database_id"}, "name")
	if err != nil {
		return err
	}
	out, total, err := d.registry.ListUsers(dbListQuery(q))
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.List(c, out, q, total)
}

func (d *dbs) showUser(c fiber.Ctx) error {
	u, err := d.registry.GetUser(c.Params("id"))
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, u)
}

func (d *dbs) createUser(c fiber.Ctx) error {
	in, err := api.Bind[databases.CreateUserRequest](c)
	if err != nil {
		return err
	}
	u, err := d.registry.CreateDBUser(in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: u})
}

func (d *dbs) setPassword(c fiber.Ctx) error {
	in, err := api.Bind[databases.SetPasswordRequest](c)
	if err != nil {
		return err
	}
	u, err := d.registry.SetDBUserPassword(c.Params("id"), in)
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
	u, err := d.registry.SetDBUserGrants(c.Params("id"), in.Grants)
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, u)
}

func (d *dbs) removeUser(c fiber.Ctx) error {
	if err := d.registry.DeleteDBUser(c.Params("id")); err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, fiber.Map{})
}

func (d *dbs) live(c fiber.Ctx) error {
	view, err := d.registry.LiveRegistry()
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, view)
}

func (d *dbs) syncRegistry(c fiber.Ctx) error {
	view, err := d.registry.SyncRegistry()
	if err != nil {
		return dbRegistryErr(err)
	}
	return api.OK(c, view)
}

func (d *dbs) adopt(c fiber.Ctx) error {
	in, err := api.Bind[databases.AdoptRequest](c)
	if err != nil {
		return err
	}
	out, err := d.registry.AdoptObject(in)
	if err != nil {
		return dbRegistryErr(err)
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

// dbRegistryErr is the HTTP adapter of the database registry: it turns a
// *databases.Error into the API error the handlers send (a helper failure
// through helperErr) and passes any other error through unchanged.
func dbRegistryErr(err error) error {
	var re *databases.Error
	if !errors.As(err, &re) {
		return err
	}
	var out error
	switch re.Kind {
	case databases.ErrNotInstalled:
		out = api.Err(fiber.StatusConflict, "db_not_installed", "no database server is installed")
	case databases.ErrNotFound:
		out = api.Err(fiber.StatusNotFound, "not_found", re.What+" not found")
	case databases.ErrInvalid:
		fields := make([]api.FieldError, len(re.Fields))
		for i, f := range re.Fields {
			fields[i] = api.FieldError{Field: f.Field, Message: f.Message}
		}
		out = invalid(fields...)
	case databases.ErrExists:
		out = conflict(re.Fields[0].Field, re.Fields[0].Message)
	case databases.ErrPendingDeletion:
		out = api.Err(fiber.StatusConflict, "conflict",
			"A database or account involved in this change has a pending deletion. Retry that deletion or sync the database registry.")
	case databases.ErrDropUnconfirmed:
		out = api.Err(fiber.StatusBadGateway, "helper_failed",
			"The database server did not confirm the drop. Retry deletion or sync the database registry to check its status.")
	case databases.ErrDropUnverified:
		out = api.Err(fiber.StatusConflict, "conflict",
			"The panel cannot confirm the drop. Check the object on the database server before continuing.")
	case databases.ErrAdoptNotSaved:
		out = api.Err(fiber.StatusInternalServerError, "internal",
			"Ownership was recorded, but the panel could not save the registry entry. Retry adoption or sync the database registry.")
	case databases.ErrDeleteNotSaved:
		out = api.Err(fiber.StatusInternalServerError, "internal",
			"The drop succeeded, but the panel could not save the change. Retry deletion or sync the database registry.")
	case databases.ErrHelper:
		out = helperErr(re.Cause)
	case databases.ErrInternal:
		out = api.Err(fiber.StatusInternalServerError, "internal", "internal error.")
	default:
		return err
	}
	if re.Note != "" {
		return unfinishedNote(out, re.Note)
	}
	return out
}
