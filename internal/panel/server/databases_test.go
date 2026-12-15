package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	dbm "meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/api"
	"meow/internal/panel/databases"
	"meow/internal/panel/helper"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

// sqlExec records what the real helper would feed the DB client.
type sqlExec struct {
	argv  [][]string
	stdin []string
	out   string // returned by every client run (e.g. a listing)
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

type dbEnv struct {
	*siteEnv
	x         *sqlExec
	ownedFile string
}

// newDBEnv is newSiteEnv with a helper that has a DB engine, so every
// argument the panel sends passes the helper's own validation.
func newDBEnv(t *testing.T) *dbEnv {
	t.Helper()
	se := newSiteEnv(t)
	x := &sqlExec{}
	ownedFile := filepath.Join(t.TempDir(), "state.db")
	srv, err := helper.New(helper.Config{DB: state.DB{Engine: "mariadb", Service: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"},
		OwnedFile: ownedFile, Runner: x})
	if err != nil {
		t.Fatal(err)
	}
	se.h.srv = srv
	return &dbEnv{se, x, ownedFile}
}

func (de *dbEnv) mustCreate(t *testing.T, url string, body any) map[string]any {
	t.Helper()
	code, out := de.req(t, "POST", url, body)
	if code != 201 {
		t.Fatalf("POST %s: %d %v", url, code, out)
	}
	return out["data"].(map[string]any)
}

func idOf(m map[string]any) string { return fmt.Sprint(int(m["id"].(float64))) }

func TestDBRoutesRequireAuth(t *testing.T) {
	de := newDBEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/db-server"}, {"POST", "/api/v1/db-server/sync"}, {"GET", "/api/v1/databases"}, {"POST", "/api/v1/databases"},
		{"GET", "/api/v1/databases/1"}, {"DELETE", "/api/v1/databases/1?confirm=x"}, {"GET", "/api/v1/db-users"},
		{"POST", "/api/v1/db-users"}, {"GET", "/api/v1/db-users/1"}, {"POST", "/api/v1/db-users/1/password"},
		{"PUT", "/api/v1/db-users/1/grants"}, {"DELETE", "/api/v1/db-users/1"}} {
		if res, _ := do(t, de.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	if len(de.h.calls) != 0 {
		t.Fatal(de.h.calls)
	}
}

func TestDBServerInfo(t *testing.T) {
	de := newDBEnv(t)
	code, out := de.req(t, "GET", "/api/v1/db-server", nil)
	d := out["data"].(map[string]any)
	if code != 200 || d["engine"] != "mariadb" || len(d["privileges"].([]any)) != 3 || len(d["hosts"].([]any)) != 2 ||
		d["reserved_db_prefix"] != "test_" || !strings.Contains(fmt.Sprint(d["reserved_names"]), "information_schema") {
		t.Fatalf("%d %v", code, out)
	}
	r := dbm.GetRules()
	if d["name_pattern"] != r.NamePattern || d["password_pattern"] != r.PasswordPattern ||
		!reflect.DeepEqual(d["privileges"], []any{"read_only", "read_write", "all"}) {
		t.Fatalf("rules not shipped: %v", d)
	}
}

func TestDBHostValidatedFromRules(t *testing.T) {
	de := newDBEnv(t)
	for _, h := range dbm.Hosts {
		if code, out := de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "u_" + strings.ReplaceAll(h, ".", "_"), "host": h, "generate_password": true}); code != 201 {
			t.Fatalf("%s: %d %v", h, code, out)
		}
	}
	if code, _ := de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "evil", "host": "%", "generate_password": true}); code != 422 {
		t.Fatal(code)
	}
}

