package server

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

const liveSQLOut = "D\tinformation_schema\tutf8\tutf8_general_ci\nD\tmysql\tlatin1\tlatin1_swedish_ci\n" +
	"D\tshop_db\tutf8mb4\tutf8mb4_bin\nD\twordpress\tutf8mb4\tutf8mb4_unicode_ci\n" +
	"U\t'wp'@'localhost'\t\t\nU\t'mysql'@'localhost'\t\t\n" +
	"G\t'wp'@'localhost'\twordpress\tSELECT\nG\t'wp'@'localhost'\twordpress\tSHOW VIEW\n"

func TestDBLive(t *testing.T) {
	de := newDBEnv(t)
	de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop_db"})
	de.h.calls, de.x.out = nil, liveSQLOut
	code, out := de.req(t, "GET", "/api/v1/db-server/live", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	d := out["data"].(map[string]any)
	flags := map[string]string{}
	for _, x := range d["databases"].([]any) {
		m := x.(map[string]any)
		flags[m["name"].(string)] = fmt.Sprint(m["registered"], m["adoptable"])
	}
	want := map[string]string{"information_schema": "false false", "mysql": "false false", "shop_db": "true false", "wordpress": "false true"}
	if !reflect.DeepEqual(flags, want) {
		t.Fatalf("%v", flags)
	}
	us := d["users"].([]any)
	if len(us) != 2 || us[0].(map[string]any)["adoptable"] != true || us[1].(map[string]any)["adoptable"] != false {
		t.Fatalf("%v", us)
	}
	if len(d["grants"].([]any)) != 1 || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("%v %v", d["grants"], de.h.calls)
	}
	for _, in := range de.x.stdin[1:] { // read-only
		if strings.Contains(in, "GRANT") || strings.Contains(in, "CREATE") || strings.Contains(in, "DROP") {
			t.Fatal(in)
		}
	}
}

