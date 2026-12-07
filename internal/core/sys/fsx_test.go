package sys

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileCreatesWithMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a")
	if err := WriteFile(p, []byte("hi"), 0o640); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	st, _ := os.Stat(p)
	if string(b) != "hi" || st.Mode().Perm() != 0o640 {
		t.Fatalf("got %q %v", b, st.Mode())
	}
}

func TestWriteFileReplacesExisting(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a")
	os.WriteFile(p, []byte("old"), 0o600)
	if err := WriteFile(p, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	st, _ := os.Stat(p)
	if string(b) != "new" || st.Mode().Perm() != 0o644 {
		t.Fatalf("got %q %v", b, st.Mode())
	}
	if es, _ := os.ReadDir(d); len(es) != 1 {
		t.Fatalf("leftovers: %v", es)
	}
}

func TestWriteFileCleansUpOnRenameFailure(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "dir")
	os.Mkdir(p, 0o755)
	os.WriteFile(filepath.Join(p, "x"), nil, 0o644) // non-empty dir: rename over it fails
	if err := WriteFile(p, []byte("x"), 0o644); err == nil {
		t.Fatal("want error")
	}
	es, _ := os.ReadDir(d)
	if len(es) != 1 || es[0].Name() != "dir" {
		t.Fatalf("temp file left behind: %v", es)
	}
}

func TestWriteFileMissingDir(t *testing.T) {
	if err := WriteFile(filepath.Join(t.TempDir(), "no", "a"), nil, 0o644); err == nil {
		t.Fatal("want error")
	}
}

func TestWriteFileRoot(t *testing.T) {
	d := t.TempDir()
	r, err := os.OpenRoot(d)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := WriteFileRoot(r, "cfg.conf", []byte("hello"), 0o640, -1, -1); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(d, "cfg.conf"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(d, "cfg.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "hello" || st.Mode().Perm() != 0o640 {
		t.Fatalf("got %q %v", b, st.Mode())
	}
	if es, _ := os.ReadDir(d); len(es) != 1 {
		t.Fatalf("leftovers: %v", es)
	}
}