func TestDatabaseCreateShowDelete(t *testing.T) {
	de := newDBEnv(t)
	d := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop_db"})
	if d["name"] != "shop_db" || d["charset"] != "utf8mb4" || d["collation"] != "utf8mb4_unicode_ci" || len(d["grants"].([]any)) != 0 {
		t.Fatalf("%v", d)
	}
	if !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBCreate}) ||
		de.x.stdin[0] != "CREATE DATABASE `shop_db` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n" {
		t.Fatalf("%v %q", de.h.calls, de.x.stdin)
	}
	id := idOf(d)
	if code, out := de.req(t, "GET", "/api/v1/databases/"+id, nil); code != 200 || out["data"].(map[string]any)["name"] != "shop_db" {
		t.Fatalf("%d %v", code, out)
	}
	d = de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "legacy", "charset": "latin1", "collation": "latin1_bin"})
	if d["collation"] != "latin1_bin" {
		t.Fatal(d)
	}

	// duplicate in the registry: 409 before any helper call
	code, out := de.req(t, "POST", "/api/v1/databases", map[string]any{"name": "shop_db"})
	if c, _, f := errOf(out); code != 409 || c != "conflict" || f["name"] == "" || len(de.h.calls) != 0 {
		t.Fatalf("%d %v %v", code, out, de.h.calls)
	}

	// destructive delete needs ?confirm=<name>
	for _, q := range []string{"", "?confirm=", "?confirm=shop", "?confirm=SHOP_DB"} {
		code, out := de.req(t, "DELETE", "/api/v1/databases/"+id+q, nil)
		if c, _, f := errOf(out); code != 422 || c != "validation_failed" || f["confirm"] == "" || len(de.h.calls) != 0 {
			t.Fatalf("%q: %d %v", q, code, out)
		}
	}
	if code, out := de.req(t, "DELETE", "/api/v1/databases/"+id+"?confirm=shop_db", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBDrop}) {
		t.Fatal(de.h.calls)
	}
	if code, _ := de.req(t, "GET", "/api/v1/databases/"+id, nil); code != 404 {
		t.Fatal(code)
	}
}

// Only registry rows can be dropped or changed: unknown ids never reach the rpc.
func TestUnregisteredObjectsUntouchable(t *testing.T) {
	de := newDBEnv(t)
	for _, r := range [][2]string{{"DELETE", "/api/v1/databases/1?confirm=mysql"}, {"DELETE", "/api/v1/databases/x?confirm=x"},
		{"DELETE", "/api/v1/db-users/1"}, {"POST", "/api/v1/db-users/1/password"}, {"PUT", "/api/v1/db-users/1/grants"}} {
		body := map[string]any{"generate_password": true, "grants": []any{}}
		if code, _ := de.req(t, r[0], r[1], body); code != 404 || len(de.h.calls) != 0 {
			t.Errorf("%v: %d %v", r, code, de.h.calls)
		}
	}
}

func TestDatabaseValidation(t *testing.T) {
	de := newDBEnv(t)
	for _, c := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{}, "name"},
		{map[string]any{"name": "Shop"}, "name"},
		{map[string]any{"name": "shop`; DROP DATABASE mysql; --"}, "name"},
		{map[string]any{"name": "a'b"}, "name"},
		{map[string]any{"name": "shop db"}, "name"},
		{map[string]any{"name": "shop\nx"}, "name"},
		{map[string]any{"name": "shöp"}, "name"},
		{map[string]any{"name": strings.Repeat("a", 33)}, "name"},
		{map[string]any{"name": "mysql"}, "name"},
		{map[string]any{"name": "information_schema"}, "name"},
		{map[string]any{"name": "test"}, "name"},
		{map[string]any{"name": "test_shop"}, "name"},
		{map[string]any{"name": "shop", "charset": "utf8"}, "charset"},
		{map[string]any{"name": "shop", "charset": "latin1", "collation": "utf8mb4_bin"}, "collation"},
		{map[string]any{"name": "shop", "collation": "utf8mb4_bin; DROP"}, "collation"},
	} {
		code, out := de.req(t, "POST", "/api/v1/databases", c.body)
		if ec, _, f := errOf(out); code != 422 || ec != "validation_failed" || f[c.field] == "" {
			t.Errorf("%v: %d %v", c.body, code, out)
		}
	}
	if len(de.h.calls) != 0 {
		t.Fatal(de.h.calls)
	}
}

