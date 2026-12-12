package server

import (
	"context"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

func TestRegistryDeleteRecoversAfterRowWriteFails(t *testing.T) {
	for _, tc := range []struct {
		table, route, confirm, action string
		body                          map[string]any
	}{
		{"databases", "/api/v1/databases", "?confirm=shop", rpc.ActionDBDrop, map[string]any{"name": "shop"}},
		{"db_users", "/api/v1/db-users", "", rpc.ActionDBUserDrop, map[string]any{"name": "app", "host": "127.0.0.1", "generate_password": true}},
	} {
		t.Run(tc.table, func(t *testing.T) {
			de := newDBEnv(t)
			first := de.mustCreate(t, tc.route, tc.body)
			path := tc.route + "/" + idOf(first)
			de.breakWrites(t, "DELETE ON "+tc.table)
			de.h.calls = nil
			if code, out := de.req(t, "DELETE", path+tc.confirm, nil); code != 500 {
				t.Fatalf("failed registry write: %d %v", code, out)
			} else if _, msg, _ := errOf(out); !strings.Contains(msg, "Retry deletion or sync") {
				t.Fatalf("missing recovery instructions: %v", out)
			}
			if !reflect.DeepEqual(de.h.calls, []string{tc.action}) {
				t.Fatalf("unexpected helper calls: %v", de.h.calls)
			}
			if _, err := de.db.Exec(`DROP TRIGGER break_writes`); err != nil {
				t.Fatal(err)
			}
			de.h.calls = nil
			if code, out := de.req(t, "DELETE", path+tc.confirm, nil); code != 200 || len(de.h.calls) != 0 {
				t.Fatalf("retry must only clean up SQLite: %d %v %v", code, out, de.h.calls)
			}
			recreated := de.mustCreate(t, tc.route, tc.body)
			if idOf(recreated) == idOf(first) {
				t.Fatalf("recreated object got the deleted object's panel ID: %v", recreated)
			}
			de.h.calls = nil
			if code, out := de.req(t, "DELETE", path+tc.confirm, nil); code != 404 || len(de.h.calls) != 0 {
				t.Fatalf("stale request touched the replacement: %d %v %v", code, out, de.h.calls)
			}
		})
	}
}

func TestRegistrySyncRecoversAfterLostDropReply(t *testing.T) {
	de := newDBEnv(t)
	const users = "/api/v1/db-users"
	localhost := de.mustCreate(t, users, map[string]any{"name": "app", "generate_password": true})
	otherHost := de.mustCreate(t, users, map[string]any{"name": "app", "host": "127.0.0.1", "generate_password": true})
	droppedPath := users + "/" + idOf(localhost)
	de.h.after = func(action string) error {
		if action == rpc.ActionDBUserDrop {
			return io.EOF
		}
		return nil
	}
	if code, out := de.req(t, "DELETE", droppedPath, nil); code != 502 {
		t.Fatalf("lost drop reply: %d %v", code, out)
	}
	de.h.after = nil
	de.h.calls = nil
	// The first account has been recreated outside meow. The other host
	// still belongs to the registry and must stay separate.
	de.x.out = "U\t'app'@'localhost'\t\t\nU\t'app'@'127.0.0.1'\t\t\n"
	if code, out := de.req(t, "POST", "/api/v1/db-server/sync", nil); code != 200 {
		t.Fatalf("sync: %d %v", code, out)
	} else if got := out["data"].(map[string]any)["users"]; !reflect.DeepEqual(got, []any{
		map[string]any{"user": "app", "host": "localhost", "registered": false, "adoptable": true},
		map[string]any{"user": "app", "host": "127.0.0.1", "registered": true, "adoptable": false},
	}) {
		t.Fatalf("live account registration: %v", got)
	}
	if !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("sync issued a destructive helper call: %v", de.h.calls)
	}
	if code, out := de.req(t, "GET", droppedPath, nil); code != 404 {
		t.Fatalf("stale row remains: %d %v", code, out)
	}
	if code, out := de.req(t, "GET", users+"/"+idOf(otherHost), nil); code != 200 {
		t.Fatalf("other host was removed: %d %v", code, out)
	}
}