func TestDBSyncRegistry(t *testing.T) {
	de := newDBEnv(t)
	shop := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop_db"})
	existing := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "wp", "generate_password": true,
		"grants": []any{map[string]any{"database_id": shop["id"], "privileges": "all"}}})
	owned := db.Owned{
		DBs:   []string{"shop_db", "wordpress", "stale_db", "mysql"},
		Users: []string{"wp@localhost", "wp@127.0.0.1", "stale@localhost", "invalid@%", "mysql@localhost"},
	}
	if err := db.SaveOwned(de.ownedFile, owned); err != nil {
		t.Fatal(err)
	}
	de.x.out = liveSQLOut + "D\texternal\tutf8mb4\tutf8mb4_bin\n" +
		"U\t'wp'@'127.0.0.1'\t\t\nU\t'invalid'@'%'\t\t\n" +
		"G\t'wp'@'127.0.0.1'\twordpress\tINSERT\n" +
		"G\t'wp'@'127.0.0.1'\tshop\\_db\tGRANT OPTION\n" +
		"G\t'wp'@'localhost'\tshop\\_db\tSELECT\n"
	if _, err := de.db.Exec(`CREATE TRIGGER reject_sync_grant BEFORE INSERT ON db_grants
		WHEN NEW.privileges = 'INSERT' BEGIN SELECT RAISE(ABORT, 'test grant failure'); END`); err != nil {
		t.Fatal(err)
	}
	if code, out := de.req(t, "POST", "/api/v1/db-server/sync", nil); code != 500 {
		t.Fatalf("sync with failed grant insert: %d %v", code, out)
	}
	var dbCount, userCount int
	if err := de.db.QueryRow(`SELECT (SELECT count(*) FROM databases), (SELECT count(*) FROM db_users)`).Scan(&dbCount, &userCount); err != nil ||
		dbCount != 1 || userCount != 1 {
		t.Fatalf("partial sync left %d databases and %d users: %v", dbCount, userCount, err)
	}
	if _, err := de.db.Exec(`DROP TRIGGER reject_sync_grant`); err != nil {
		t.Fatal(err)
	}
	var synced any
	for range 2 {
		code, out := de.req(t, "POST", "/api/v1/db-server/sync", nil)
		if code != 200 {
			t.Fatalf("sync: %d %v", code, out)
		}
		if !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBList}) {
			t.Fatalf("sync must only read live SQL objects: %v", de.h.calls)
		}
		got := out["data"].(map[string]any)
		flags := map[string]string{}
		for _, row := range got["databases"].([]any) {
			d := row.(map[string]any)
			flags[d["name"].(string)] = fmt.Sprint(d["registered"], d["adoptable"])
		}
		if flags["shop_db"] != "true false" || flags["wordpress"] != "true false" ||
			flags["external"] != "false true" || flags["mysql"] != "false false" {
			t.Fatalf("sync database flags = %v", flags)
		}
		for _, row := range got["users"].([]any) {
			u := row.(map[string]any)
			if u["user"] == "wp" && (u["registered"] != true || u["adoptable"] != false) {
				t.Fatalf("sync user flags = %v", u)
			}
		}
		synced = got
	}
	_, out := de.req(t, "GET", "/api/v1/databases", nil)
	databases := out["data"].([]any)
	if len(databases) != 2 || databases[1].(map[string]any)["name"] != "wordpress" {
		t.Fatalf("databases = %v", databases)
	}
	_, out = de.req(t, "GET", "/api/v1/db-users", nil)
	users := out["data"].([]any)
	if len(users) != 2 {
		t.Fatalf("users = %v", users)
	}
	for _, row := range users {
		u := row.(map[string]any)
		g := u["grants"].([]any)
		if u["host"] == "localhost" {
			if u["id"] != existing["id"] || len(g) != 2 ||
				g[0].(map[string]any)["privileges"] != "all" || g[1].(map[string]any)["privileges"] != "read_only" {
				t.Fatalf("existing account = %v", u)
			}
		} else if u["host"] != "127.0.0.1" || len(g) != 1 || g[0].(map[string]any)["privileges"] != "INSERT" {
			t.Fatalf("synced account = %v", u)
		}
	}
	_, out = de.req(t, "GET", "/api/v1/db-server/live", nil)
	if !reflect.DeepEqual(synced, out["data"]) {
		t.Fatalf("sync inventory differs from read-only discovery: sync %v, discovery %v", synced, out["data"])
	}
	de.h.fail[rpc.ActionDBList] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "unavailable"}
	if code, out := de.req(t, "POST", "/api/v1/db-server/sync", nil); code != 502 {
		t.Fatalf("failed sync: %d %v", code, out)
	}
	if code, out := de.req(t, "GET", "/api/v1/db-users", nil); code != 200 || len(out["data"].([]any)) != 2 {
		t.Fatalf("registry after failed sync: %d %v", code, out)
	}
}

