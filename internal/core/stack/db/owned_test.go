package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Two Ledgers on one path stand for two processes (CLI and helper): their
// interleaved read-modify-write must neither lose an entry nor resurrect a
// removed one.
func TestLedgerTwoInstancesLoseNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db-owned.json")
	a, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 40
	for i := 0; i < n; i++ { // seed the names that will be removed
		name := fmt.Sprintf("gone%d", i)
		if err := a.Update(func(o *Owned) { o.Add(&o.DBs, name) }); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		for k, l := range []*Ledger{a, b} {
			wg.Add(1)
			go func(i int, k int, l *Ledger) {
				defer wg.Done()
				keep := fmt.Sprintf("keep%d-%d", k, i)
				if err := l.Update(func(o *Owned) { o.Add(&o.DBs, keep); o.Add(&o.Users, keep+"@localhost") }); err != nil {
					t.Error(err)
				}
				// the other instance removes what the first seeded
				gone := fmt.Sprintf("gone%d", i)
				if k == 1 {
					if err := l.Update(func(o *Owned) { o.Remove(&o.DBs, gone) }); err != nil {
						t.Error(err)
					}
				}
			}(i, k, l)
		}
	}
	wg.Wait()
	o, err := a.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(o.DBs) != 2*n || len(o.Users) != 2*n {
		t.Fatalf("lost or resurrected entries: %d dbs, %d users, want %d each: %v", len(o.DBs), len(o.Users), 2*n, o)
	}
	for i := 0; i < n; i++ {
		if err := b.Owns(fmt.Sprintf("gone%d", i), "", ""); !errors.Is(err, ErrNotManaged) {
			t.Fatalf("removed entry gone%d still owned: %v", i, err)
		}
	}
}

// A removal that is never lost means a later create of the same name starts
// unowned.
func TestLedgerRemovalThenSameNameCreateNotInherited(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db-owned.json")
	a, _ := NewLedger(path)
	b, _ := NewLedger(path)
	for round := 0; round < 30; round++ {
		name := fmt.Sprintf("site%d", round)
		if err := a.Update(func(o *Owned) { o.Add(&o.DBs, name) }); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { // b removes name while a records unrelated work
			defer wg.Done()
			if err := b.Update(func(o *Owned) { o.Remove(&o.DBs, name) }); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := a.Update(func(o *Owned) { o.Add(&o.Users, name+"@localhost") }); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		if err := a.Owns(name, "", ""); !errors.Is(err, ErrNotManaged) {
			t.Fatalf("round %d: a fresh %s inherits ownership: %v", round, name, err)
		}
		if err := a.Owns("", name, "localhost"); err != nil {
			t.Fatalf("round %d: user entry lost: %v", round, err)
		}
	}
}

func TestDryLedgerOverlayStaysInMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db-owned.json")
	base, _ := NewLedger(path)
	if err := base.Update(func(o *Owned) { o.Add(&o.DBs, "real") }); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	d := NewDryLedger(base)
	d.Assume(func(o *Owned) { o.Add(&o.DBs, "pretend"); o.Add(&o.Users, "u@localhost") })
	if err := d.Owns("pretend", "u", "localhost"); err != nil {
		t.Fatalf("overlay not seen: %v", err)
	}
	if err := d.Owns("real", "", ""); err != nil {
		t.Fatalf("persisted not seen: %v", err)
	}
	if err := base.Owns("pretend", "", ""); !errors.Is(err, ErrNotManaged) {
		t.Fatalf("overlay leaked into the persisted ledger: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("file changed: %s", after)
	}
}
