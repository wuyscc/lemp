package databases

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/txplan"
)

// Registry coordinates SQLite records with live changes made by the helper.
// All mutations run under one lock, including adoption and sync. A successful
// helper call and its local write can be separate steps.
type Registry struct {
	db  *sql.DB
	env *state.Env
	h   *rpc.Client
	mu  sync.Mutex
}

// NewRegistry returns a database registry backed by db, env, and helper h.
func NewRegistry(sqlDB *sql.DB, env *state.Env, h *rpc.Client) *Registry {
	return &Registry{db: sqlDB, env: env, h: h}
}

// Engine returns the installed database engine name, or "" if none is installed.
func (r *Registry) Engine() string {
	return r.env.DB.Engine
}

func (r *Registry) requireEngine() error {
	if r.Engine() == "" {
		return newErr(ErrNotInstalled)
	}
	return nil
}

// ListQuery describes pagination, sorting, and filtering for list methods.
type ListQuery struct {
	Q         string
	Filter    map[string]string
	SortField string
	SortDesc  bool
	PerPage   int
	Offset    int
}

// SiteRef identifies a site that may have a linked database.
type SiteRef struct {
	ID         int64
	Domain     string
	PHPVersion string
}

// CreateDBRequest is the input for creating a managed database.
type CreateDBRequest struct {
	Name      string `json:"name" validate:"required,db_name"`
	Charset   string `json:"charset" validate:"omitempty,oneof=utf8mb4 latin1"`
	Collation string `json:"collation" validate:"max=64"` // "" = charset default
}

// GrantRequest is one database privilege grant for a user.
type GrantRequest struct {
	DatabaseID int64  `json:"database_id" validate:"required,min=1"`
	Privileges string `json:"privileges" validate:"required,max=400,db_privileges"` // preset or privilege list; stored canonical
}

// CreateUserRequest is the input for creating a managed database user.
type CreateUserRequest struct {
	Name     string         `json:"name" validate:"required,db_user"`
	Host     string         `json:"host" validate:"omitempty,db_host"` // default localhost
	Password string         `json:"password" validate:"omitempty,db_password"`
	Generate bool           `json:"generate_password"`
	Grants   []GrantRequest `json:"grants" validate:"max=100,dive"`
}

// SetPasswordRequest is the input for rotating a database user's password.
type SetPasswordRequest struct {
	Password string `json:"password" validate:"omitempty,db_password"`
	Generate bool   `json:"generate_password"`
}

// Database is a panel-managed database. Grants list the panel users with access.
type Database struct {
	ID            int64     `json:"id"`
	Name          string    `json:"name"`
	Charset       string    `json:"charset"`
	Collation     string    `json:"collation"`
	Grants        []DBGrant `json:"grants"`
	Site          *DBSite   `json:"site"`
	CreatedAt     time.Time `json:"created_at"`
	deletionState registryDeletionState
}

// DBSite is the site a database was created with.
type DBSite struct {
	ID     int64  `json:"id"`
	Domain string `json:"domain"`
}

