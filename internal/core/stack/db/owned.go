package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
)

// OwnedFile is where the databases and accounts created through meow (CLI,
// panel helper, Provision) are recorded. Fixed by the callers, never taken
// from env or requests.
const OwnedFile = "/var/lib/lemp/db-owned.json"

// Owned lists what meow created. Users are "name@host".
type Owned struct {
	DBs   []string `json:"dbs"`
	Users []string `json:"users"`
}

// OwnedUser is the Owned.Users key of an account.
func OwnedUser(user, host string) string { return user + "@" + host }

func (o *Owned) Add(list *[]string, v string) {
	if !slices.Contains(*list, v) {
		*list = append(*list, v)
	}
}

func (o *Owned) Remove(list *[]string, v string) {
	*list = slices.DeleteFunc(*list, func(x string) bool { return x == v })
}

// LoadOwned reads the ownership file. A missing file is empty; anything that
// is not a regular file owned by the caller's euid with no group/other
// access, or does not parse strictly, is an error.
func LoadOwned(path string) (Owned, error) {
	o := Owned{DBs: []string{}, Users: []string{}}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || st == nil || int(st.Uid) != os.Geteuid() || fi.Mode().Perm()&0o077 != 0 {
		return o, fmt.Errorf("helper: %s must be a regular file owned by uid %d with mode 0600", path, os.Geteuid())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return o, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil || dec.More() || o.DBs == nil || o.Users == nil {
		return o, fmt.Errorf("helper: %s is corrupt", path)
	}
	return o, nil
}

// SaveOwned writes o atomically (temp file 0600 + fsync + rename).
func SaveOwned(path string, o Owned) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// Ledger is the ownership file as seen by one process. It re-reads the file
// on every use, so the CLI and the helper (separate processes) see each
// other's changes. Update is an atomic read-modify-write: a process-local
// mutex serialises goroutines and an advisory flock on the ledger's directory
// serialises processes (and Ledger instances). The lock is taken on the
// directory, not on the file (which is replaced by rename on every save) and
// not on a sibling lock file (which would be a leftover in the directory).
// Without it two writers could lose an entry, or a stale write could bring
// back a removed one so a later same-name create wrongly looks owned.
type Ledger struct {
	Path string
	mu   sync.Mutex
}

// NewLedger checks that path is loadable (missing is fine) and returns the Ledger.
func NewLedger(path string) (*Ledger, error) {
	if _, err := LoadOwned(path); err != nil {
		return nil, err
	}
	return &Ledger{Path: path}, nil
}

// lockDir takes the exclusive cross-process lock; the returned func releases it.
func (l *Ledger) lockDir() (func(), error) {
	d, err := os.Open(filepath.Dir(l.Path))
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		d.Close()
		return nil, err
	}
	return func() { d.Close() }, nil // closing drops the flock
}

// Snapshot returns the current content (one consistent read; saves are
// atomic renames, so no lock is needed).
func (l *Ledger) Snapshot() (Owned, error) { return LoadOwned(l.Path) }

// Update applies change to the freshly loaded content and saves it, atomically
// with respect to every other Update on this path.
func (l *Ledger) Update(change func(*Owned)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	unlock, err := l.lockDir()
	if err != nil {
		return err
	}
	defer unlock()
	o, err := LoadOwned(l.Path)
	if err != nil {
		return err
	}
	change(&o)
	return SaveOwned(l.Path, o)
}

// Owns refuses a database or account that was not created through meow.
// Empty db or user skips that part. It decides on one snapshot.
func (l *Ledger) Owns(db, user, host string) error {
	if l == nil {
		return ErrNotManaged
	}
	o, err := l.Snapshot()
	if err != nil {
		return &OwnedWriteError{err}
	}
	return o.owns(db, user, host)
}

func (o Owned) owns(db, user, host string) error {
	if (db == "" || slices.Contains(o.DBs, db)) &&
		(user == "" || slices.Contains(o.Users, OwnedUser(user, host))) {
		return nil
	}
	return ErrNotManaged
}

// Ownership is what Server needs from a ledger: the persisted Ledger in a real
// run, a DryLedger in a dry-run.
type Ownership interface {
	Owns(db, user, host string) error
	Snapshot() (Owned, error)
	Update(change func(*Owned)) error
}

// Assumer is the dry-run capability of an Ownership: record changes a dry-run
// pretends to have made, in memory only. Server requires it in dry-run.
type Assumer interface {
	Assume(change func(*Owned))
}

// DryLedger is the ledger of a dry-run: reads see the persisted content plus
// the changes the run pretends to have made, which live in memory only, so a
// later step of the same run (create user, then grant) previews cleanly.
// Update is not offered, so nothing can reach the file through it.
type DryLedger struct {
	base *Ledger

	mu      sync.Mutex
	assumed Owned
}

// NewDryLedger overlays base without ever writing to it.
func NewDryLedger(base *Ledger) *DryLedger { return &DryLedger{base: base} }

// Assume applies change to the in-memory overlay only.
func (d *DryLedger) Assume(change func(*Owned)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change(&d.assumed)
}

// Snapshot returns the persisted content only, as in a real run.
func (d *DryLedger) Snapshot() (Owned, error) { return d.base.Snapshot() }

// Update must not persist in a dry-run; it records into the overlay.
func (d *DryLedger) Update(change func(*Owned)) error { d.Assume(change); return nil }

// Owns reads persisted plus assumed, each as one snapshot.
func (d *DryLedger) Owns(db, user, host string) error {
	o, err := d.base.Snapshot()
	if err != nil {
		return &OwnedWriteError{err}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	m := Owned{DBs: append(slices.Clone(o.DBs), d.assumed.DBs...), Users: append(slices.Clone(o.Users), d.assumed.Users...)}
	return m.owns(db, user, host)
}