func TestDBHelperErrors(t *testing.T) {
	de := newDBEnv(t)
	de.h.fail[rpc.ActionDBCreate] = &rpc.Error{Code: rpc.CodeDBExists, Message: "already exists"}
	code, out := de.req(t, "POST", "/api/v1/databases", map[string]any{"name": "shop"})
	if c, _, f := errOf(out); code != 409 || c != "conflict" || f["name"] != "already exists on the database server" {
		t.Fatalf("%d %v", code, out)
	}
	for err, want := range map[error][2]any{
		&rpc.Error{Code: rpc.CodeDBFailed, Message: "db client failed: ERROR 1045 (28000)"}: {502, "db_failed"},
		&rpc.Error{Code: rpc.CodeTimeout, Message: "db client: context deadline exceeded"}:  {502, "helper_failed"},
		&rpc.Error{Code: rpc.CodeInvalidArgs, Message: "invalid or reserved database name"}: {422, "helper_rejected"},
	} {
		de.h.fail[rpc.ActionDBCreate] = err
		code, out := de.req(t, "POST", "/api/v1/databases", map[string]any{"name": "shop"})
		c, msg, _ := errOf(out)
		if code != want[0] || c != want[1] || strings.Contains(msg, "ERROR") || strings.Contains(msg, "context") {
			t.Errorf("%v: %d %v", err, code, out)
		}
	}
	if _, out := de.req(t, "GET", "/api/v1/databases", nil); out["meta"].(map[string]any)["total"] != 0.0 {
		t.Fatal("stored despite helper failure")
	}
}

func TestDBNotInstalled(t *testing.T) {
	de := newDBEnv(t)
	de.env.DB = state.DB{}
	code, out := de.req(t, "POST", "/api/v1/databases", map[string]any{"name": "shop"})
	if c, _, _ := errOf(out); code != 409 || c != "db_not_installed" || len(de.h.calls) != 0 {
		t.Fatalf("%d %v", code, out)
	}
	code, out = de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true})
	if c, _, _ := errOf(out); code != 409 || c != "db_not_installed" {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ := de.req(t, "GET", "/api/v1/databases", nil); code != 200 {
		t.Fatal(code)
	}
}

// captureLog collects log output for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

func TestDBUserCreateGeneratedPassword(t *testing.T) {
	logs := captureLog(t)
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	de.x.argv, de.x.stdin = nil, nil
	u := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true,
		"grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"}}})
	pw, _ := u["password"].(string)
	if len(pw) != 26 || !dbm.ValidPassword(pw) || u["host"] != "localhost" {
		t.Fatalf("%v", u)
	}
	g := u["grants"].([]any)
	if len(g) != 1 || g[0].(map[string]any)["database"] != "shop" || g[0].(map[string]any)["privileges"] != "all" {
		t.Fatalf("%v", u)
	}
	if !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBUserCreate, rpc.ActionDBGrantSet}) {
		t.Fatal(de.h.calls)
	}
	if de.x.stdin[0] != "CREATE USER 'app'@'localhost' IDENTIFIED BY '"+pw+"';\n" ||
		!strings.HasSuffix(de.x.stdin[len(de.x.stdin)-1], "GRANT ALL PRIVILEGES ON `shop`.* TO 'app'@'localhost';\n") {
		t.Fatalf("%q", de.x.stdin)
	}
	if strings.Contains(fmt.Sprint(de.x.argv), pw) {
		t.Fatal("password in argv")
	}
	// returned once: never in reads, never stored, never logged
	for _, url := range []string{"/api/v1/db-users/" + idOf(u), "/api/v1/db-users", "/api/v1/databases/" + idOf(db), "/api/v1/databases"} {
		_, out := de.req(t, "GET", url, nil)
		if b := fmt.Sprint(out); strings.Contains(b, pw) || strings.Contains(b, "password") {
			t.Fatalf("%s: %v", url, out)
		}
	}
	dump, _ := os.ReadFile(de.dbPath)
	wal, _ := os.ReadFile(de.dbPath + "-wal")
	if len(dump)+len(wal) == 0 || bytes.Contains(dump, []byte(pw)) || bytes.Contains(wal, []byte(pw)) {
		t.Fatal("password stored")
	}
	if strings.Contains(logs.String(), pw) {
		t.Fatal("password logged")
	}
	// the database shows the grant too
	_, out := de.req(t, "GET", "/api/v1/databases/"+idOf(db), nil)
	if g := out["data"].(map[string]any)["grants"].([]any); len(g) != 1 || g[0].(map[string]any)["user"] != "app" {
		t.Fatal(out)
	}
	// duplicate name
	code, out := de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true})
	if c, _, f := errOf(out); code != 409 || c != "conflict" || f["name"] == "" || len(de.h.calls) != 0 {
		t.Fatalf("%d %v", code, out)
	}
}