// DBGrant is a user's grant on a Database.
type DBGrant struct {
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
	Grants        []UserGrant `json:"grants"`
	Password      string      `json:"password,omitempty"`
	deletionState registryDeletionState
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// UserGrant is a Database grant on a DBUser.
type UserGrant struct {
	DatabaseID            int64  `json:"database_id"`
	Database              string `json:"database"`
	Privileges            string `json:"privileges"`
	databaseDeletionState registryDeletionState
}

func likeArg(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

func parseID(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0
}

// LinkSites sets Site on the databases that belong to one of the PHP sites
// among sites. It is best effort: a helper failure leaves the databases
// unlinked rather than failing the list.
func (r *Registry) LinkSites(ctx context.Context, sites []SiteRef, list []*Database) {
	if len(list) == 0 {
		return
	}
	byName := map[string]*Database{}
	for _, x := range list {
		byName[x.Name] = x
	}
	for _, s := range sites {
		if s.PHPVersion == "" {
			continue
		}
		ref, err := r.h.SiteLinkedDatabase(ctx, s.Domain)
		if err != nil || ref == nil {
			continue
		}
		if x := byName[ref.Name]; x != nil {
			x.Site = &DBSite{ID: s.ID, Domain: s.Domain}
		}
	}
}

// GetDB returns a single managed database by panel ID.
func (r *Registry) GetDB(id string) (*Database, error) {
	n, ok := parseID(id)
	if !ok {
		return nil, notFound("database")
	}
	x := &Database{}
	var created int64
	err := r.db.QueryRow(`SELECT id, name, charset, collation, created_at, deletion_state FROM databases WHERE id = ?`, n).
		Scan(&x.ID, &x.Name, &x.Charset, &x.Collation, &created, &x.deletionState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("database")
	}
	if err != nil {
		return nil, err
	}
	x.CreatedAt = time.Unix(created, 0).UTC()
	return x, r.loadDBGrants(x)
}

func (r *Registry) loadDBGrants(x *Database) error {
	rows, err := r.db.Query(`SELECT u.id, u.name, u.host, g.privileges, u.deletion_state FROM db_grants g JOIN db_users u ON u.id = g.user_id
		WHERE g.database_id = ? ORDER BY u.name`, x.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	x.Grants = []DBGrant{}
	for rows.Next() {
		var g DBGrant
		if err := rows.Scan(&g.UserID, &g.User, &g.Host, &g.Privileges, &g.userDeletionState); err != nil {
			return err
		}
		x.Grants = append(x.Grants, g)
	}
	return rows.Err()
}

// ListDBs returns paginated, filtered, sorted databases and the total count.
func (r *Registry) ListDBs(q ListQuery) ([]*Database, int, error) {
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
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.SortField // allowlisted by ParseList
	if q.SortDesc {
		order += " DESC"
	}
	rows, err := r.db.Query(`SELECT id, name, charset, collation, created_at FROM databases WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset)...)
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
		if err := r.loadDBGrants(x); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// CreateDatabase creates a database on the server and records it in the registry.
func (r *Registry) CreateDatabase(in CreateDBRequest) (*Database, error) {
	if in.Charset == "" {
		in.Charset = "utf8mb4"
	}
	if in.Collation == "" {
		in.Collation = db.Charsets[in.Charset][0]
	}
	if !db.ValidCollation(in.Charset, in.Collation) {
		return nil, invalid(FieldError{Field: "collation", Message: "is not supported for charset " + in.Charset})
	}
	if err := r.requireEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&r.mu, func(ctx context.Context) (*Database, error) {
		var n int
		if err := r.db.QueryRow(`SELECT COUNT(*) FROM databases WHERE name = ?`, in.Name).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, exists("name", "already exists")
		}
		var id int64
		plan := txplan.NewPlan(ctx, helperFailure, unfinishedNote)
		plan.CallWithErr("create database "+in.Name,
			func(err error) error { return helperConflict(err, "name") },
			func(ctx context.Context) error {
				return r.h.DBCreate(ctx, rpc.DBCreateArgs{Name: in.Name, Charset: in.Charset, Collation: in.Collation})
			},
			func(ctx context.Context) error {
				return r.h.DBDrop(ctx, rpc.DBNameArgs{Name: in.Name})
			})
		plan.Do("insert database row", func() error {
			res, err := r.db.Exec(`INSERT INTO databases (name, charset, collation, created_at) VALUES (?, ?, ?, ?)`,
				in.Name, in.Charset, in.Collation, time.Now().Unix())
			if err == nil {
				id, _ = res.LastInsertId()
			}
			return err
		}, nil)
		if err := plan.Run(); err != nil {
			return nil, err
		}
		return r.GetDB(strconv.FormatInt(id, 10))
	})
}

// GetUser returns a single managed database user by panel ID.
func (r *Registry) GetUser(id string) (*DBUser, error) {
	n, ok := parseID(id)
	if !ok {
		return nil, notFound("database user")
	}
	u := &DBUser{}
	var created, updated int64
	err := r.db.QueryRow(`SELECT id, name, host, created_at, updated_at, deletion_state FROM db_users WHERE id = ?`, n).
		Scan(&u.ID, &u.Name, &u.Host, &created, &updated, &u.deletionState)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("database user")
	}
	if err != nil {
		return nil, err
	}
	u.CreatedAt, u.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return u, r.loadUserGrants(u)
}

func (r *Registry) loadUserGrants(u *DBUser) error {
	rows, err := r.db.Query(`SELECT x.id, x.name, g.privileges, x.deletion_state FROM db_grants g JOIN databases x ON x.id = g.database_id
		WHERE g.user_id = ? ORDER BY x.name`, u.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	u.Grants = []UserGrant{}
	for rows.Next() {
		var g UserGrant
		if err := rows.Scan(&g.DatabaseID, &g.Database, &g.Privileges, &g.databaseDeletionState); err != nil {
			return err
		}
		u.Grants = append(u.Grants, g)
	}
	return rows.Err()
}

// ListUsers returns paginated, filtered, sorted database users and the total count.
func (r *Registry) ListUsers(q ListQuery) ([]*DBUser, int, error) {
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
	if err := r.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.SortField // allowlisted by ParseList
	if q.SortDesc {
		order += " DESC"
	}
	rows, err := r.db.Query(`SELECT id, name, host, created_at, updated_at FROM db_users WHERE `+w+` ORDER BY `+order+`, id LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset)...)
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
		if err := r.loadUserGrants(u); err != nil {
			return nil, 0, err
		}
	}
	return out, total, nil
}

// password resolves the password/generate_password pair: exactly one is set.
func password(pw string, generate bool) (string, error) {
	switch {
	case generate && pw != "":
		return "", invalid(FieldError{Field: "password", Message: "must be empty when generate_password is true"})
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
		return "", invalid(FieldError{Field: "password", Message: "is required unless generate_password is true"})
	}
	return pw, nil
}

// canonGrants rewrites each grant's privileges to the canonical form (preset
// name, or the allowlisted list in fixed order) so equal sets compare equal.
func canonGrants(gs []GrantRequest) []GrantRequest {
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
func (r *Registry) resolveGrants(gs []GrantRequest) (map[int64]string, error) {
	names := map[int64]string{}
	var bad []FieldError
	for i, g := range gs {
		if _, dup := names[g.DatabaseID]; dup {
			bad = append(bad, FieldError{Field: fmt.Sprintf("grants[%d].database_id", i), Message: "is duplicated"})
			continue
		}
		var name string
		err := r.db.QueryRow(`SELECT name FROM databases WHERE id = ? AND deletion_state = ?`, g.DatabaseID, registryDeletionNone).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			bad = append(bad, FieldError{Field: fmt.Sprintf("grants[%d].database_id", i), Message: "does not exist"})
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

// CreateDBUser creates a database user on the server, applies its grants, and
// records it in the registry.
func (r *Registry) CreateDBUser(in CreateUserRequest) (*DBUser, error) {
	if in.Host == "" {
		in.Host = "localhost"
	}
	pw, err := password(in.Password, in.Generate)
	if err != nil {
		return nil, err
	}
	in.Grants = canonGrants(in.Grants)
	if err := r.requireEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&r.mu, func(ctx context.Context) (*DBUser, error) {
		names, err := r.resolveGrants(in.Grants)
		if err != nil {
			return nil, err
		}
		var n int
		if err := r.db.QueryRow(`SELECT COUNT(*) FROM db_users WHERE name = ? AND host = ?`, in.Name, in.Host).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, exists("name", "already exists")
		}
		// Dropping the user also drops whatever grants were applied.
		plan := txplan.NewPlan(ctx, helperFailure, unfinishedNote)
		plan.CallWithErr("create user "+in.Name+"@"+in.Host,
			func(err error) error { return helperConflict(err, "name") },
			func(ctx context.Context) error {
				return r.h.DBUserCreate(ctx, rpc.DBUserArgs{User: in.Name, Host: in.Host, Password: pw})
			},
			func(ctx context.Context) error {
				return r.h.DBUserDrop(ctx, rpc.DBUserRef{User: in.Name, Host: in.Host})
			})
		for _, g := range in.Grants {
			g := g
			dbName := names[g.DatabaseID]
			plan.Call("grant "+dbName+" to "+in.Name+"@"+in.Host,
				func(ctx context.Context) error {
					return r.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: dbName, User: in.Name, Host: in.Host, Privileges: g.Privileges})
				},
				nil)
		}
		var id int64
		plan.Do("insert user row", func() (err error) { id, err = r.insertUser(in); return err }, nil)
		if err := plan.Run(); err != nil {
			return nil, err
		}
		user, err := r.GetUser(strconv.FormatInt(id, 10))
		if err != nil {
			return nil, err
		}
		if in.Generate {
			user.Password = pw
		}
		return user, nil
	})
}