func TestDBAdopt(t *testing.T) {
	de := newDBEnv(t)
	de.x.out = liveSQLOut
	w := de.mustCreate(t, "/api/v1/db-server/adopt", map[string]any{"type": "database", "name": "wordpress"})
	if w["name"] != "wordpress" || w["collation"] != "utf8mb4_unicode_ci" {
		t.Fatalf("%v", w)
	}
	u := de.mustCreate(t, "/api/v1/db-server/adopt", map[string]any{"type": "user", "name": "wp"})
	if u["host"] != "localhost" {
		t.Fatalf("%v", u)
	}
	// the live grant (SELECT, SHOW VIEW) was imported as read_only
	g := u["grants"].([]any)
	if len(g) != 1 || g[0].(map[string]any)["database"] != "wordpress" || g[0].(map[string]any)["privileges"] != "read_only" {
		t.Fatalf("%v", u["grants"])
	}
	// adopted objects are manageable and show up as registered
	de.x.stdin = nil
	if code, out := de.req(t, "PUT", "/api/v1/db-users/"+idOf(u)+"/grants", map[string]any{"grants": []any{
		map[string]any{"database_id": w["id"], "privileges": "insert, select"}}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if !strings.Contains(strings.Join(de.x.stdin, ""), "GRANT SELECT, INSERT ON `wordpress`.* TO 'wp'@'localhost';") {
		t.Fatalf("%q", de.x.stdin)
	}
	// again: conflict, no helper call
	de.h.calls = nil
	code, out := de.req(t, "POST", "/api/v1/db-server/adopt", map[string]any{"type": "database", "name": "wordpress"})
	if c, _, _ := errOf(out); code != 409 || c != "conflict" || len(de.h.calls) != 0 {
		t.Fatalf("%d %v %v", code, out, de.h.calls)
	}
}

func TestDBAdoptRetriesAfterRegistryGrantFailure(t *testing.T) {
	de := newDBEnv(t)
	de.x.out = liveSQLOut + "U\t'wp'@'127.0.0.1'\t\t\nG\t'wp'@'127.0.0.1'\twordpress\tINSERT\n"
	const url = "/api/v1/db-server/adopt"
	de.mustCreate(t, url, map[string]any{"type": "database", "name": "wordpress"})
	local := de.mustCreate(t, url, map[string]any{"type": "user", "name": "wp", "host": "localhost"})
	other := map[string]any{"type": "user", "name": "wp", "host": "127.0.0.1"}
	if _, err := de.db.Exec(`CREATE TRIGGER reject_adopt_grant BEFORE INSERT ON db_grants
		WHEN NEW.privileges = 'INSERT' BEGIN SELECT RAISE(ABORT, 'test grant failure'); END`); err != nil {
		t.Fatal(err)
	}
	if code, out := de.req(t, "POST", url, other); code != 500 {
		t.Fatalf("adoption with failed grant write: %d %v", code, out)
	} else if _, message, _ := errOf(out); !strings.Contains(message, "Retry adoption or sync") {
		t.Fatalf("missing recovery guidance: %v", out)
	}
	if code, out := de.req(t, "GET", "/api/v1/db-users", nil); code != 200 {
		t.Fatalf("list accounts after failed adoption: %d %v", code, out)
	} else if users := out["data"].([]any); len(users) != 1 || idOf(users[0].(map[string]any)) != idOf(local) {
		t.Fatalf("failed adoption left partial registry data: %v", users)
	}
	owned, err := db.LoadOwned(de.ownedFile)
	if err != nil || !slices.Equal(owned.Users, []string{"wp@localhost", "wp@127.0.0.1"}) {
		t.Fatalf("expected both ownership claims: %v %v", owned.Users, err)
	}
	if _, err := de.db.Exec(`DROP TRIGGER reject_adopt_grant`); err != nil {
		t.Fatal(err)
	}
	adopted := de.mustCreate(t, url, other)
	grants := adopted["grants"].([]any)
	if adopted["host"] != "127.0.0.1" || len(grants) != 1 || grants[0].(map[string]any)["privileges"] != "INSERT" {
		t.Fatalf("retried adoption: %v", adopted)
	}
	if code, out := de.req(t, "GET", "/api/v1/db-users/"+idOf(local), nil); code != 200 {
		t.Fatalf("get localhost account: %d %v", code, out)
	} else if grants := out["data"].(map[string]any)["grants"].([]any); len(grants) != 1 || grants[0].(map[string]any)["privileges"] != "read_only" {
		t.Fatalf("localhost grants changed: %v", grants)
	}
}

func TestDBAdoptRefusals(t *testing.T) {
	de := newDBEnv(t)
	de.x.out = liveSQLOut
	for _, b := range []map[string]any{
		{"type": "database", "name": "mysql"}, {"type": "database", "name": "information_schema"},
		{"type": "database", "name": "sys"}, {"type": "database", "name": "performance_schema"},
		{"type": "database", "name": "test_x"}, {"type": "database", "name": "Bad`Name"},
		{"type": "user", "name": "mysql"}, {"type": "user", "name": "wp", "host": "%"},
		{"type": "thing", "name": "x"}, {"type": "database"}, {"type": "database", "name": "x", "host": "10.0.0.%"},
	} {
		code, out := de.req(t, "POST", "/api/v1/db-server/adopt", b)
		if c, _, _ := errOf(out); code != 422 || c != "validation_failed" {
			t.Errorf("%v: %d %v", b, code, out)
		}
	}
	if len(de.h.calls) != 0 {
		t.Fatalf("refused adopt reached the helper: %v", de.h.calls)
	}
	// valid but absent on the server: 404, nothing registered
	if code, _ := de.req(t, "POST", "/api/v1/db-server/adopt", map[string]any{"type": "database", "name": "ghost"}); code != 404 {
		t.Fatal(code)
	}
	if _, out := de.req(t, "GET", "/api/v1/databases", nil); len(out["data"].([]any)) != 0 {
		t.Fatal(out)
	}
	// A refused ownership claim leaves no registry row.
	de.h.fail[rpc.ActionDBAdopt] = &rpc.Error{Code: rpc.CodeDBFailed, Message: "x"}
	if code, _ := de.req(t, "POST", "/api/v1/db-server/adopt", map[string]any{"type": "database", "name": "wordpress"}); code != 502 {
		t.Fatal(code)
	}
	if _, out := de.req(t, "GET", "/api/v1/databases", nil); len(out["data"].([]any)) != 0 {
		t.Fatal(out)
	}
}

func TestDBCustomPrivileges(t *testing.T) {
	de := newDBEnv(t)
	a := de.mustCreate(t, "/api/v1/databases", map[string]any{"name": "shop_a"})
	u := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true,
		"grants": []any{map[string]any{"database_id": a["id"], "privileges": "read_only"}}})
	url := "/api/v1/db-users/" + idOf(u) + "/grants"
	put := func(p string) (int, map[string]any) {
		return de.req(t, "PUT", url, map[string]any{"grants": []any{map[string]any{"database_id": a["id"], "privileges": p}}})
	}
	de.x.stdin = nil
	code, out := put("update, select ,select")
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	g := out["data"].(map[string]any)["grants"].([]any)[0].(map[string]any)
	if g["privileges"] != "SELECT, UPDATE" ||
		!strings.Contains(strings.Join(de.x.stdin, ""), "GRANT SELECT, UPDATE ON `shop\\_a`.* TO 'app'@'localhost';") {
		t.Fatalf("%v %q", g, de.x.stdin)
	}
	// the stored canonical form is sent back unchanged, so it is a no-op
	de.h.calls = nil
	if code, _ := put("SELECT, UPDATE"); code != 200 || len(de.h.calls) != 0 {
		t.Fatal(code, de.h.calls)
	}
	// presets still work
	if code, out := put("all"); code != 200 || out["data"].(map[string]any)["grants"].([]any)[0].(map[string]any)["privileges"] != "all" {
		t.Fatal(code, out)
	}
	de.h.calls = nil
	for _, p := range []string{"", "ALL PRIVILEGES", "SELECT, GRANT OPTION", "SELECT, FILE", "SUPER", "SELECT;DROP USER x", "read_only,SELECT", "DROP DATABASE"} {
		if code, out := put(p); code != 422 {
			t.Errorf("%q: %d %v", p, code, out)
		}
	}
	if len(de.h.calls) != 0 {
		t.Fatal(de.h.calls)
	}
	_, out = de.req(t, "GET", "/api/v1/db-server", nil)
	if len(out["data"].(map[string]any)["privilege_list"].([]any)) != 18 {
		t.Fatal(out)
	}
}
