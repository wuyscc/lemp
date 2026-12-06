package secrets

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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
	if err := s.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
	b1, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(b1, b2) {
		t.Fatal("same ciphertext")
	}
}

func TestSetLeavesNoTempFiles(t *testing.T) {
	s := newStore(t)
	for k, v := range map[string]string{"a": "1", "b": "2"} {
		if err := s.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
	es, err := os.ReadDir(filepath.Dir(s.Path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if n := e.Name(); n != "credentials.enc" && n != "credentials.enc.lock" {
			t.Fatalf("stray file %s", n)
		}
	}
}

func TestCorruptFileNotOverwritten(t *testing.T) {
	s := newStore(t)
	if err := s.Set("a", "1"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	raw = raw[:len(raw)-5]
	if err := os.WriteFile(s.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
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
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path, sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(); err == nil {
		t.Fatal("expected error")
	}
}

func TestWrongKeyFails(t *testing.T) {
	s := newStore(t)
	if err := s.Set("a", "1"); err != nil {
		t.Fatal(err)
	}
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
	if err := os.WriteFile(p, []byte("db_root=a\nsite_x=b=c\n\ndb_root=z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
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

func TestExistingLooseDirTightened(t *testing.T) {
	s := newStore(t)
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
	di, _ := os.Stat(dir)
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v", di.Mode())
	}
}

func TestSealedNullDoesNotPanic(t *testing.T) {
	s := newStore(t)
	sealed, err := s.Sealer.SealCtx(StoreContext, []byte("null"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path, sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("a", "b"); err != nil {
		t.Fatal(err)
	}
}

func TestImportFailureModes(t *testing.T) {
	write := func(content string) string {
		p := filepath.Join(t.TempDir(), "c")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	s := newStore(t)
	if err := s.Set("keep", "1"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.Path)
	for _, c := range []string{"good=1\nnoequals\n", "good=1\nbad name=2\n"} {
		if n, err := s.Import(write(c)); err == nil || n != 0 {
			t.Errorf("Import(%q) = %d, %v", c, n, err)
		}
	}
	after, _ := os.ReadFile(s.Path)
	if !bytes.Equal(before, after) {
		t.Fatal("store changed by failed import")
	}
	if _, ok, _ := s.Get("good"); ok {
		t.Fatal("partial import")
	}
	n, err := s.Import(write("# comment\n\n   \nx=1\n"))
	if err != nil || n != 1 {
		t.Fatalf("comments: %d %v", n, err)
	}
	if n, err := s.Import(write("")); err != nil || n != 0 {
		t.Fatalf("empty: %d %v", n, err)
	}
	if _, err := s.Import(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestConcurrentSetsAcrossStores(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "credentials.enc")
	keyPath := filepath.Join(d, "key")
	shared := &Sealer{Path: keyPath}
	const N = 20
	var wg sync.WaitGroup
	errs := make(chan error, N)
	for i := 0; i < N; i++ {
		sl := shared
		if i%2 == 1 {
			sl = &Sealer{Path: keyPath}
		}
		st := &Store{Path: path, Sealer: sl}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- st.Set(fmt.Sprintf("name%d", i), "v")
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	names, err := (&Store{Path: path, Sealer: shared}).List()
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != N {
		t.Fatalf("got %d names, want %d: lost updates", len(names), N)
	}
}

func TestRenameFailureCleansUpAndKeepsOriginal(t *testing.T) {
	s := newStore(t)
	if err := s.Set("a", "1"); err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	old := rename
	t.Cleanup(func() { rename = old })
	rename = func(string, string) error { return errors.New("boom") }
	if err := s.Set("b", "2"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(s.Path); !bytes.Equal(got, orig) {
		t.Fatal("original credentials.enc changed")
	}
	es, _ := os.ReadDir(filepath.Dir(s.Path))
	for _, e := range es {
		if n := e.Name(); n != "credentials.enc" && n != "credentials.enc.lock" {
			t.Fatalf("stray file %s", n)
		}
	}
}

func TestSetAppendsToExistingPlaintextOnly(t *testing.T) {
	d := t.TempDir()
	plain := filepath.Join(d, "credentials")
	s := &Store{
		Path:          filepath.Join(d, "credentials.enc"),
		Sealer:        &Sealer{Path: filepath.Join(d, "credentials.key")},
		PlaintextPath: plain,
	}

	// Absent plaintext file is not created.
	if err := s.Set("initial", "v0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plain); !os.IsNotExist(err) {
		t.Fatalf("expected %s not to be created when absent, stat err = %v", plain, err)
	}

	// Existing plaintext file gets newly saved credentials appended with mode 0600.
	if err := os.WriteFile(plain, []byte("legacy=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("tools_db_pass", "s3cr3t"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "legacy=old\ntools_db_pass=s3cr3t\n" {
		t.Fatalf("plaintext = %q", string(got))
	}
	fi, err := os.Stat(plain)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("plaintext mode = %o, want 0600", fi.Mode().Perm())
	}
}