func TestRegistrySyncFinishesConfirmedDeleteBeforeImportingReplacement(t *testing.T) {
	de := newDBEnv(t)
	const databases = "/api/v1/databases"
	first := de.mustCreate(t, databases, map[string]any{"name": "shop"})
	oldPath := databases + "/" + idOf(first)
	de.breakWrites(t, "DELETE ON databases")
	if code, out := de.req(t, "DELETE", oldPath+"?confirm=shop", nil); code != 500 {
		t.Fatalf("failed registry write: %d %v", code, out)
	}
	if _, err := de.db.Exec(`DROP TRIGGER break_writes`); err != nil {
		t.Fatal(err)
	}
	// A subsequent CLI creation claims the same name before the panel
	// receives a retry. Sync can register it under a fresh identity.
	if err := db.SaveOwned(de.ownedFile, db.Owned{DBs: []string{"shop"}, Users: []string{}}); err != nil {
		t.Fatal(err)
	}
	de.x.out = "D\tshop\tutf8mb4\tutf8mb4_bin\n"
	de.h.calls = nil
	if code, out := de.req(t, "POST", "/api/v1/db-server/sync", nil); code != 200 || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("sync must leave the replacement alone: %d %v %v", code, out, de.h.calls)
	}
	de.h.calls = nil
	if code, out := de.req(t, "DELETE", oldPath+"?confirm=shop", nil); code != 404 || len(de.h.calls) != 0 {
		t.Fatalf("stale delete reached the replacement: %d %v %v", code, out, de.h.calls)
	}
	if code, out := de.req(t, "GET", databases, nil); code != 200 {
		t.Fatalf("list after sync: %d %v", code, out)
	} else if rows := out["data"].([]any); len(rows) != 1 || rows[0].(map[string]any)["collation"] != "utf8mb4_bin" {
		t.Fatalf("wrong registry state after importing replacement: %v", out)
	}
}

func TestRegistryDeleteDoesNotReplayUnconfirmedDrop(t *testing.T) {
	de := newDBEnv(t)
	account := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true})
	path := "/api/v1/db-users/" + idOf(account)
	de.h.fail[rpc.ActionDBUserDrop] = &rpc.Error{Code: rpc.CodeDBDropUnknown, Message: "lost DB connection"}
	if code, out := de.req(t, "DELETE", path, nil); code != 502 {
		t.Fatalf("unconfirmed drop: %d %v", code, out)
	}
	delete(de.h.fail, rpc.ActionDBUserDrop)
	de.h.calls = nil
	// The listing of live accounts is empty, but the ledger still claims
	// this identity. Absence from the live list alone proves nothing.
	if code, out := de.req(t, "DELETE", path, nil); code != 409 || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("retry might have touched a live object: %d %v %v", code, out, de.h.calls)
	}
	de.h.calls = nil
	if code, out := de.req(t, "POST", path+"/password", map[string]any{"generate_password": true}); code != 409 || len(de.h.calls) != 0 {
		t.Fatalf("password change reached an unresolved account: %d %v %v", code, out, de.h.calls)
	}
}

func TestRegistryDeleteRetriesWhenHelperWasNeverReached(t *testing.T) {
	de := newDBEnv(t)
	account := de.mustCreate(t, "/api/v1/db-users", map[string]any{"name": "app", "generate_password": true})
	path := "/api/v1/db-users/" + idOf(account)
	de.h.fail[rpc.ActionDBUserDrop] = &net.OpError{Op: "dial", Net: "unix", Err: io.EOF}
	if code, out := de.req(t, "DELETE", path, nil); code != 502 {
		t.Fatalf("helper dial failure: %d %v", code, out)
	} else if got, _, _ := errOf(out); got != "helper_unavailable" {
		t.Fatalf("wrong dial error: %v", out)
	}
	delete(de.h.fail, rpc.ActionDBUserDrop)
	de.h.calls = nil
	if code, out := de.req(t, "DELETE", path, nil); code != 200 || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBUserDrop}) {
		t.Fatalf("expected retry of undelivered drop: %d %v %v", code, out, de.h.calls)
	}
}

