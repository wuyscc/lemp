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
// other's changes. Updates are read-modify-write under a process-local lock;
// two processes writing in the same instant could lose one entry (a lost
// entry only makes meow refuse to touch that object, never the reverse).
type Ledger struct {
	Path string
	mu   sync.Mutex
	// assumed holds changes a dry-run pretends to have made, in memory only,
	// so a later step of the same run (create user, then grant) previews cleanly.
	assumed Owned
}

// Assume applies change to the in-memory overlay only; nothing is written.
func (l *Ledger) Assume(change func(*Owned)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(&l.assumed)
}

// NewLedger checks that path is loadable (missing is fine) and returns the Ledger.
func NewLedger(path string) (*Ledger, error) {
	if _, err := LoadOwned(path); err != nil {
		return nil, err
	}
	return &Ledger{Path: path}, nil
}

// Snapshot returns the current content.
func (l *Ledger) Snapshot() (Owned, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return LoadOwned(l.Path)
}

// Update applies change to the freshly loaded content and saves it.
func (l *Ledger) Update(change func(*Owned)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	o, err := LoadOwned(l.Path)
	if err != nil {
		return err
	}
	change(&o)
	return SaveOwned(l.Path, o)
}

// Owns refuses a database or account that was not created through meow.
// Empty db or user skips that part.
func (l *Ledger) Owns(db, user, host string) error {
	if l == nil {
		return ErrNotManaged
	}
	o, err := l.Snapshot()
	if err != nil {
		return &OwnedWriteError{err}
	}
	l.mu.Lock()
	has := func(db, user, host string) bool {
		return (db == "" || slices.Contains(o.DBs, db) || slices.Contains(l.assumed.DBs, db)) &&
			(user == "" || slices.Contains(o.Users, OwnedUser(user, host)) || slices.Contains(l.assumed.Users, OwnedUser(user, host)))
	}(db, user, host)
	l.mu.Unlock()
	if !has {
		return ErrNotManaged
	}
	return nil
}
