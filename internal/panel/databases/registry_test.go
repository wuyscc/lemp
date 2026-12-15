package databases

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	dbm "meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/helper"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

type sqlExec struct {
	argv  [][]string
	stdin []string
	out   string
}

func (x *sqlExec) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	var in []byte
	if c.Stdin != nil {
		in, _ = io.ReadAll(c.Stdin)
	}
	x.argv = append(x.argv, append([]string{c.Name}, c.Args...))
	x.stdin = append(x.stdin, string(in))
	return sys.Result{Stdout: []byte(x.out)}, nil
}

type fakeHelper struct {
	srv   *helper.Server
	calls []string
	fail  map[string]error
	after func(action string) error
}

func (f *fakeHelper) Call(ctx context.Context, action string, args, out any) error {
	f.calls = append(f.calls, action)
	if err := f.fail[action]; err != nil {
		return err
	}
	raw, _ := json.Marshal(args)
	r := f.srv.Handle(ctx, rpc.Request{Action: action, Args: raw})
	if r.Error != nil {
		return r.Error
	}
	if f.after != nil {
		if err := f.after(action); err != nil {
			return err
		}
	}
	if out != nil {
		return json.Unmarshal(r.Data, out)
	}
	return nil
}

// registryEnv is a Registry over a temp SQLite store and a real helper.Server
// (DB engine, temp ownership ledger, recording SQL client) behind a fakeHelper.
type registryEnv struct {
	reg       *Registry
	h         *fakeHelper
	x         *sqlExec
	db        *sql.DB
	ownedFile string
}