func TestDBUserValidation(t *testing.T) {
	logs := captureLog(t)
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	const bad = "pa'ss; DROP USER root; --"
	for _, c := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{"generate_password": true}, "name"},
		{map[string]any{"name": "root", "generate_password": true}, "name"},
		{map[string]any{"name": "app'@'%", "generate_password": true}, "name"},
		{map[string]any{"name": "app", "host": "%", "generate_password": true}, "host"},
		{map[string]any{"name": "app", "host": "10.0.0.%", "generate_password": true}, "host"},
		{map[string]any{"name": "app"}, "password"},
		{map[string]any{"name": "app", "password": "long-enough-pw", "generate_password": true}, "password"},
		{map[string]any{"name": "app", "password": "short"}, "password"},
		{map[string]any{"name": "app", "password": bad}, "password"},
		{map[string]any{"name": "app", "password": "pässwörd-long"}, "password"},
		{map[string]any{"name": "app", "password": strings.Repeat("x", 129)}, "password"},
		{map[string]any{"name": "app", "generate_password": true, "grants": []any{map[string]any{"database_id": 999, "privileges": "all"}}}, "grants[0].database_id"},
		{map[string]any{"name": "app", "generate_password": true, "grants": []any{map[string]any{"database_id": db["id"], "privileges": "SUPER"}}}, "grants[0].privileges"},
		{map[string]any{"name": "app", "generate_password": true, "grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"},
			map[string]any{"database_id": db["id"], "privileges": "read_only"}}}, "grants[1].database_id"},
	} {
		code, out := de.req(t, "POST", "/api/v1/db-users", c.body)
		if ec, _, f := errOf(out); code != 422 || ec != "validation_failed" || f[c.field] == "" {
			t.Errorf("%v: %d %v", c.body, code, out)
		}
		if strings.Contains(fmt.Sprint(out), bad) {
			t.Error("password echoed")
		}
	}
	if len(de.h.calls) != 0 {
		t.Fatal(de.h.calls)
	}
	if strings.Contains(logs.String(), bad) {
		t.Fatal("password logged")
	}
}

// User created but a grant failed: the user is dropped again, nothing stored.
func TestDBUserGrantFailureCompensates(t *testing.T) {
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	de.h.fail[rpc.ActionDBGrantSet] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "db client failed: ERROR 1044 (42000)"}
	code, out := de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "app", "password": "long-enough-pw",
		"grants": []any{map[string]any{"database_id": db["id"], "privileges": "read_write"}}})
	if c, msg, _ := errOf(out); code != 502 || c != "db_failed" || strings.Contains(msg, "ERROR") {
		t.Fatalf("%d %v", code, out)
	}
	if want := []string{rpc.ActionDBUserCreate, rpc.ActionDBGrantSet, rpc.ActionDBUserDrop}; !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
	if _, out := de.req(t, "GET", "/api/v1/db-users", nil); out["meta"].(map[string]any)["total"] != 0.0 {
		t.Fatal("user stored")
	}
	// already on the server (not in the registry): 409, nothing to compensate
	de.h.fail = map[string]error{rpc.ActionDBUserCreate: &rpc.Error{Code: rpc.CodeDBExists, Message: "already exists"}}
	code, out = de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "app", "password": "long-enough-pw"})
	if c, _, f := errOf(out); code != 409 || c != "conflict" || f["name"] == "" || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBUserCreate}) {
		t.Fatalf("%d %v %v", code, out, de.h.calls)
	}
}

func TestDBUserPassword(t *testing.T) {
	logs := captureLog(t)
	de := newDBEnv(t)
	u := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "host": "127.0.0.1", "password": "first-password"})
	if _, ok := u["password"]; ok {
		t.Fatal("chosen password echoed")
	}
	url := "/api/v1/db-users/" + idOf(u) + "/password"
	de.x.stdin = nil
	code, out := de.req(t, "POST", url, map[string]any{"password": "second-password"})
	if _, ok := out["data"].(map[string]any)["password"]; code != 200 || ok {
		t.Fatalf("%d %v", code, out)
	}
	if de.x.stdin[0] != "ALTER USER 'app'@'127.0.0.1' IDENTIFIED BY 'second-password';\n" {
		t.Fatalf("%q", de.x.stdin)
	}
	code, out = de.req(t, "POST", url, map[string]any{"generate_password": true})
	pw, _ := out["data"].(map[string]any)["password"].(string)
	if code != 200 || len(pw) != 26 {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := de.req(t, "POST", url, map[string]any{}); code != 422 {
		t.Fatalf("%d %v", code, out)
	}
	de.h.fail[rpc.ActionDBUserSetPassword] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "db client failed: ERROR 1396 (HY000)"}
	if code, _ := de.req(t, "POST", url, map[string]any{"password": "third-password"}); code != 502 {
		t.Fatal(code)
	}
	for _, p := range []string{"first-password", "second-password", "third-password", pw} {
		if strings.Contains(logs.String(), p) {
			t.Fatalf("password %q logged", p)
		}
	}
}

