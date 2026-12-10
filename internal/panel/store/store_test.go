package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenMigratesIdempotentlyWithWAL(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.db")
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	db.QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	if mode != "wal" {
		t.Errorf("journal_mode = %q", mode)
	}
	if _, err := db.Exec(`INSERT INTO users (username, hash, created_at) VALUES ('a','h',1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(p) // second open must not re-run migrations
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	if n != 1 {
		t.Errorf("users = %d", n)
	}
}

func TestMigrateDBUsersByHostKeepsExistingGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile("../../core/hostdb/migrations/003_databases.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(old) + `
		CREATE TABLE schema_migrations (name TEXT PRIMARY KEY);
		INSERT INTO schema_migrations VALUES ('003_databases.sql');
		INSERT INTO databases VALUES (21, 'wordpress', 'utf8mb4', 'utf8mb4_bin', 1);
		INSERT INTO db_users VALUES (42, 'wp', 'localhost', 10, 11);
		INSERT INTO db_grants VALUES (21, 42, 'read_only');
	`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var created, updated int
	var privileges string
	if err := db.QueryRow(`SELECT created_at, updated_at, privileges
		FROM db_users JOIN db_grants ON user_id = id
		WHERE id = 42 AND database_id = 21 AND name = 'wp' AND host = 'localhost'`).Scan(&created, &updated, &privileges); err != nil ||
		created != 10 || updated != 11 || privileges != "read_only" {
		t.Fatalf("existing row: %d %d %q %v", created, updated, privileges, err)
	}
	if _, err := db.Exec(`INSERT INTO db_users (id, name, host, created_at, updated_at) VALUES (43, 'wp', '127.0.0.1', 12, 12)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO db_users (id, name, host, created_at, updated_at) VALUES (44, 'wp', '127.0.0.1', 12, 12)`); err == nil {
		t.Fatal("duplicate account was accepted")
	}
	if _, err := db.Exec(`DELETE FROM db_users WHERE id = 42`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM db_grants`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expected grant to cascade, got %d, %v", n, err)
	}
}