func newRegistryEnv(t *testing.T) *registryEnv {
	t.Helper()
	dir := t.TempDir()
	x := &sqlExec{}
	ownedFile := filepath.Join(dir, "owned.db")
	srv, err := helper.New(helper.Config{
		DB:        state.DB{Engine: "mariadb", Service: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"},
		OwnedFile: ownedFile,
		Runner:    x,
	})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	h := &fakeHelper{srv: srv, fail: map[string]error{}}
	env := &state.Env{DB: state.DB{Engine: "mariadb"}}
	return &registryEnv{
		reg:       NewRegistry(sqlDB, env, rpc.NewClientWithCaller(h)),
		h:         h,
		x:         x,
		db:        sqlDB,
		ownedFile: ownedFile,
	}
}

// wantKind fails unless err is a *Error of kind and returns it.
func wantKind(t *testing.T, err error, kind ErrKind) *Error {
	t.Helper()
	var re *Error
	if !errors.As(err, &re) || re.Kind != kind {
		t.Fatalf("err = %#v, want registry error kind %d", err, kind)
	}
	return re
}

func (e *registryEnv) deletionState(t *testing.T, table string, id int64) (string, bool) {
	t.Helper()
	var s string
	err := e.db.QueryRow(`SELECT deletion_state FROM `+table+` WHERE id = ?`, id).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return s, true
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func TestDBRegistryRefusesWithoutHTTP(t *testing.T) {
	e := newRegistryEnv(t)
	if _, err := e.reg.CreateDatabase(CreateDBRequest{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.reg.CreateDatabase(CreateDBRequest{Name: "shop"})
	if re := wantKind(t, err, ErrExists); !reflect.DeepEqual(re.Fields, []FieldError{{Field: "name", Message: "already exists"}}) {
		t.Fatalf("fields = %v", re.Fields)
	}
	_, err = e.reg.CreateDatabase(CreateDBRequest{Name: "other", Charset: "latin1", Collation: "utf8mb4_bin"})
	if re := wantKind(t, err, ErrInvalid); re.Fields[0].Field != "collation" {
		t.Fatalf("fields = %v", re.Fields)
	}
	e.h.fail[rpc.ActionDBCreate] = &rpc.Error{Code: rpc.CodeDBExists, Message: "exists"}
	_, err = e.reg.CreateDatabase(CreateDBRequest{Name: "taken"})
	if re := wantKind(t, err, ErrExists); re.Fields[0].Message != "already exists on the database server" {
		t.Fatalf("fields = %v", re.Fields)
	}
	e.h.fail[rpc.ActionDBCreate] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "boom"}
	_, err = e.reg.CreateDatabase(CreateDBRequest{Name: "broken"})
	var he *rpc.Error
	if re := wantKind(t, err, ErrHelper); !errors.As(re, &he) || he.Code != rpc.CodeDBFailed {
		t.Fatalf("helper cause lost: %v", err)
	}
	if _, err := e.reg.GetDB("nope"); wantKind(t, err, ErrNotFound).What != "database" {
		t.Fatal(err)
	}
	if _, err := e.reg.GetUser("99"); wantKind(t, err, ErrNotFound).What != "database user" {
		t.Fatal(err)
	}
	e.reg.env = &state.Env{}
	if _, err := e.reg.CreateDatabase(CreateDBRequest{Name: "late"}); err == nil {
		t.Fatal("created without a database server")
	} else {
		wantKind(t, err, ErrNotInstalled)
	}
}

func TestDBRegistryResolvesGrants(t *testing.T) {
	e := newRegistryEnv(t)
	shop, err := e.reg.CreateDatabase(CreateDBRequest{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	blog, err := e.reg.CreateDatabase(CreateDBRequest{Name: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.reg.CreateDBUser(CreateUserRequest{Name: "app", Generate: true, Grants: []GrantRequest{
		{DatabaseID: shop.ID, Privileges: "all"}, {DatabaseID: shop.ID, Privileges: "all"}, {DatabaseID: 99, Privileges: "all"}}})
	if re := wantKind(t, err, ErrInvalid); !reflect.DeepEqual(re.Fields, []FieldError{
		{Field: "grants[1].database_id", Message: "is duplicated"},
		{Field: "grants[2].database_id", Message: "does not exist"},
	}) {
		t.Fatalf("fields = %v", re.Fields)
	}
	if _, err := e.reg.CreateDBUser(CreateUserRequest{Name: "app", Password: "x", Generate: true}); err == nil {
		t.Fatal("password and generate_password both accepted")
	} else if wantKind(t, err, ErrInvalid).Fields[0].Field != "password" {
		t.Fatal(err)
	}

	// Privileges are stored canonical, whatever spelling was asked for.
	u, err := e.reg.CreateDBUser(CreateUserRequest{Name: "app", Generate: true, Grants: []GrantRequest{{DatabaseID: shop.ID, Privileges: "SELECT, select"}}})
	if err != nil {
		t.Fatal(err)
	}
	if u.Password == "" || len(u.Grants) != 1 || u.Grants[0].Privileges != "SELECT" {
		t.Fatalf("created user = %+v", u)
	}

	// A failing grant change is undone; an inverse that fails too is
	// named in the note and the error keeps its kind.
	var sets int
	e.h.after = func(action string) error {
		if action == rpc.ActionDBGrantSet {
			if sets++; sets >= 2 {
				return &rpc.Error{Code: rpc.CodeDBFailed, Message: "boom"}
			}
		}
		return nil
	}
	_, err = e.reg.SetDBUserGrants(id(u.ID), []GrantRequest{{DatabaseID: shop.ID, Privileges: "all"}, {DatabaseID: blog.ID, Privileges: "read_only"}})
	re := wantKind(t, err, ErrHelper)
	if !strings.Contains(re.Note, "rollback did not finish") || !strings.Contains(re.Note, "set grant on shop for app@localhost") {
		t.Fatalf("note = %q", re.Note)
	}
	e.h.after = nil
	if got, err := e.reg.GetUser(id(u.ID)); err != nil || len(got.Grants) != 1 || got.Grants[0].Privileges != "SELECT" {
		t.Fatalf("a failed grant change saved rows: %+v %v", got, err)
	}

	e.h.calls = nil
	got, err := e.reg.SetDBUserGrants(id(u.ID), []GrantRequest{{DatabaseID: blog.ID, Privileges: "read_only"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.h.calls, []string{rpc.ActionDBGrantSet, rpc.ActionDBGrantRevoke}) ||
		len(got.Grants) != 1 || got.Grants[0].Database != "blog" || got.Grants[0].Privileges != "read_only" {
		t.Fatalf("grants = %+v, calls %v", got.Grants, e.h.calls)
	}
}

func TestDBRegistryAdopt(t *testing.T) {
	e := newRegistryEnv(t)
	e.x.out = "D\tmysql\tlatin1\tlatin1_swedish_ci\nD\twordpress\tutf8mb4\tutf8mb4_unicode_ci\n" +
		"U\t'wp'@'localhost'\t\t\nG\t'wp'@'localhost'\twordpress\tSELECT\n"

	if _, err := e.reg.AdoptObject(AdoptRequest{Type: RegistryDatabase, Name: "mysql"}); err == nil {
		t.Fatal("adopted a system database")
	} else if wantKind(t, err, ErrInvalid).Fields[0].Field != "name" {
		t.Fatal(err)
	}
	if _, err := e.reg.AdoptObject(AdoptRequest{Type: RegistryDatabase, Name: "absent"}); err == nil {
		t.Fatal("adopted a missing database")
	} else if wantKind(t, err, ErrNotFound).What != "database on the server" {
		t.Fatal(err)
	}

	got, err := e.reg.AdoptObject(AdoptRequest{Type: RegistryDatabase, Name: "wordpress"})
	if err != nil {
		t.Fatal(err)
	}
	if x := got.(*Database); x.Name != "wordpress" || x.Collation != "utf8mb4_unicode_ci" || len(x.Grants) != 0 {
		t.Fatalf("adopted = %+v", x)
	}
	// The user's adoption brings the grant on the registered database along.
	got, err = e.reg.AdoptObject(AdoptRequest{Type: RegistryUser, Name: "wp"})
	if err != nil {
		t.Fatal(err)
	}
	if u := got.(*DBUser); u.Host != "localhost" || len(u.Grants) != 1 || u.Grants[0].Privileges != "SELECT" {
		t.Fatalf("adopted = %+v", u)
	}
	if _, err := e.reg.AdoptObject(AdoptRequest{Type: RegistryDatabase, Name: "wordpress"}); err == nil {
		t.Fatal("adopted twice")
	} else if wantKind(t, err, ErrExists).Fields[0].Message != "is already managed by the panel" {
		t.Fatal(err)
	}
	owned, err := dbm.LoadOwned(e.ownedFile)
	if err != nil || !reflect.DeepEqual(owned.DBs, []string{"wordpress"}) || !reflect.DeepEqual(owned.Users, []string{"wp@localhost"}) {
		t.Fatalf("ledger = %+v %v", owned, err)
	}
}

func TestDBRegistryAdoptClaimSurvivesFailedSave(t *testing.T) {
	e := newRegistryEnv(t)
	e.x.out = "D\twordpress\tutf8mb4\tutf8mb4_unicode_ci\n"
	if _, err := e.db.Exec(`CREATE TRIGGER no_insert BEFORE INSERT ON databases BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := e.reg.AdoptObject(AdoptRequest{Type: RegistryDatabase, Name: "wordpress"})
	wantKind(t, err, ErrAdoptNotSaved)
	if _, err := e.db.Exec(`DROP TRIGGER no_insert`); err != nil {
		t.Fatal(err)
	}
	// The claim is in the ledger, so sync imports it without a new claim.
	e.h.calls = nil
	view, err := e.reg.SyncRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.h.calls, []string{rpc.ActionDBList}) || len(view.Databases) != 1 || !view.Databases[0].Registered {
		t.Fatalf("sync = %+v, calls %v", view, e.h.calls)
	}
}

func TestDBRegistrySyncImportsOwnedObjects(t *testing.T) {
	e := newRegistryEnv(t)
	if err := dbm.SaveOwned(e.ownedFile, dbm.Owned{DBs: []string{"shop", "mysql"}, Users: []string{"app@localhost"}}); err != nil {
		t.Fatal(err)
	}
	e.x.out = "D\tshop\tutf8mb4\tutf8mb4_bin\nD\tmysql\tlatin1\tlatin1_swedish_ci\nD\tforeign\tutf8mb4\tutf8mb4_bin\n" +
		"U\t'app'@'localhost'\t\t\nU\t'other'@'localhost'\t\t\n" +
		"G\t'app'@'localhost'\tshop\tSELECT\nG\t'other'@'localhost'\tshop\tSELECT\n"
	for range 2 { // idempotent
		view, err := e.reg.SyncRegistry()
		if err != nil {
			t.Fatal(err)
		}
		flags := map[string][2]bool{}
		for _, x := range view.Databases {
			flags[x.Name] = [2]bool{x.Registered, x.Adoptable}
		}
		for _, u := range view.Users {
			flags[u.User+"@"+u.Host] = [2]bool{u.Registered, u.Adoptable}
		}
		if want := map[string][2]bool{"shop": {true, false}, "mysql": {false, false}, "foreign": {false, true},
			"app@localhost": {true, false}, "other@localhost": {false, true}}; !reflect.DeepEqual(flags, want) {
			t.Fatalf("flags = %v", flags)
		}
	}
	list, total, err := e.reg.ListUsers(ListQuery{PerPage: 10, SortField: "name"})
	if err != nil || total != 1 || len(list[0].Grants) != 1 || list[0].Grants[0].Database != "shop" {
		t.Fatalf("users = %+v %d %v", list, total, err)
	}
}

func TestDBRegistryResumesTwoPhaseDelete(t *testing.T) {
	e := newRegistryEnv(t)
	u, err := e.reg.CreateDBUser(CreateUserRequest{Name: "app", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	e.h.fail[rpc.ActionDBUserDrop] = &rpc.Error{Code: rpc.CodeDBDropUnknown, Message: "lost connection"}
	wantKind(t, e.reg.DeleteDBUser(id(u.ID)), ErrDropUnconfirmed)
	delete(e.h.fail, rpc.ActionDBUserDrop)
	if s, _ := e.deletionState(t, "db_users", u.ID); s != string(registryDeletionDropping) {
		t.Fatalf("deletion_state = %q", s)
	}
	// While the deletion is pending no other change touches the account.
	e.h.calls = nil
	if _, err := e.reg.SetDBUserPassword(id(u.ID), SetPasswordRequest{Generate: true}); err == nil || len(e.h.calls) != 0 {
		t.Fatalf("password change on a pending deletion: %v %v", err, e.h.calls)
	} else {
		wantKind(t, err, ErrPendingDeletion)
	}
	// The ledger still claims the account: the drop is not proven.
	if err := e.reg.DeleteDBUser(id(u.ID)); !reflect.DeepEqual(e.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("resume called %v (%v)", e.h.calls, err)
	} else {
		wantKind(t, err, ErrDropUnverified)
	}
	// Once the ledger released it, the resume only removes the row.
	if err := dbm.SaveOwned(e.ownedFile, dbm.Owned{DBs: []string{}, Users: []string{}}); err != nil {
		t.Fatal(err)
	}
	e.h.calls = nil
	if err := e.reg.DeleteDBUser(id(u.ID)); err != nil || !reflect.DeepEqual(e.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("resume: %v, calls %v", err, e.h.calls)
	}
	if _, ok := e.deletionState(t, "db_users", u.ID); ok {
		t.Fatal("row kept after the resumed deletion")
	}
}

func TestDBRegistryDeleteFinishesAfterFailedRowDelete(t *testing.T) {
	e := newRegistryEnv(t)
	x, err := e.reg.CreateDatabase(CreateDBRequest{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.reg.DeleteDatabase(id(x.ID), "wrong"); err == nil {
		t.Fatal("deleted without the confirmation")
	} else if wantKind(t, err, ErrInvalid).Fields[0].Field != "confirm" {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`CREATE TRIGGER no_delete BEFORE DELETE ON databases BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	wantKind(t, e.reg.DeleteDatabase(id(x.ID), "shop"), ErrDeleteNotSaved)
	if s, _ := e.deletionState(t, "databases", x.ID); s != string(registryDeletionDropped) {
		t.Fatalf("deletion_state = %q", s)
	}
	if _, err := e.db.Exec(`DROP TRIGGER no_delete`); err != nil {
		t.Fatal(err)
	}
	e.h.calls = nil
	if err := e.reg.DeleteDatabase(id(x.ID), "shop"); err != nil || len(e.h.calls) != 0 {
		t.Fatalf("resume of an acknowledged drop: %v, calls %v", err, e.h.calls)
	}
	if _, ok := e.deletionState(t, "databases", x.ID); ok {
		t.Fatal("row kept after the resumed deletion")
	}
}

func TestRemoveSiteWithDatabaseForgetsOnlyTheDroppedRows(t *testing.T) {
	e := newRegistryEnv(t)
	if _, err := e.db.Exec(`INSERT INTO databases (id, name, charset, collation, created_at) VALUES (1, 'site_db', 'utf8mb4', 'utf8mb4_bin', 0), (2, 'other_db', 'utf8mb4', 'utf8mb4_bin', 0);
		INSERT INTO db_users (id, name, host, created_at, updated_at) VALUES (1, 'site_user', 'localhost', 0, 0), (2, 'site_user', '127.0.0.1', 0, 0);
		INSERT INTO db_grants (database_id, user_id, privileges) VALUES (1, 1, 'all'), (2, 2, 'read_only')`); err != nil {
		t.Fatal(err)
	}
	reg := &Registry{db: e.db}
	count := func(q string) int {
		var n int
		if err := e.db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	dropped := rpc.SiteRemoveResult{Database: &rpc.SiteDatabaseRef{Name: "site_db", User: "site_user"}}

	failed := errors.New("helper down")
	if _, err := reg.RemoveSiteWithDatabase(context.Background(), func(context.Context) (rpc.SiteRemoveResult, error) {
		if reg.mu.TryLock() {
			t.Error("registry lock not held while the helper removes the site")
		}
		return dropped, failed
	}); !errors.Is(err, failed) {
		t.Fatalf("err = %v", err)
	}
	if n := count(`SELECT count(*) FROM databases`); n != 2 {
		t.Fatalf("a failed removal forgot rows: %d databases", n)
	}

	if _, err := reg.RemoveSiteWithDatabase(context.Background(), func(context.Context) (rpc.SiteRemoveResult, error) {
		return dropped, nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reg.mu.TryLock() {
		t.Fatal("registry lock leaked")
	}
	reg.mu.Unlock()
	if n := count(`SELECT count(*) FROM databases WHERE name = 'site_db'`); n != 0 {
		t.Error("dropped database row kept")
	}
	if n := count(`SELECT count(*) FROM db_users WHERE name = 'site_user' AND host = 'localhost'`); n != 0 {
		t.Error("dropped site account row kept")
	}
	if n := count(`SELECT count(*) FROM db_users WHERE host = '127.0.0.1'`); n != 1 {
		t.Error("other account of the same name forgotten")
	}
	if n := count(`SELECT count(*) FROM db_grants`); n != 1 {
		t.Errorf("grants = %d, want 1 (cascade)", n)
	}

	var none *Registry
	if _, err := none.RemoveSiteWithDatabase(context.Background(), func(context.Context) (rpc.SiteRemoveResult, error) {
		return rpc.SiteRemoveResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestPackageStaysHTTPFree enforces that internal/panel/databases has no HTTP
// or panel/api imports.
func TestPackageStaysHTTPFree(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if strings.Contains(imp.Path.Value, "gofiber") || strings.Contains(imp.Path.Value, "panel/api") {
				t.Errorf("%s imports %s", name, imp.Path.Value)
			}
		}
	}
}
