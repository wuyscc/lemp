package txn

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestRootPutNewAndRollback(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "site.conf")

	undo, changed, err := RootPut(dir, "site.conf", "server {}\n", 0o640, -1)()
	if err != nil {
		t.Fatalf("RootPut: %v", err)
	}
	if !changed {
		t.Fatal("expected changed == true")
	}
	if undo == nil {
		t.Fatal("expected non-nil undo")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "server {}\n" {
		t.Fatalf("got %q, want %q", got, "server {}\n")
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("perm = %v, want 0640", fi.Mode().Perm())
	}

	if err := undo(); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected file removed after rollback, got %v", err)
	}
	// Rollback of missing file is idempotent if already gone.
	if err := undo(); err != nil {
		t.Fatalf("second undo: %v", err)
	}
}

func TestRootPutOverwriteAndRollback(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "site.conf")
	if err := os.WriteFile(target, []byte("old-config\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	undo, changed, err := RootPut(dir, "site.conf", "new-config\n", 0o644, -1)()
	if err != nil {
		t.Fatalf("RootPut: %v", err)
	}
	if !changed {
		t.Fatal("expected changed == true")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "new-config\n" {
		t.Fatalf("got %q, want %q", got, "new-config\n")
	}

	if err := undo(); err != nil {
		t.Fatalf("undo: %v", err)
	}
	got, err = os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile after rollback: %v", err)
	}
	if string(got) != "old-config\n" {
		t.Fatalf("restored = %q, want %q", got, "old-config\n")
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat after rollback: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored perm = %v, want 0600", fi.Mode().Perm())
	}
}

func TestRootRemoveExistingAndMissing(t *testing.T) {
	dir := t.TempDir()

	// Missing file -> changed == false, undo == nil.
	undo, changed, err := RootRemove(dir, "missing.conf")()
	if err != nil {
		t.Fatalf("RootRemove missing: %v", err)
	}
	if changed {
		t.Fatal("expected changed == false for missing file")
	}
	if undo != nil {
		t.Fatal("expected nil undo for missing file")
	}

	// Existing file -> removed, rollback restores content and mode.
	target := filepath.Join(dir, "site.conf")
	if err := os.WriteFile(target, []byte("keep-me\n"), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	undo, changed, err = RootRemove(dir, "site.conf")()
	if err != nil {
		t.Fatalf("RootRemove existing: %v", err)
	}
	if !changed {
		t.Fatal("expected changed == true for existing file")
	}
	if undo == nil {
		t.Fatal("expected non-nil undo")
	}
	if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected file removed, got %v", err)
	}

	if err := undo(); err != nil {
		t.Fatalf("undo: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("ReadFile after rollback: %v", err)
	}
	if string(got) != "keep-me\n" {
		t.Fatalf("restored = %q, want %q", got, "keep-me\n")
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat after rollback: %v", err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("restored perm = %v, want 0640", fi.Mode().Perm())
	}
}

func TestRootRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.conf")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	link := filepath.Join(dir, "link.conf")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if _, _, err := RootPut(dir, "link.conf", "pwn", 0o644, -1)(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("RootPut symlink err = %v, want ErrNotRegular", err)
	}
	if _, _, err := RootRemove(dir, "link.conf")(); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("RootRemove symlink err = %v, want ErrNotRegular", err)
	}
}

func TestRootPutInheritsDirGID(t *testing.T) {
	dir := t.TempDir()
	dirFI, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	dirSt, ok := dirFI.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("expected *syscall.Stat_t for dir")
	}

	if _, _, err := RootPut(dir, "inherited.conf", "x", 0o644, -1)(); err != nil {
		t.Fatalf("RootPut: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, "inherited.conf"))
	if err != nil {
		t.Fatalf("Stat file: %v", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("expected *syscall.Stat_t for file")
	}
	if st.Gid != dirSt.Gid {
		t.Fatalf("file gid = %d, want dir gid %d", st.Gid, dirSt.Gid)
	}
}

func TestRootRemoveIfDecidesOnTheContent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "a.conf")
	if err := os.WriteFile(target, []byte("hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	owned := func(b []byte) bool { return string(b) == "ours\n" }
	undo, changed, err := RootRemoveIf(dir, "a.conf", owned)()
	if err != nil || changed || undo != nil {
		t.Fatalf("kept file: undo=%v changed=%v err=%v", undo != nil, changed, err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("file removed: %v", err)
	}
	if err := os.WriteFile(target, []byte("ours\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	undo, changed, err = RootRemoveIf(dir, "a.conf", owned)()
	if err != nil || !changed || undo == nil {
		t.Fatalf("owned file: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("not removed: %v", err)
	}
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "ours\n" {
		t.Fatalf("restored %q", b)
	}
}