func (r *Registry) insertUser(in CreateUserRequest) (int64, error) {
	tx, err := r.db.Begin()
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

// SetDBUserPassword rotates the password of an active database user.
func (r *Registry) SetDBUserPassword(id string, in SetPasswordRequest) (*DBUser, error) {
	pw, err := password(in.Password, in.Generate)
	if err != nil {
		return nil, err
	}
	if err := r.requireEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&r.mu, func(ctx context.Context) (*DBUser, error) {
		u, err := r.getMutableUser(id)
		if err != nil {
			return nil, err
		}
		if err := r.h.DBUserSetPassword(ctx, rpc.DBUserArgs{User: u.Name, Host: u.Host, Password: pw}); err != nil {
			return nil, helperFailure(err)
		}
		if _, err := r.db.Exec(`UPDATE db_users SET updated_at = ? WHERE id = ?`, time.Now().Unix(), u.ID); err != nil {
			return nil, err
		}
		user, err := r.GetUser(id)
		if err != nil {
			return nil, err
		}
		if in.Generate {
			user.Password = pw
		}
		return user, nil
	})
}

// SetDBUserGrants replaces the live grants before saving the registry.
// If a step fails, previously attempted grant changes are restored.
func (r *Registry) SetDBUserGrants(id string, grants []GrantRequest) (*DBUser, error) {
	grants = canonGrants(grants)
	if err := r.requireEngine(); err != nil {
		return nil, err
	}
	return mutateResult(&r.mu, func(ctx context.Context) (*DBUser, error) {
		u, err := r.getMutableUser(id)
		if err != nil {
			return nil, err
		}
		names, err := r.resolveGrants(grants)
		if err != nil {
			return nil, err
		}
		old := make(map[int64]UserGrant, len(u.Grants))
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
					return r.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: name, User: u.Name, Host: u.Host, Privileges: privs})
				}
			}
			return func(ctx context.Context) error {
				return r.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: name, User: u.Name, Host: u.Host})
			}
		}
		plan := txplan.NewPlan(ctx, helperFailure, unfinishedNote)
		for _, g := range grants {
			if old[g.DatabaseID].Privileges == g.Privileges {
				continue
			}
			g := g
			name := names[g.DatabaseID]
			plan.CallReversible("set grant on "+name+" for "+u.Name+"@"+u.Host,
				func(ctx context.Context) error {
					return r.h.DBGrantSet(ctx, rpc.DBGrantArgs{DB: name, User: u.Name, Host: u.Host, Privileges: g.Privileges})
				},
				restore(g.DatabaseID, name))
		}
		for _, g := range u.Grants {
			if _, keep := want[g.DatabaseID]; keep {
				continue
			}
			g := g
			plan.CallReversible("revoke grant on "+g.Database+" for "+u.Name+"@"+u.Host,
				func(ctx context.Context) error {
					return r.h.DBGrantRevoke(ctx, rpc.DBGrantRef{DB: g.Database, User: u.Name, Host: u.Host})
				},
				restore(g.DatabaseID, g.Database))
		}
		plan.Do("replace grant rows", func() error { return r.replaceGrants(u.ID, grants) }, nil)
		if err := plan.Run(); err != nil {
			return nil, err
		}
		return r.GetUser(id)
	})
}

