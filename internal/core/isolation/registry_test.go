package isolation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"meow/internal/core/state"
)

func entry(domain string) Entry {
	return Entry{Domain: domain, ID: "0123abcd", User: DefaultUser(domain), UID: 990, GID: 991, State: StateActive}
}

func TestRegistryAt(t *testing.T) {
	if got := RegistryAt("").Path; got != "/var/lib/lemp/meow-db/state.db" {
		t.Errorf("RegistryAt(\"\") = %q", got)
	}
	if got := RegistryAt("/tmp/r").Path; got != "/tmp/r/var/lib/lemp/meow-db/state.db" {
		t.Errorf("RegistryAt = %q", got)
	}
}

func TestRegistryMissingFileIsEmpty(t *testing.T) {
	r := RegistryAt(t.TempDir())
	if got, err := r.List(); err != nil || len(got) != 0 {
		t.Errorf("List = %v, %v", got, err)
	}
	if _, ok, err := r.Get("a.com"); err != nil || ok {
		t.Errorf("Get = %v, %v", ok, err)
	}
	if err := r.Delete("a.com"); err != nil {
		t.Errorf("Delete = %v", err)
	}
}

func TestRegistryRoundTrip(t *testing.T) {
	r := RegistryAt(t.TempDir())
	b, a := entry("b.com"), entry("a.com")
	a.State = StateProvisioning
	for _, e := range []Entry{b, a} {
		if err := r.Put(e); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok, err := r.Get("a.com"); err != nil || !ok || got != a {
		t.Errorf("Get = %+v, %v, %v", got, ok, err)
	}
	if got, err := r.List(); err != nil || !slices.Equal(got, []Entry{a, b}) {
		t.Errorf("List = %+v, %v", got, err)
	}

	a.State = StateActive
	if err := r.Put(a); err != nil {
		t.Fatal(err)
	}
	if got, err := r.List(); err != nil || !slices.Equal(got, []Entry{a, b}) {
		t.Errorf("List after replace = %+v, %v", got, err)
	}

	if err := r.Delete("a.com"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.List(); err != nil || !slices.Equal(got, []Entry{b}) {
		t.Errorf("List after delete = %+v, %v", got, err)
	}
}

func TestRegistryFileFormat(t *testing.T) {
	r := RegistryAt(t.TempDir())
	if err := r.Put(entry("a.com")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", fi.Mode().Perm())
	}
	body, err := os.ReadFile(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(body), "SQLite format 3\x00") {
		t.Fatal("registry is not stored as SQLite")
	}
}

func TestRegistryRefusesAUserAnotherDomainHolds(t *testing.T) {
	r := RegistryAt(t.TempDir())
	if err := r.Put(entry("a.com")); err != nil {
		t.Fatal(err)
	}
	other := entry("b.com")
	other.User = entry("a.com").User
	err := r.Put(other)
	if err == nil {
		t.Fatal("Put accepted a user held by another domain")
	}
	if !errors.Is(err, ErrUserTaken) {
		t.Errorf("Put error = %v, want errors.Is(ErrUserTaken)", err)
	}
	if _, ok, err := r.Get("b.com"); err != nil || ok {
		t.Errorf("refused entry was stored: %v, %v", ok, err)
	}
}

func TestRegistryDoesNotOverwriteWhatItCannotRead(t *testing.T) {
	for name, body := range map[string]string{
		"unknown version": `{"version": 2, "sites": []}`,
		"no version":      `{}`,
		"not JSON":        `nope`,
	} {
		t.Run(name, func(t *testing.T) {
			r := Registry{Path: filepath.Join(t.TempDir(), "sites.json")}
			if err := os.WriteFile(r.Path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := r.List(); err == nil {
				t.Error("List succeeded")
			}
			if _, _, err := r.Get("a.com"); err == nil {
				t.Error("Get succeeded")
			}
			if err := r.Put(entry("a.com")); err == nil {
				t.Error("Put succeeded")
			}
			if err := r.Delete("a.com"); err == nil {
				t.Error("Delete succeeded")
			}
			if got, _ := os.ReadFile(r.Path); string(got) != body {
				t.Errorf("file changed to %q", got)
			}
		})
	}
}

func TestRegistryConcurrentPuts(t *testing.T) {
	r := RegistryAt(t.TempDir())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := r.Put(entry(fmt.Sprintf("site%d.com", i))); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got, err := r.List(); err != nil || len(got) != 20 {
		t.Errorf("List has %d entries, %v, want 20", len(got), err)
	}
}

// The installer holds a non-blocking flock on /etc/meow-lemp itself, so the
// registry must not use that directory as its lock.
func TestRegistryWorksWhileTheInstallLockIsHeld(t *testing.T) {
	root := t.TempDir()
	_, unlock, err := state.Store{Root: root}.LockInstall(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	done := make(chan error, 1)
	go func() { done <- RegistryAt(root).Put(entry("a.com")) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Put blocked on the install lock")
	}
}

// Root acts on what the registry says, so nonsense must never get into it.
func TestRegistryRefusesAnInvalidEntry(t *testing.T) {
	for name, spoil := range map[string]func(*Entry){
		"domain with a path":   func(e *Entry) { e.Domain = "../x" },
		"empty domain":         func(e *Entry) { e.Domain = "" },
		"root as user":         func(e *Entry) { e.User = "root" },
		"empty user":           func(e *Entry) { e.User = "" },
		"unknown state":        func(e *Entry) { e.State = "done" },
		"empty state":          func(e *Entry) { e.State = "" },
		"active without a uid": func(e *Entry) { e.UID = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			e := entry("a.com")
			spoil(&e)
			if err := RegistryAt(root).Put(e); err == nil {
				t.Fatalf("Put accepted %+v", e)
			}
			assertEmptyDir(t, root)
		})
	}
}

func TestRegistryAcceptsAProvisioningEntryWithoutAUID(t *testing.T) {
	e := entry("a.com")
	e.UID, e.GID, e.State = 0, 0, StateProvisioning
	if err := RegistryAt(t.TempDir()).Put(e); err != nil {
		t.Fatal(err)
	}
}

// A host that never opted in must not gain files from a delete.
func TestRegistryDeleteOfAnUnknownDomainWritesNothing(t *testing.T) {
	root := t.TempDir()
	if err := RegistryAt(root).Delete("a.com"); err != nil {
		t.Fatal(err)
	}
	assertEmptyDir(t, root)

	r := RegistryAt(t.TempDir())
	if err := r.Put(entry("a.com")); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Delete("b.com"); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(r.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("registry was rewritten")
	}
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	got, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("%s was written to: %v", dir, got)
	}
}

// An ordinary or panel site named meow-<d> has the pool file name of the
// isolated site <d>.
func TestRegistryPoolHolder(t *testing.T) {
	root := t.TempDir()
	if err := RegistryAt(root).Put(Entry{Domain: "a.example.com", ID: "0123abcd", User: "s_a", State: StateProvisioning}); err != nil {
		t.Fatal(err)
	}
	for domain, want := range map[string]string{
		"meow-a.example.com":  "a.example.com",
		"meow-b.example.com":  "",
		"a.example.com":       "",
		"xmeow-a.example.com": "",
	} {
		got, ok, err := RegistryAt(root).PoolHolder(domain)
		if err != nil || got != want || ok != (want != "") {
			t.Errorf("PoolHolder(%q) = %q, %v, %v; want %q", domain, got, ok, err, want)
		}
	}
}
