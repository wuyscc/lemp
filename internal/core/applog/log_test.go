package applog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDailyRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"2026-11-30.log", "2026-12-01.log", "unrelated.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	prune(dir, now)
	if _, err := os.Stat(filepath.Join(dir, "2026-11-30.log")); !os.IsNotExist(err) {
		t.Fatalf("expired log remains: %v", err)
	}
	for _, name := range []string{"2026-12-01.log", "unrelated.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestServiceWriterRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	writer := ServiceWriter(dir, "helper")
	_, _ = writer.Write([]byte("config validation failed"))
	_, _ = writer.Write([]byte("password=test-sensitive-value"))
	b, err := os.ReadFile(Path(dir, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "test-sensitive-value") || !strings.Contains(string(b), "config validation failed") {
		t.Fatal("unexpected persistent diagnostics")
	}
}