func TestDBUserGrantsReplace(t *testing.T) {
	de := newDBEnv(t)
	a := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop_a"})
	b := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop_b"})
	u := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true,
		"grants": []any{map[string]any{"database_id": a["id"], "privileges": "read_only"}}})
	url := "/api/v1/db-users/" + idOf(u) + "/grants"

	de.x.stdin = nil
	code, out := de.req(t, "PUT", url, map[string]any{"grants": []any{map[string]any{"database_id": b["id"], "privileges": "all"}}})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	g := out["data"].(map[string]any)["grants"].([]any)
	if len(g) != 1 || g[0].(map[string]any)["database"] != "shop_b" || g[0].(map[string]any)["privileges"] != "all" {
		t.Fatal(out)
	}
	if !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBGrantSet, rpc.ActionDBGrantRevoke}) {
		t.Fatal(de.h.calls)
	}
	// '_' is escaped so the grant cannot match other databases
	if all := strings.Join(de.x.stdin, ""); !strings.Contains(all, "GRANT ALL PRIVILEGES ON `shop\\_b`.* TO 'app'@'localhost';") ||
		!strings.HasPrefix(de.x.stdin[len(de.x.stdin)-2], "REVOKE ALL PRIVILEGES ON `shop\\_a`.* FROM 'app'@'localhost';") ||
		!strings.HasPrefix(de.x.stdin[len(de.x.stdin)-1], "REVOKE GRANT OPTION ON `shop\\_a`.* FROM 'app'@'localhost';") {
		t.Fatalf("%q", de.x.stdin)
	}
	// unchanged grants make no calls
	if code, _ := de.req(t, "PUT", url, map[string]any{"grants": []any{map[string]any{"database_id": b["id"], "privileges": "all"}}}); code != 200 || len(de.h.calls) != 0 {
		t.Fatal(code, de.h.calls)
	}

	// failure part-way: the changed grants are restored, the registry is unchanged
	de.h.fail[rpc.ActionDBGrantRevoke] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	code, out = de.req(t, "PUT", url, map[string]any{"grants": []any{map[string]any{"database_id": a["id"], "privileges": "read_write"}}})
	if code != 502 {
		t.Fatalf("%d %v", code, out)
	}
	// set a; revoke b fails; undo: b back to all, then a revoked (it had no grant)
	want := []string{rpc.ActionDBGrantSet, rpc.ActionDBGrantRevoke, rpc.ActionDBGrantSet, rpc.ActionDBGrantRevoke}
	if !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
	_, out = de.req(t, "GET", "/api/v1/db-users/"+idOf(u), nil)
	if g := out["data"].(map[string]any)["grants"].([]any); len(g) != 1 || g[0].(map[string]any)["database"] != "shop_b" {
		t.Fatal(out)
	}
}

// Dropping a database revokes its grants first: DROP DATABASE keeps them and
// a later database with the same name would inherit them.
func TestDeleteDatabaseRevokesGrants(t *testing.T) {
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	u := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true,
		"grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"}}})

	de.h.fail[rpc.ActionDBDrop] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	if code, _ := de.req(t, "DELETE", "/api/v1/databases/"+idOf(db)+"?confirm=shop", nil); code != 502 {
		t.Fatal(code)
	}
	if want := []string{rpc.ActionDBGrantRevoke, rpc.ActionDBDrop, rpc.ActionDBGrantSet}; !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
	delete(de.h.fail, rpc.ActionDBDrop)
	if code, _ := de.req(t, "DELETE", "/api/v1/databases/"+idOf(db)+"?confirm=shop", nil); code != 200 {
		t.Fatal(code)
	}
	if want := []string{rpc.ActionDBGrantRevoke, rpc.ActionDBDrop}; !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
	_, out := de.req(t, "GET", "/api/v1/db-users/"+idOf(u), nil)
	if g := out["data"].(map[string]any)["grants"].([]any); len(g) != 0 {
		t.Fatal(out)
	}
	if code, _ := de.req(t, "DELETE", "/api/v1/db-users/"+idOf(u), nil); code != 200 || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBUserDrop}) {
		t.Fatal(code, de.h.calls)
	}
	if code, _ := de.req(t, "GET", "/api/v1/db-users/"+idOf(u), nil); code != 404 {
		t.Fatal(code)
	}
}

