package server

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	dbm "meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/helper"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

// registryEnv is a databaseRegistry over a temp SQLite store and a real
// helper.Server (DB engine, temp ownership ledger, recording SQL client)
// behind a fakeHelper. It drives the registry directly, without HTTP.
type registryEnv struct {
	reg       *databaseRegistry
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
	srv, err := helper.New(helper.Config{DB: state.DB{Engine: "mariadb", Service: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"},
		OwnedFile: ownedFile, Runner: x})
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h := &fakeHelper{srv: srv, fail: map[string]error{}}
	env := &state.Env{DB: state.DB{Engine: "mariadb"}}
	return &registryEnv{reg: &databaseRegistry{db: db, env: env, h: rpc.NewClientWithCaller(h)}, h: h, x: x, db: db, ownedFile: ownedFile}
}

// wantKind fails unless err is a *dbRegistryError of kind and returns it.
func wantKind(t *testing.T, err error, kind dbErrKind) *dbRegistryError {
	t.Helper()
	var re *dbRegistryError
	if !errors.As(err, &re) || re.kind != kind {
		t.Fatalf("err = %#v, want registry error kind %d", err, kind)
	}
	return re
}

func (e *registryEnv) deletionState(t *testing.T, table string, id int64) (string, bool) {
	t.Helper()
	var state string
	err := e.db.QueryRow(`SELECT deletion_state FROM `+table+` WHERE id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return state, true
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func TestDBRegistryRefusesWithoutHTTP(t *testing.T) {
	e := newRegistryEnv(t)
	if _, err := e.reg.createDatabase(dbReq{Name: "shop"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.reg.createDatabase(dbReq{Name: "shop"})
	if re := wantKind(t, err, dbErrExists); !reflect.DeepEqual(re.fields, []dbField{{"name", "already exists"}}) {
		t.Fatalf("fields = %v", re.fields)
	}
	_, err = e.reg.createDatabase(dbReq{Name: "other", Charset: "latin1", Collation: "utf8mb4_bin"})
	if re := wantKind(t, err, dbErrInvalid); re.fields[0].Field != "collation" {
		t.Fatalf("fields = %v", re.fields)
	}
	e.h.fail[rpc.ActionDBCreate] = &rpc.Error{Code: rpc.CodeDBExists, Message: "exists"}
	_, err = e.reg.createDatabase(dbReq{Name: "taken"})
	if re := wantKind(t, err, dbErrExists); re.fields[0].Message != "already exists on the database server" {
		t.Fatalf("fields = %v", re.fields)
	}
	e.h.fail[rpc.ActionDBCreate] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "boom"}
	_, err = e.reg.createDatabase(dbReq{Name: "broken"})
	var he *rpc.Error
	if re := wantKind(t, err, dbErrHelper); !errors.As(re, &he) || he.Code != rpc.CodeDBFailed {
		t.Fatalf("helper cause lost: %v", err)
	}
	if _, err := e.reg.getDB("nope"); wantKind(t, err, dbErrNotFound).what != "database" {
		t.Fatal(err)
	}
	if _, err := e.reg.getUser("99"); wantKind(t, err, dbErrNotFound).what != "database user" {
		t.Fatal(err)
	}
	e.reg.env = &state.Env{}
	if _, err := e.reg.createDatabase(dbReq{Name: "late"}); err == nil {
		t.Fatal("created without a database server")
	} else {
		wantKind(t, err, dbErrNotInstalled)
	}
}

func TestDBRegistryResolvesGrants(t *testing.T) {
	e := newRegistryEnv(t)
	shop, err := e.reg.createDatabase(dbReq{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	blog, err := e.reg.createDatabase(dbReq{Name: "blog"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.reg.createDBUser(dbUserReq{Name: "app", Generate: true, Grants: []grantReq{
		{DatabaseID: shop.ID, Privileges: "all"}, {DatabaseID: shop.ID, Privileges: "all"}, {DatabaseID: 99, Privileges: "all"}}})
	if re := wantKind(t, err, dbErrInvalid); !reflect.DeepEqual(re.fields, []dbField{
		{"grants[1].database_id", "is duplicated"}, {"grants[2].database_id", "does not exist"}}) {
		t.Fatalf("fields = %v", re.fields)
	}
	if _, err := e.reg.createDBUser(dbUserReq{Name: "app", Password: "x", Generate: true}); err == nil {
		t.Fatal("password and generate_password both accepted")
	} else if wantKind(t, err, dbErrInvalid).fields[0].Field != "password" {
		t.Fatal(err)
	}

	// Privileges are stored canonical, whatever spelling was asked for.
	u, err := e.reg.createDBUser(dbUserReq{Name: "app", Generate: true, Grants: []grantReq{{DatabaseID: shop.ID, Privileges: "SELECT, select"}}})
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
	_, err = e.reg.setDBUserGrants(id(u.ID), []grantReq{{DatabaseID: shop.ID, Privileges: "all"}, {DatabaseID: blog.ID, Privileges: "read_only"}})
	re := wantKind(t, err, dbErrHelper)
	if !strings.Contains(re.note, "rollback did not finish") || !strings.Contains(re.note, "set grant on shop for app@localhost") {
		t.Fatalf("note = %q", re.note)
	}
	e.h.after = nil
	if got, err := e.reg.getUser(id(u.ID)); err != nil || len(got.Grants) != 1 || got.Grants[0].Privileges != "SELECT" {
		t.Fatalf("a failed grant change saved rows: %+v %v", got, err)
	}

	e.h.calls = nil
	got, err := e.reg.setDBUserGrants(id(u.ID), []grantReq{{DatabaseID: blog.ID, Privileges: "read_only"}})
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

	if _, err := e.reg.adoptObject(adoptReq{Type: registryDatabase, Name: "mysql"}); err == nil {
		t.Fatal("adopted a system database")
	} else if wantKind(t, err, dbErrInvalid).fields[0].Field != "name" {
		t.Fatal(err)
	}
	if _, err := e.reg.adoptObject(adoptReq{Type: registryDatabase, Name: "absent"}); err == nil {
		t.Fatal("adopted a missing database")
	} else if wantKind(t, err, dbErrNotFound).what != "database on the server" {
		t.Fatal(err)
	}

	got, err := e.reg.adoptObject(adoptReq{Type: registryDatabase, Name: "wordpress"})
	if err != nil {
		t.Fatal(err)
	}
	if x := got.(*Database); x.Name != "wordpress" || x.Collation != "utf8mb4_unicode_ci" || len(x.Grants) != 0 {
		t.Fatalf("adopted = %+v", x)
	}
	// The user's adoption brings the grant on the registered database along.
	got, err = e.reg.adoptObject(adoptReq{Type: registryUser, Name: "wp"})
	if err != nil {
		t.Fatal(err)
	}
	if u := got.(*DBUser); u.Host != "localhost" || len(u.Grants) != 1 || u.Grants[0].Privileges != "SELECT" {
		t.Fatalf("adopted = %+v", u)
	}
	if _, err := e.reg.adoptObject(adoptReq{Type: registryDatabase, Name: "wordpress"}); err == nil {
		t.Fatal("adopted twice")
	} else if wantKind(t, err, dbErrExists).fields[0].Message != "is already managed by the panel" {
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
	_, err := e.reg.adoptObject(adoptReq{Type: registryDatabase, Name: "wordpress"})
	wantKind(t, err, dbErrAdoptNotSaved)
	if _, err := e.db.Exec(`DROP TRIGGER no_insert`); err != nil {
		t.Fatal(err)
	}
	// The claim is in the ledger, so sync imports it without a new claim.
	e.h.calls = nil
	view, err := e.reg.syncRegistry()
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
		view, err := e.reg.syncRegistry()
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
	list, total, err := e.reg.listUsers(api.ListQuery{Page: 1, PerPage: 10, Sort: api.Sort{Field: "name"}})
	if err != nil || total != 1 || len(list[0].Grants) != 1 || list[0].Grants[0].Database != "shop" {
		t.Fatalf("users = %+v %d %v", list, total, err)
	}
}

func TestDBRegistryResumesTwoPhaseDelete(t *testing.T) {
	e := newRegistryEnv(t)
	u, err := e.reg.createDBUser(dbUserReq{Name: "app", Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	e.h.fail[rpc.ActionDBUserDrop] = &rpc.Error{Code: rpc.CodeDBDropUnknown, Message: "lost connection"}
	wantKind(t, e.reg.deleteDBUser(id(u.ID)), dbErrDropUnconfirmed)
	delete(e.h.fail, rpc.ActionDBUserDrop)
	if state, _ := e.deletionState(t, "db_users", u.ID); state != string(registryDeletionDropping) {
		t.Fatalf("deletion_state = %q", state)
	}
	// While the deletion is pending no other change touches the account.
	e.h.calls = nil
	if _, err := e.reg.setDBUserPassword(id(u.ID), dbPasswordReq{Generate: true}); err == nil || len(e.h.calls) != 0 {
		t.Fatalf("password change on a pending deletion: %v %v", err, e.h.calls)
	} else {
		wantKind(t, err, dbErrPendingDeletion)
	}
	// The ledger still claims the account: the drop is not proven.
	if err := e.reg.deleteDBUser(id(u.ID)); !reflect.DeepEqual(e.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("resume called %v (%v)", e.h.calls, err)
	} else {
		wantKind(t, err, dbErrDropUnverified)
	}
	// Once the ledger released it, the resume only removes the row.
	if err := dbm.SaveOwned(e.ownedFile, dbm.Owned{DBs: []string{}, Users: []string{}}); err != nil {
		t.Fatal(err)
	}
	e.h.calls = nil
	if err := e.reg.deleteDBUser(id(u.ID)); err != nil || !reflect.DeepEqual(e.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("resume: %v, calls %v", err, e.h.calls)
	}
	if _, ok := e.deletionState(t, "db_users", u.ID); ok {
		t.Fatal("row kept after the resumed deletion")
	}
}

func TestDBRegistryDeleteFinishesAfterFailedRowDelete(t *testing.T) {
	e := newRegistryEnv(t)
	x, err := e.reg.createDatabase(dbReq{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.reg.deleteDatabase(id(x.ID), "wrong"); err == nil {
		t.Fatal("deleted without the confirmation")
	} else if wantKind(t, err, dbErrInvalid).fields[0].Field != "confirm" {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`CREATE TRIGGER no_delete BEFORE DELETE ON databases BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	wantKind(t, e.reg.deleteDatabase(id(x.ID), "shop"), dbErrDeleteNotSaved)
	if state, _ := e.deletionState(t, "databases", x.ID); state != string(registryDeletionDropped) {
		t.Fatalf("deletion_state = %q", state)
	}
	if _, err := e.db.Exec(`DROP TRIGGER no_delete`); err != nil {
		t.Fatal(err)
	}
	e.h.calls = nil
	if err := e.reg.deleteDatabase(id(x.ID), "shop"); err != nil || len(e.h.calls) != 0 {
		t.Fatalf("resume of an acknowledged drop: %v, calls %v", err, e.h.calls)
	}
	if _, ok := e.deletionState(t, "databases", x.ID); ok {
		t.Fatal("row kept after the resumed deletion")
	}
}

// TestDBRegistryErrAdapter pins the API error of every registry error kind;
// these are the statuses, codes and messages the handlers always sent.
func TestDBRegistryErrAdapter(t *testing.T) {
	type field struct{ f, m string }
	for _, tc := range []struct {
		err    error
		status int
		code   string
		msg    string
		fields []field
	}{
		{dbErr(dbErrNotInstalled), 409, "db_not_installed", "no database server is installed", nil},
		{dbNotFound("database user"), 404, "not_found", "database user not found", nil},
		{dbInvalid(dbField{"confirm", "must equal the database name"}), 422, "validation_failed", "validation failed", []field{{"confirm", "must equal the database name"}}},
		{dbExists("name", "already exists"), 409, "conflict", "the name already exists", []field{{"name", "already exists"}}},
		{dbErr(dbErrPendingDeletion), 409, "conflict", "A database or account involved in this change has a pending deletion. Retry that deletion or sync the database registry.", nil},
		{dbErr(dbErrDropUnconfirmed), 502, "helper_failed", "The database server did not confirm the drop. Retry deletion or sync the database registry to check its status.", nil},
		{dbErr(dbErrDropUnverified), 409, "conflict", "The panel cannot confirm the drop. Check the object on the database server before continuing.", nil},
		{dbErr(dbErrAdoptNotSaved), 500, "internal", "Ownership was recorded, but the panel could not save the registry entry. Retry adoption or sync the database registry.", nil},
		{dbErr(dbErrDeleteNotSaved), 500, "internal", "The drop succeeded, but the panel could not save the change. Retry deletion or sync the database registry.", nil},
		{dbHelperFailure(&rpc.Error{Code: rpc.CodeDBFailed}), 502, "db_failed", "the database server rejected the operation", nil},
		{dbHelperFailure(errors.New("dial")), 502, "helper_unavailable", "the privileged helper is unavailable", nil},
		{unfinished(dbHelperFailure(&rpc.Error{Code: rpc.CodeDBFailed}), []string{"grant x"}), 502, "db_failed",
			"the database server rejected the operation The rollback did not finish; not undone: grant x. The panel's record and the server may disagree.", nil},
	} {
		var ae *api.Error
		if !errors.As(dbRegistryErr(tc.err), &ae) {
			t.Fatalf("%v: not an API error", tc.err)
		}
		var fields []field
		for _, f := range ae.Fields {
			fields = append(fields, field{f.Field, f.Message})
		}
		if ae.Status != tc.status || ae.Code != tc.code || ae.Message != tc.msg || !reflect.DeepEqual(fields, tc.fields) {
			t.Errorf("%v -> %d %s %q %v", tc.err, ae.Status, ae.Code, ae.Message, fields)
		}
	}
	plain := errors.New("sql")
	if dbRegistryErr(plain) != plain || dbRegistryErr(nil) != nil {
		t.Fatal("a non-registry error was changed")
	}
	var ae *api.Error
	if !errors.As((&databaseRegistry{env: &state.Env{}}).needEngine(), &ae) || ae.Status != fiber.StatusConflict {
		t.Fatal("needEngine is not an API error")
	}
}

// TestDBRegistryFilesStayHTTPFree keeps the registry's files free of HTTP:
// no fiber, and from the api package only the parsed list query.
func TestDBRegistryFilesStayHTTPFree(t *testing.T) {
	for _, name := range []string{"dbregistry.go", "dbregistry_err.go", "dbadopt.go", "dbdelete.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			if strings.Contains(imp.Path.Value, "gofiber") {
				t.Errorf("%s imports %s", name, imp.Path.Value)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok && x.Name == "api" && n.Sel.Name != "ListQuery" {
					t.Errorf("%s uses api.%s", name, n.Sel.Name)
				}
			case *ast.CallExpr:
				if fn, ok := n.Fun.(*ast.Ident); ok && (fn.Name == "invalid" || fn.Name == "conflict" || fn.Name == "dbRegistryErr") {
					t.Errorf("%s calls the HTTP mapper %s", name, fn.Name)
				}
			case *ast.Ident:
				if n.Name == "helperErr" {
					t.Errorf("%s refers to helperErr", name)
				}
			}
			return true
		})
	}
}