func TestRegistryPendingDeletionBlocksGrantChanges(t *testing.T) {
	de := newDBEnv(t)
	const (
		databases = "/api/v1/databases"
		users     = "/api/v1/db-users"
	)
	shop := de.mustCreate(t, databases, map[string]any{"name": "shop"})
	archive := de.mustCreate(t, databases, map[string]any{"name": "archive"})
	de.mustCreate(t, databases, map[string]any{"name": "reports"})
	shopGrants := []any{map[string]any{"database_id": shop["id"], "privileges": "all"}}
	shopApp := de.mustCreate(t, users, map[string]any{"name": "shop_app", "generate_password": true, "grants": shopGrants})
	archiveApp := de.mustCreate(t, users, map[string]any{"name": "archive_app", "generate_password": true,
		"grants": []any{map[string]any{"database_id": archive["id"], "privileges": "all"}}})
	observer := de.mustCreate(t, users, map[string]any{"name": "observer", "generate_password": true})
	shopAppPath, archiveAppPath := users+"/"+idOf(shopApp), users+"/"+idOf(archiveApp)

	unknown := &rpc.Error{Code: rpc.CodeDBDropUnknown, Message: "lost DB connection"}
	de.h.fail[rpc.ActionDBDrop] = unknown
	de.h.fail[rpc.ActionDBUserDrop] = unknown
	for _, path := range []string{databases + "/" + idOf(shop) + "?confirm=shop", archiveAppPath} {
		if code, out := de.req(t, "DELETE", path, nil); code != 502 {
			t.Fatalf("unconfirmed delete %s: %d %v", path, code, out)
		}
	}
	delete(de.h.fail, rpc.ActionDBDrop)
	delete(de.h.fail, rpc.ActionDBUserDrop)

	emptyGrants := map[string]any{"grants": []any{}}
	for _, req := range []struct {
		method, path string
		body         any
		want         int
	}{
		{"POST", users, map[string]any{"name": "new_app", "generate_password": true, "grants": shopGrants}, 422},
		{"PUT", shopAppPath + "/grants", emptyGrants, 409},
		{"PUT", archiveAppPath + "/grants", emptyGrants, 409},
		{"DELETE", databases + "/" + idOf(archive) + "?confirm=archive", nil, 409},
	} {
		if code, out := de.req(t, req.method, req.path, req.body); code != req.want || len(de.h.calls) != 0 {
			t.Fatalf("%s %s reached an unresolved grant: %d %v %v", req.method, req.path, code, out, de.h.calls)
		}
	}

	// These live grants are absent from SQLite and each has one pending endpoint.
	de.x.out = "D\tshop\tutf8mb4\tutf8mb4_bin\nD\treports\tutf8mb4\tutf8mb4_bin\n" +
		"U\t'observer'@'localhost'\t\t\nU\t'archive_app'@'localhost'\t\t\n" +
		"G\t'observer'@'localhost'\tshop\tSELECT\nG\t'archive_app'@'localhost'\treports\tSELECT\n"
	if code, out := de.req(t, "POST", "/api/v1/db-server/sync", nil); code != 200 || !reflect.DeepEqual(de.h.calls, []string{rpc.ActionDBList}) {
		t.Fatalf("sync around pending deletions: %d %v %v", code, out, de.h.calls)
	}
	for _, account := range []map[string]any{shopApp, archiveApp, observer} {
		code, out := de.req(t, "GET", users+"/"+idOf(account), nil)
		if code != 200 || !reflect.DeepEqual(out["data"].(map[string]any)["grants"], account["grants"]) {
			t.Fatalf("unexpected grants for %s after sync: %d %v", account["name"], code, out)
		}
	}
}

func TestRemoveSiteWithDatabaseForgetsOnlyTheDroppedRows(t *testing.T) {
	de := newDBEnv(t)
	if _, err := de.db.Exec(`INSERT INTO databases (id, name, charset, collation, created_at) VALUES (1, 'site_db', 'utf8mb4', 'utf8mb4_bin', 0), (2, 'other_db', 'utf8mb4', 'utf8mb4_bin', 0);
		INSERT INTO db_users (id, name, host, created_at, updated_at) VALUES (1, 'site_user', 'localhost', 0, 0), (2, 'site_user', '127.0.0.1', 0, 0);
		INSERT INTO db_grants (database_id, user_id, privileges) VALUES (1, 1, 'all'), (2, 2, 'read_only')`); err != nil {
		t.Fatal(err)
	}
	reg := &databaseRegistry{db: de.db}
	count := func(q string) int {
		var n int
		if err := de.db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	dropped := rpc.SiteRemoveResult{Database: &rpc.SiteDatabaseRef{Name: "site_db", User: "site_user"}}

	failed := errors.New("helper down")
	if _, err := reg.removeSiteWithDatabase(context.Background(), func(context.Context) (rpc.SiteRemoveResult, error) {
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

	if _, err := reg.removeSiteWithDatabase(context.Background(), func(context.Context) (rpc.SiteRemoveResult, error) {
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

	var none *databaseRegistry
	if _, err := none.removeSiteWithDatabase(context.Background(), func(context.Context) (rpc.SiteRemoveResult, error) {
		return rpc.SiteRemoveResult{}, nil
	}); err != nil {
		t.Fatal(err)
	}
}
