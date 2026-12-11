package dbsocket

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/hostdb"
	"meow/internal/core/secrets"
	"meow/internal/panel/auth"
)

func TestSocketPanelTransactionsAndPermissions(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := hostdb.Initialize(ctx, root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, hostdb.Path)
	direct, err := hostdb.Open(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	if err := hostdb.MigratePanel(ctx, direct); err != nil {
		t.Fatal(err)
	}
	// Unix sockets have a shorter path limit than testing.TempDir on macOS.
	dir, err := os.MkdirTemp("/tmp", "meow-sql-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "db.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() { _ = Serve(l, path) }()
	panel := Open(socket)
	defer panel.Close()
	accounts := auth.New(panel)
	if exists, err := accounts.HasUsers(); err != nil || exists {
		t.Fatalf("check for users in an empty panel: exists=%t, err=%v", exists, err)
	}
	for _, query := range []string{
		"SELECT COUNT(*) FROM sites WHERE 1=1",
		"SELECT COUNT(*) FROM backup_jobs j JOIN sites s ON s.id = j.site_id WHERE 1=1",
	} {
		var total int
		if err := panel.QueryRow(query).Scan(&total); err != nil || total != 0 {
			t.Errorf("%s: total=%d, err=%v", query, total, err)
		}
	}

	transaction, err := panel.Begin()
	if err != nil {
		t.Fatal(err)
	}
	result, err := transaction.Exec("INSERT INTO users(username,hash,created_at) VALUES(?,?,?)", "operator", "hash", 1)
	if err != nil {
		t.Fatal(err)
	}
	userID, err := result.LastInsertId()
	if err != nil || userID != 1 {
		t.Fatalf("last inserted ID: %d, %v", userID, err)
	}
	var count int
	if err := direct.QueryRow("SELECT count(*) FROM users").Scan(&count); err != nil || count != 0 {
		t.Fatalf("uncommitted users visible: %d, %v", count, err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
	if exists, err := accounts.HasUsers(); err != nil || !exists {
		t.Fatalf("panel startup user check: exists=%t, err=%v", exists, err)
	}
	tx, err := panel.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("DELETE FROM users"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := panel.QueryRow("SELECT count(*) FROM users WHERE username LIKE ?", "oper%").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rolled-back delete: %d, %v", count, err)
	}
	var id int
	if err := panel.QueryRow("INSERT INTO databases(name,charset,collation,created_at) VALUES('shop','utf8mb4','utf8mb4_bin',1) RETURNING id").Scan(&id); err != nil || id != 1 {
		t.Fatalf("insert returning: %d, %v", id, err)
	}

	for _, statement := range []string{
		"SELECT * FROM owned_resources", "SELECT count(*) FROM isolated_sites",
		"UPDATE owned_resources SET name='tampered'", "DELETE FROM isolated_sites",
		"SELECT * FROM sqlite_schema", "SELECT * FROM sqlite_sequence",
		"CREATE TABLE hacked (x INT)", "ALTER TABLE users ADD x INT", "DROP TABLE users",
		"ATTACH DATABASE '/tmp/outside.db' AS outside", "VACUUM INTO '/tmp/leak.db'",
		"PRAGMA writable_schema=1", "SELECT * FROM pragma_table_info('isolated_sites')",
		"SELECT load_extension('/tmp/library')", "BEGIN",
	} {
		if _, err := panel.Exec(statement); err == nil || (!strings.Contains(err.Error(), "authoriz") && !strings.Contains(err.Error(), "prohibited")) {
			t.Errorf("expected SQLite authorization to deny %q, got %v", statement, err)
		}
	}
	if _, err := panel.Exec("DELETE FROM databases WHERE id=?", id); err != nil {
		t.Fatalf("foreign key/cascade authorization: %v", err)
	}
}

func TestRealSystemdPanelSocket(t *testing.T) {
	if os.Getenv("MEOW_REAL_PANEL_SOCKET") != "1" {
		t.Skip("requires the installed Linux database socket")
	}
	if f, err := os.Open(hostdb.Path); err == nil {
		f.Close()
		t.Fatal("panel account could read the database file")
	} else if !os.IsPermission(err) {
		t.Fatalf("database access: %v", err)
	}
	panel := Open(Path)
	defer panel.Close()
	const credential = "recovery-test-credential"
	sealer := &secrets.Sealer{Path: hostdb.PanelKey}
	if os.Getenv("MEOW_RESTORED_PANEL_STATE") == "1" {
		var sealed []byte
		if err := panel.QueryRow("SELECT secret FROM backup_targets WHERE name = 'recovery-test'").Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		clear, err := sealer.Open(sealed)
		if err != nil || string(clear) != credential {
			t.Fatalf("restored encrypted setting: %q, %v", clear, err)
		}
		return
	}
	tx, err := panel.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var name string
	if err := tx.QueryRow("SELECT username FROM users WHERE username = 'operator'").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE users SET must_change=1 WHERE username=?", name); err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.Seal([]byte(credential))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO backup_targets(name,type,secret,created_at,updated_at) VALUES('recovery-test','sftp',?,1,1)`, sealed); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := panel.Exec("SELECT * FROM owned_resources"); err == nil {
		t.Fatal("panel database socket exposed the ownership ledger")
	}
}
