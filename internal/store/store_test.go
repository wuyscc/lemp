package store

import (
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