func (r *Registry) getMutableUser(id string) (*DBUser, error) {
	u, err := r.GetUser(id)
	if err != nil {
		return nil, err
	}
	if err := u.deletionState.requireActive(); err != nil {
		return nil, err
	}
	return u, nil
}

func (r *Registry) replaceGrants(userID int64, gs []GrantRequest) error {
	tx, err := r.db.Begin()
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

func insertUserGrants(tx *sql.Tx, userID int64, grants []GrantRequest) error {
	for _, grant := range grants {
		if _, err := tx.Exec(`INSERT INTO db_grants (database_id, user_id, privileges) VALUES (?, ?, ?)`,
			grant.DatabaseID, userID, grant.Privileges); err != nil {
			return err
		}
	}
	return nil
}

// Logging returns the database server's current logging settings.
func (r *Registry) Logging(ctx context.Context) (db.Logging, error) {
	if err := r.requireEngine(); err != nil {
		return db.Logging{}, err
	}
	info, err := r.h.DBLogging(ctx)
	if err != nil {
		return db.Logging{}, helperFailure(err)
	}
	return info, nil
}

// SetLogging updates the database server's logging settings.
func (r *Registry) SetLogging(ctx context.Context, change db.LoggingUpdate) (db.Logging, error) {
	if err := r.requireEngine(); err != nil {
		return db.Logging{}, err
	}
	info, err := r.h.SetDBLogging(ctx, change)
	if err != nil {
		return db.Logging{}, helperFailure(err)
	}
	return info, nil
}

// Network returns the database server's remote access / network state.
func (r *Registry) Network(ctx context.Context) (rpc.DBNetworkInfo, error) {
	if err := r.requireEngine(); err != nil {
		return rpc.DBNetworkInfo{}, err
	}
	return r.h.DBNetwork(ctx)
}

// SetNetwork enables or disables remote access on the database server.
func (r *Registry) SetNetwork(ctx context.Context, enabled bool) (rpc.DBNetworkInfo, error) {
	if err := r.requireEngine(); err != nil {
		return rpc.DBNetworkInfo{}, err
	}
	return r.h.SetDBNetwork(ctx, enabled)
}
