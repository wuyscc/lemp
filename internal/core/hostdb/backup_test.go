package hostdb_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/hostdb"
	"meow/internal/core/secrets"
)

func TestBackupsKeepCommittedWALAndEncryptionKey(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := hostdb.Initialize(ctx, root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, hostdb.Path)
	db, err := hostdb.Open(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := hostdb.MigratePanel(ctx, db); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(root, hostdb.PanelKey)
	if err := os.MkdirAll(filepath.Dir(key), 0700); err != nil {
		t.Fatal(err)
	}
	sealer := &secrets.Sealer{Path: key}
	sealed, err := sealer.Seal([]byte("recoverable credential"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO backup_targets(name,type,secret,created_at,updated_at) VALUES('vault','sftp',?,1,1)`, sealed); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("expected committed WAL, got %v", err)
	}
	manual, err := hostdb.Snapshot(ctx, root, hostdb.Manual)
	if err != nil {
		t.Fatal(err)
	}
	pre, err := hostdb.Snapshot(ctx, root, hostdb.PreUpdate)
	if err != nil {
		t.Fatal(err)
	}
	for range 9 {
		if _, err := hostdb.Snapshot(ctx, root, hostdb.Scheduled); err != nil {
			t.Fatal(err)
		}
	}
	base := filepath.Join(root, hostdb.BackupDir)
	daily, err := filepath.Glob(filepath.Join(base, "scheduled-*"))
	if err != nil || len(daily) != 7 {
		t.Fatalf("scheduled snapshots: %d, %v", len(daily), err)
	}
	for _, dir := range []string{manual, pre} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
			t.Fatalf("snapshot directory %s: %v", dir, err)
		}
		manifest, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
		if err != nil || !strings.Contains(string(manifest), "  backup.key") || !strings.Contains(string(manifest), "  state.db") {
			t.Fatalf("manifest %s: %v", manifest, err)
		}
		for _, name := range []string{"backup.key", "state.db", "SHA256SUMS"} {
			if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("backup file %s: %v", name, err)
			}
		}
	}
	restored, err := hostdb.Open(filepath.Join(manual, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var cipher []byte
	if err := restored.QueryRow("SELECT secret FROM backup_targets WHERE name='vault'").Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	result, err := (&secrets.Sealer{Path: filepath.Join(manual, "backup.key")}).Open(cipher)
	if err != nil || string(result) != "recoverable credential" {
		t.Fatalf("restored encrypted setting: %q, %v", result, err)
	}
}