func TestDBListQuery(t *testing.T) {
	de := newDBEnv(t)
	var ids []any
	for i := 0; i < 23; i++ {
		d := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": fmt.Sprintf("db%02d", i)})
		ids = append(ids, d["id"])
	}
	de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "dbxyz", "charset": "latin1"})
	de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "alice", "generate_password": true,
		"grants": []any{map[string]any{"database_id": ids[3], "privileges": "all"}, map[string]any{"database_id": ids[5], "privileges": "read_only"}}})
	de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "bob", "host": "127.0.0.1", "generate_password": true})

	names := func(out map[string]any) []string {
		var n []string
		for _, x := range out["data"].([]any) {
			n = append(n, x.(map[string]any)["name"].(string))
		}
		return n
	}
	_, out := de.req(t, "GET", "/api/v1/databases?page=2&per_page=10", nil)
	m := out["meta"].(map[string]any)
	if n := names(out); len(n) != 10 || n[0] != "db10" || m["total"] != 24.0 || m["total_pages"] != 3.0 {
		t.Fatal(n, m)
	}
	if _, out := de.req(t, "GET", "/api/v1/databases?sort=-name&per_page=1", nil); names(out)[0] != "dbxyz" {
		t.Fatal(out)
	}
	if _, out := de.req(t, "GET", "/api/v1/databases?q=db1", nil); len(names(out)) != 10 {
		t.Fatal(names(out))
	}
	// '_' in q is literal, not a LIKE wildcard
	if _, out := de.req(t, "GET", "/api/v1/databases?q=db_", nil); len(names(out)) != 0 {
		t.Fatal(names(out))
	}
	if _, out := de.req(t, "GET", "/api/v1/databases?filter[charset]=latin1", nil); !reflect.DeepEqual(names(out), []string{"dbxyz"}) {
		t.Fatal(names(out))
	}
	if _, out := de.req(t, "GET", "/api/v1/databases?filter[user_id]=1", nil); !reflect.DeepEqual(names(out), []string{"db03", "db05"}) {
		t.Fatal(names(out))
	}
	if code, out := de.req(t, "GET", "/api/v1/databases?sort=password", nil); code != 422 {
		t.Fatal(code, out)
	}
	if _, out := de.req(t, "GET", "/api/v1/db-users?filter[host]=127.0.0.1", nil); !reflect.DeepEqual(names(out), []string{"bob"}) {
		t.Fatal(names(out))
	}
	if _, out := de.req(t, "GET", fmt.Sprintf("/api/v1/db-users?filter[database_id]=%v", ids[5]), nil); !reflect.DeepEqual(names(out), []string{"alice"}) {
		t.Fatal(names(out))
	}
	if _, out := de.req(t, "GET", "/api/v1/db-users?sort=-name&q=o", nil); !reflect.DeepEqual(names(out), []string{"bob"}) {
		t.Fatal(names(out))
	}
	if code, _ := de.req(t, "GET", "/api/v1/db-users?per_page=101", nil); code != 422 {
		t.Fatal(code)
	}
}

// breakWrites makes every write matching event ("INSERT ON databases",
// "UPDATE OF snippets ON sites") fail inside the registry, so the step after
// a helper call fails without touching the helper fake.
func (se *siteEnv) breakWrites(t *testing.T, event string) {
	t.Helper()
	conn, err := store.Open(se.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("CREATE TRIGGER break_writes BEFORE " + event + " BEGIN SELECT RAISE(ABORT, 'registry write refused'); END"); err != nil {
		t.Fatal(err)
	}
}

// grantUsers records the user of every grant_set/grant_revoke call, in order.
func (de *dbEnv) grantUsers() *[]string {
	var seen []string
	de.h.on = func(action string, args any) (any, bool) {
		switch a := args.(type) {
		case rpc.DBGrantArgs:
			seen = append(seen, action+":"+a.User)
		case rpc.DBGrantRef:
			seen = append(seen, action+":"+a.User)
		}
		return nil, false
	}
	return &seen
}

// A database whose grants were revoked but whose drop failed gets every grant
// back, last revoked first.
func TestDeleteDatabaseDropFailureRestoresAllGrantsInReverse(t *testing.T) {
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	for _, n := range []string{"app1", "app2"} {
		de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": n, "generate_password": true,
			"grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"}}})
	}
	seen := de.grantUsers()
	de.h.fail[rpc.ActionDBDrop] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	if code, _ := de.req(t, "DELETE", "/api/v1/databases/"+idOf(db)+"?confirm=shop", nil); code != 502 {
		t.Fatal(code)
	}
	if got := strings.Join(*seen, " "); got != rpc.ActionDBGrantRevoke+":app1 "+rpc.ActionDBGrantRevoke+":app2 "+
		rpc.ActionDBGrantSet+":app2 "+rpc.ActionDBGrantSet+":app1" {
		t.Fatal(got)
	}
	if _, out := de.req(t, "GET", "/api/v1/databases/"+idOf(db), nil); len(out["data"].(map[string]any)["grants"].([]any)) != 2 {
		t.Fatalf("registry grants lost: %v", out)
	}
}

