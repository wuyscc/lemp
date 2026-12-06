package server

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/api"
	"meow/internal/core/stack/db"
	"meow/internal/helper"
)

// liveDatabase and friends are what GET /db-server/live returns: the
// server's real contents, flagged against the panel's registry.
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
	Host string `json:"host" validate:"omitempty,oneof=localhost 127.0.0.1"` // users only; default localhost
}

// registered returns the registry's database names and "user@host" keys.
func (d *dbs) registered() (dbNames, users map[string]bool, userNames map[string]bool, err error) {
	dbNames, users, userNames = map[string]bool{}, map[string]bool{}, map[string]bool{}
	rows, err := d.db.Query(`SELECT name FROM databases`)
	if err != nil {
		return nil, nil, nil, err
	}
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return nil, nil, nil, err
		}
		dbNames[n] = true
	}
	rows.Close()
	rows, err = d.db.Query(`SELECT name, host FROM db_users`)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n, h string
		if err = rows.Scan(&n, &h); err != nil {
			return nil, nil, nil, err
		}
		users[db.OwnedUser(n, h)], userNames[n] = true, true
	}
	return dbNames, users, userNames, rows.Err()
}

// live lists the real server through the helper.
func (d *dbs) live(c fiber.Ctx) error {
	if err := d.needEngine(); err != nil {
		return err
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	var l helper.DBListResult
	if err := d.h.Call(ctx, helper.ActionDBList, struct{}{}, &l); err != nil {
		return helperErr(err)
	}
	dbNames, users, userNames, err := d.registered()
	if err != nil {
		return err
	}
	out := liveServer{Databases: []liveDatabase{}, Users: []liveUser{}, Grants: []liveGrant{}}
	for _, x := range l.Databases {
		reg := dbNames[x.Name]
		out.Databases = append(out.Databases, liveDatabase{x.Name, x.Charset, x.Collation, reg, !reg && db.ValidName(x.Name)})
	}
	for _, u := range l.Users {
		reg := users[db.OwnedUser(u.User, u.Host)]
		ok := !reg && !userNames[u.User] && db.ValidUser(u.User) && db.ValidHost(u.Host)
		out.Users = append(out.Users, liveUser{u.User, u.Host, reg, ok})
	}
	for _, g := range l.Grants {
		out.Grants = append(out.Grants, liveGrant{g.DB, g.User, g.Host, g.Privileges})
	}
	return api.OK(c, out)
}

// privilegesFromLive maps the privilege names the server reports on one
// database to the registry's form: a preset when the set matches or exceeds
// it, else an allowlisted list. ok is false when the set cannot be expressed
// (it holds privileges outside the allowlist), so it is left unregistered.
func privilegesFromLive(names []string) (string, bool) {
	set := map[string]bool{}
	for _, n := range names {
		set[strings.ToUpper(n)] = true
	}
	has := func(list []string) bool {
		for _, p := range list {
			if !set[p] {
				return false
			}
		}
		return true
	}
	if set["ALL PRIVILEGES"] || has(db.PrivilegeList) {
		return "all", true
	}
	for _, n := range names {
		if !slices.Contains(db.PrivilegeList, strings.ToUpper(n)) {
			return "", false
		}
	}
	p, err := db.ParsePrivileges(strings.Join(names, ","))
	if err != nil {
		return "", false
	}
	c, _ := p.Canonical()
	for _, name := range []string{"read_write", "read_only"} {
		if pp, err := db.ParsePrivileges(db.Presets[name]); err == nil {
			if pc, _ := pp.Canonical(); pc == c {
				return name, true
			}
		}
	}
	return c, true
}

// adopt registers an object that already exists on the server: it checks the
// name against the shared validator, writes the registry row, then records
// the object in the helper's ownership ledger. If the helper refuses, the row
// is removed again (best effort, logged). Existing grants between registered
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
	if in.Type == "user" && !db.ValidUser(in.Name) {
		return invalid(api.FieldError{Field: "name", Message: "is not a valid or allowed user name (reserved and system names cannot be adopted)"})
	}
	if err := d.needEngine(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	dbNames, _, userNames, err := d.registered()
	if err != nil {
		return err
	}
	if (in.Type == "database" && dbNames[in.Name]) || (in.Type == "user" && userNames[in.Name]) {
		return conflict("name", "is already managed by the panel")
	}
	ctx, cancel := ctxHelper()
	defer cancel()
	var l helper.DBListResult
	if err := d.h.Call(ctx, helper.ActionDBList, struct{}{}, &l); err != nil {
		return helperErr(err)
	}
	now := time.Now().Unix()
	var insert, remove string
	var insertArgs []any
	var args helper.DBAdoptArgs
	switch in.Type {
	case "database":
		i := slices.IndexFunc(l.Databases, func(x helper.DBListDatabase) bool { return x.Name == in.Name })
		if i < 0 {
			return dbNotFound("database on the server")
		}
		x := l.Databases[i]
		insert, remove = `INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)`, `DELETE FROM databases WHERE id = ?`
		insertArgs, args = []any{x.Name, x.Charset, x.Collation, now}, helper.DBAdoptArgs{DB: in.Name}
	default:
		if !slices.ContainsFunc(l.Users, func(x helper.DBListUser) bool { return x.User == in.Name && x.Host == in.Host }) {
			return dbNotFound("user on the server")
		}
		insert, remove = `INSERT INTO db_users (name, host, created_at, updated_at) VALUES (?, ?, ?, ?)`, `DELETE FROM db_users WHERE id = ?`
		insertArgs, args = []any{in.Name, in.Host, now, now}, helper.DBAdoptArgs{User: in.Name, Host: in.Host}
	}
	var id int64
	if _, err := runSteps([]step{
		{name: "insert registry row", do: func() error {
			res, err := d.db.Exec(insert, insertArgs...)
			if err == nil {
				id = lastID(res)
			}
			return err
		}, undo: func() error { _, err := d.db.Exec(remove, id); return err }},
		{name: "adopt on the server", do: helperDo(ctx, d.h, helperErr, helper.ActionDBAdopt, args)},
	}); err != nil {
		return err
	}
	if err := d.importGrants(l.Grants); err != nil {
		return err
	}
	s := strconv.FormatInt(id, 10)
	var out any
	if in.Type == "database" {
		out, err = d.getDB(s)
	} else {
		out, err = d.getUser(s)
	}
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: out})
}

func lastID(r sql.Result) int64 { id, _ := r.LastInsertId(); return id }

// importGrants registers live grants whose database and user are both in the
// registry and not yet recorded there.
func (d *dbs) importGrants(grants []helper.DBListGrant) error {
	for _, g := range grants {
		privs, ok := privilegesFromLive(g.Privileges)
		if !ok {
			continue
		}
		var dbID, userID int64
		err := d.db.QueryRow(`SELECT d.id, u.id FROM databases d, db_users u WHERE d.name = ? AND u.name = ? AND u.host = ?`,
			g.DB, g.User, g.Host).Scan(&dbID, &userID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := d.db.Exec(`INSERT OR IGNORE INTO db_grants (database_id, user_id, privileges) VALUES (?, ?, ?)`, dbID, userID, privs); err != nil {
			return err
		}
	}
	return nil
}
