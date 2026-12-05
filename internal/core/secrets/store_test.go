package secrets

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	d := t.TempDir()
	return &Store{
		Path:   filepath.Join(d, "sub", "credentials.enc"),
		Sealer: &Sealer{Path: filepath.Join(d, "key")},
	}
}

func fresh(s *Store) *Store { return &Store{Path: s.Path, Sealer: &Sealer{Path: s.Sealer.Path}} }

func TestStoreRoundTrip(t *testing.T) {
	s := newStore(t)
	if names, err := s.List(); err != nil || len(names) != 0 {
		t.Fatalf("empty: %v %v", names, err)
	}
	for k, v := range map[string]string{"b": "SECRETVAL2", "a.x-1_": "SECRETVAL1"} {
		if err := s.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	r := fresh(s)
	v, ok, err := r.Get("a.x-1_")
	if err != nil || !ok || v != "SECRETVAL1" {
		t.Fatalf("get: %q %v %v", v, ok, err)
	}
	if _, ok, _ := r.Get("zz"); ok {
		t.Fatal("missing found")
	}
	names, _ := r.List()
	if !reflect.DeepEqual(names, []string{"a.x-1_", "b"}) {
		t.Fatalf("list %v", names)
	}
	raw, _ := os.ReadFile(s.Path)
	if bytes.Contains(raw, []byte("SECRETVAL")) || bytes.Contains(raw, []byte("a.x-1_")) {
		t.Fatal("plaintext in file")
	}
	if err := r.Delete("b"); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete("nope"); err != nil {
		t.Fatal(err)
	}
	names, _ = fresh(s).List()
	if !reflect.DeepEqual(names, []string{"a.x-1_"}) {
		t.Fatalf("after delete %v", names)
	}
}

func TestStoreModes(t *testing.T) {
	s := newStore(t)
	if err := s.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(s.Path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v", fi.Mode())
	}
	di, _ := os.Stat(filepath.Dir(s.Path))
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v", di.Mode())
	}
}

func TestSetFreshNonce(t *testing.T) {
	s := newStore(t)
	s.Set("a", "b")
	b1, _ := os.ReadFile(s.Path)
	s.Set("a", "b")
	b2, _ := os.ReadFile(s.Path)
	if bytes.Equal(b1, b2) {
		t.Fatal("same ciphertext")
	}
}

func TestSetLeavesNoTempFiles(t *testing.T) {
	s := newStore(t)
	s.Set("a", "1")
	s.Set("b", "2")
	es, _ := os.ReadDir(filepath.Dir(s.Path))
	if len(es) != 1 {
		t.Fatalf("entries %v", es)
	}
}

func TestCorruptFileNotOverwritten(t *testing.T) {
	s := newStore(t)
	s.Set("a", "1")
	raw, _ := os.ReadFile(s.Path)
	raw = raw[:len(raw)-5]
	os.WriteFile(s.Path, raw, 0o600)
	if err := s.Set("b", "2"); err == nil {
		t.Fatal("expected error")
	}
	if _, _, err := s.Get("a"); err == nil {
		t.Fatal("expected get error")
	}
	got, _ := os.ReadFile(s.Path)
	if !bytes.Equal(got, raw) {
		t.Fatal("file changed")
	}
}

func TestStoreWrongContextFails(t *testing.T) {
	s := newStore(t)
	sealed, err := s.Sealer.SealCtx("other", []byte(`{"a":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(s.Path), 0o700)
	os.WriteFile(s.Path, sealed, 0o600)
	if _, err := s.List(); err == nil {
		t.Fatal("expected error")
	}
}

func TestWrongKeyFails(t *testing.T) {
	s := newStore(t)
	s.Set("a", "1")
	o := &Store{Path: s.Path, Sealer: &Sealer{Path: filepath.Join(t.TempDir(), "k2")}}
	if _, _, err := o.Get("a"); err == nil {
		t.Fatal("expected error")
	}
}

func TestBadNameRejected(t *testing.T) {
	s := newStore(t)
	for _, n := range []string{"", "a b", "a=b", "a/b", "a\n"} {
		if err := s.Set(n, "v"); err == nil {
			t.Errorf("Set(%q) accepted", n)
		}
	}
	if _, _, err := s.Get("a b"); err == nil {
		t.Error("Get bad name accepted")
	}
}

func TestImportBashFormat(t *testing.T) {
	s := newStore(t)
	p := filepath.Join(t.TempDir(), "credentials")
	os.WriteFile(p, []byte("db_root=a\nsite_x=b=c\n\ndb_root=z\n"), 0o600)
	n, err := s.Import(p)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("count %d", n)
	}
	for k, want := range map[string]string{"db_root": "z", "site_x": "b=c"} {
		if v, ok, _ := s.Get(k); !ok || v != want {
			t.Errorf("%s=%q", k, v)
		}
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("plaintext removed")
	}
}

func TestRandPass(t *testing.T) {
	a, err := RandPass(40)
	if err != nil || len(a) != 40 {
		t.Fatal(a, err)
	}
	const cs = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	for _, c := range a {
		if !strings.ContainsRune(cs, c) {
			t.Fatalf("bad char %q", c)
		}
	}
	b, _ := RandPass(40)
	if a == b {
		t.Fatal("same")
	}
	for _, n := range []int{0, -3} {
		if p, _ := RandPass(n); len(p) != 24 {
			t.Fatalf("n=%d len %d", n, len(p))
		}
	}
}