// A revoke that fails part-way is itself restored, as well as the revokes
// that went through.
func TestDeleteDatabaseRevokeFailureRestoresAttempted(t *testing.T) {
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	for _, n := range []string{"app1", "app2"} {
		de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": n, "generate_password": true,
			"grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"}}})
	}
	seen := de.grantUsers()
	inner := de.h.on
	de.h.on = func(action string, args any) (any, bool) { // the second revoke fails
		if r, ok := inner(action, args); ok {
			return r, ok
		}
		if action == rpc.ActionDBGrantRevoke {
			de.h.fail[action] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
		}
		return nil, false
	}
	if code, _ := de.req(t, "DELETE", "/api/v1/databases/"+idOf(db)+"?confirm=shop", nil); code != 502 {
		t.Fatal(code)
	}
	if got := strings.Join(*seen, " "); got != rpc.ActionDBGrantRevoke+":app1 "+rpc.ActionDBGrantSet+":app2 "+rpc.ActionDBGrantSet+":app1" { // the failing revoke is not recorded by the fake's hook
		t.Fatal(got)
	}
	if want := []string{rpc.ActionDBGrantRevoke, rpc.ActionDBGrantRevoke, rpc.ActionDBGrantSet, rpc.ActionDBGrantSet}; !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
	if code, _ := de.req(t, "GET", "/api/v1/databases/"+idOf(db), nil); code != 200 {
		t.Fatal("database row lost")
	}
}

// The server database was created but the registry insert failed: it is
// dropped again.
func TestCreateDatabaseInsertFailureDropsIt(t *testing.T) {
	de := newDBEnv(t)
	de.breakWrites(t, "INSERT ON databases")
	if code, _ := de.req(t, "POST", "/api/v1/databases", map[string]any{"name": "shop"}); code != 500 {
		t.Fatal(code)
	}
	if want := []string{rpc.ActionDBCreate, rpc.ActionDBDrop}; !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
}

// User and grants were created on the server but the registry insert failed:
// the user (and with it the grants) is dropped.
func TestCreateUserInsertFailureDropsIt(t *testing.T) {
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	de.h.calls = nil
	de.breakWrites(t, "INSERT ON db_users")
	if code, _ := de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true,
		"grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"}}}); code != 500 {
		t.Fatal(code)
	}
	if want := []string{rpc.ActionDBUserCreate, rpc.ActionDBGrantSet, rpc.ActionDBUserDrop}; !reflect.DeepEqual(de.h.calls, want) {
		t.Fatal(de.h.calls)
	}
}

// The registry insert failed and the compensating drop failed too: the
// database stays on the server, and the user is told the rollback did not
// finish (status and code are unchanged).
func TestCreateDatabaseUnfinishedRollbackIsReported(t *testing.T) {
	de := newDBEnv(t)
	de.breakWrites(t, "INSERT ON databases")
	de.h.fail[rpc.ActionDBDrop] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	code, out := de.req(t, "POST", "/api/v1/databases", map[string]any{"name": "shop"})
	c, msg, _ := errOf(out)
	if code != 500 || c != "internal" || !strings.Contains(msg, "rollback did not finish") || !strings.Contains(msg, "shop") {
		t.Fatalf("%d %v", code, out)
	}
}

