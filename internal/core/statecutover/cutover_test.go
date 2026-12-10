package statecutover

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"meow/internal/core/hostdb"
	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/core/sys"
	"meow/internal/panel/store"
)

func TestLegacyCutoverResumesAndPreservesRecords(t *testing.T) {
	root := t.TempDir()
	r := sys.NewRoot(root)
	ctx := context.Background()
	for _, path := range []string{hostdb.LegacyOwned, hostdb.LegacyPanel, hostdb.LegacySites, "/etc/systemd/system/meow-panel.service", "/etc/systemd/system/meow-helper.service"} {
		if err := os.MkdirAll(filepath.Dir(r.Path(path)), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, unit := range []string{"meow-panel.service", "meow-helper.service"} {
		if err := os.WriteFile(r.Path("etc/systemd/system/"+unit), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(r.Path(hostdb.LegacyOwned), []byte(`{"dbs":["shop"],"users":["app@localhost"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.Path(hostdb.LegacySites), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := store.Open(r.Path(hostdb.LegacyPanel))
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.Exec(`INSERT INTO users(username,hash,created_at) VALUES ('operator','hash',1);
		INSERT INTO databases(id,name,charset,collation,created_at) VALUES (41,'shop','utf8mb4','utf8mb4_bin',1);
		INSERT INTO databases(id,name,charset,collation,created_at) VALUES (75,'retired','utf8mb4','utf8mb4_bin',1);
		DELETE FROM databases WHERE id = 75;`); err != nil {
		t.Fatal(err)
	}
	stops := 0
	runner := sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.String() != "systemctl stop meow-panel.service meow-helper.service" {
			t.Errorf("unexpected command %s", cmd)
		}
		stops++
		return sys.Result{}, nil
	})
	if err := Prepare(ctx, root, "", runner); err == nil {
		t.Fatal("corrupt legacy registry was accepted")
	}
	if _, err := os.Stat(r.Path(hostdb.Path)); !os.IsNotExist(err) {
		t.Fatalf("failed cutover published the database: %v", err)
	}
	sites := `{"version":1,"sites":[{"domain":"shop.test","id":"0123abcd","user":"s_shop_test","uid":991,"gid":991,"state":"active"}]}`
	if err := os.WriteFile(r.Path(hostdb.LegacySites), []byte(sites), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(ctx, root, "", runner); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(ctx, root, "", runner); err != nil || stops != 2 {
		t.Fatalf("retry after publication: stops=%d, %v", stops, err)
	}
	ledger, err := db.NewLedger(r.Path(hostdb.Path))
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Owns("shop", "app", "localhost"); err != nil {
		t.Fatal(err)
	}
	registry := isolation.RegistryAt(root)
	if site, ok, err := registry.Get("shop.test"); err != nil || !ok || site.UID != 991 {
		t.Fatalf("migrated site: %+v, %v", site, err)
	}
	conn, err := hostdb.Open(r.Path(hostdb.Path), false)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var user string
	if err := conn.QueryRow("SELECT username FROM users").Scan(&user); err != nil || user != "operator" {
		t.Fatalf("migrated panel user: %q, %v", user, err)
	}
	var seq int
	if err := conn.QueryRow("SELECT seq FROM sqlite_sequence WHERE name='databases'").Scan(&seq); err != nil || seq != 75 {
		t.Fatalf("migrated database ID sequence: %d, %v", seq, err)
	}
	migration, err := filepath.Glob(filepath.Join(r.Path(hostdb.BackupDir), "migration-*"))
	if err != nil || len(migration) != 2 {
		t.Fatalf("migration backups: %v, %v", migration, err)
	}
	for _, dir := range migration {
		manifest, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
		if err != nil || !strings.Contains(string(manifest), "  panel.db-wal") {
			t.Fatalf("legacy WAL backup: %s, %v", manifest, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "panel.db-shm")); !os.IsNotExist(err) {
			t.Fatalf("archived database was opened in place: %v", err)
		}
	}

	var writers sync.WaitGroup
	for i := range 12 {
		writers.Go(func() {
			other, err := db.NewLedger(r.Path(hostdb.Path))
			if err == nil {
				err = other.Update(func(owned *db.Owned) { owned.Add(&owned.DBs, fmt.Sprintf("db%d", i)) })
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
	if got, err := ledger.Snapshot(); err != nil || len(got.DBs) != 13 {
		t.Fatalf("concurrent ownership updates: %v, %v", got, err)
	}
}