// Dropping the database failed and so did restoring a grant: the 502 stays a
// 502 db_failed and says which grant was not restored.
func TestDeleteDatabaseUnfinishedRollbackIsReported(t *testing.T) {
	de := newDBEnv(t)
	db := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop"})
	de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app1", "generate_password": true,
		"grants": []any{map[string]any{"database_id": db["id"], "privileges": "all"}}})
	de.h.fail[rpc.ActionDBDrop] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	de.h.fail[rpc.ActionDBGrantSet] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	code, out := de.req(t, "DELETE", "/api/v1/databases/"+idOf(db)+"?confirm=shop", nil)
	c, msg, _ := errOf(out)
	if code != 502 || c != "db_failed" || !strings.Contains(msg, "rollback did not finish") || !strings.Contains(msg, "app1") {
		t.Fatalf("%d %v", code, out)
	}
}

// The registry insert failed and dropping the user failed too.
func TestCreateUserUnfinishedRollbackIsReported(t *testing.T) {
	de := newDBEnv(t)
	de.breakWrites(t, "INSERT ON db_users")
	de.h.fail[rpc.ActionDBUserDrop] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	code, out := de.req(t, "POST", "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true})
	c, msg, _ := errOf(out)
	if code != 500 || c != "internal" || !strings.Contains(msg, "rollback did not finish") || !strings.Contains(msg, "app@localhost") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestRemoteDBUserGrant(t *testing.T) {
	de := newDBEnv(t)
	database := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "remote_db"})
	user := de.mustCreate(t, "/api/v1/db-users", map[string]any{
		"name": "remote_app", "host": "2001:db8::42", "generate_password": true,
		"grants": []any{map[string]any{"database_id": database["id"], "privileges": "all"}},
	})
	password := user["password"].(string)
	if user["host"] != "2001:db8::42" ||
		!strings.ContainsAny(password, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") ||
		!strings.ContainsAny(password, "abcdefghijklmnopqrstuvwxyz") ||
		!strings.ContainsAny(password, "0123456789") ||
		!strings.ContainsAny(password, "!#$&*+~-") {
		t.Fatal("remote account or generated password did not meet requirements")
	}
	if !strings.Contains(strings.Join(de.x.stdin, ""), "TO 'remote_app'@'2001:db8::42';") {
		t.Fatal("grant did not target the remote account")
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
		{&databases.Error{Kind: databases.ErrNotInstalled}, 409, "db_not_installed", "no database server is installed", nil},
		{&databases.Error{Kind: databases.ErrNotFound, What: "database user"}, 404, "not_found", "database user not found", nil},
		{&databases.Error{Kind: databases.ErrInvalid, Fields: []databases.FieldError{{Field: "confirm", Message: "must equal the database name"}}}, 422, "validation_failed", "validation failed", []field{{"confirm", "must equal the database name"}}},
		{&databases.Error{Kind: databases.ErrExists, Fields: []databases.FieldError{{Field: "name", Message: "already exists"}}}, 409, "conflict", "the name already exists", []field{{"name", "already exists"}}},
		{&databases.Error{Kind: databases.ErrPendingDeletion}, 409, "conflict", "A database or account involved in this change has a pending deletion. Retry that deletion or sync the database registry.", nil},
		{&databases.Error{Kind: databases.ErrDropUnconfirmed}, 502, "helper_failed", "The database server did not confirm the drop. Retry deletion or sync the database registry to check its status.", nil},
		{&databases.Error{Kind: databases.ErrDropUnverified}, 409, "conflict", "The panel cannot confirm the drop. Check the object on the database server before continuing.", nil},
		{&databases.Error{Kind: databases.ErrAdoptNotSaved}, 500, "internal", "Ownership was recorded, but the panel could not save the registry entry. Retry adoption or sync the database registry.", nil},
		{&databases.Error{Kind: databases.ErrDeleteNotSaved}, 500, "internal", "The drop succeeded, but the panel could not save the change. Retry deletion or sync the database registry.", nil},
		{&databases.Error{Kind: databases.ErrHelper, Cause: &rpc.Error{Code: rpc.CodeDBFailed}}, 502, "db_failed", "the database server rejected the operation", nil},
		{&databases.Error{Kind: databases.ErrHelper, Cause: errors.New("dial")}, 502, "helper_unavailable", "the privileged helper is unavailable", nil},
		{&databases.Error{Kind: databases.ErrHelper, Cause: &rpc.Error{Code: rpc.CodeDBFailed}, Note: " The rollback did not finish; not undone: grant x. The panel's record and the server may disagree."}, 502, "db_failed",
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
}
