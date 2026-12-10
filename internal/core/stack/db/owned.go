package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"sync"
	"syscall"

	"meow/internal/core/hostdb"
)

// OwnedFile is where the databases and accounts created through meow (CLI,
// panel helper, Provision) are recorded. The path is fixed by the callers, never taken
// from env or requests.
const OwnedFile = hostdb.Path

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

// LoadOwned reads one consistent snapshot from the shared SQLite ledger.
func LoadOwned(path string) (Owned, error) {
	conn, err := hostdb.OpenRegistry(path)
	if conn == nil {
		return Owned{DBs: []string{}, Users: []string{}}, err
	}
	defer conn.Close()
	return readOwned(conn)
}

// LoadLegacyOwned reads the pre-SQLite registry during cutover.
func LoadLegacyOwned(path string) (Owned, error) {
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
	if err := dec.Decode(&o); err != nil || dec.Decode(new(any)) != io.EOF || o.DBs == nil || o.Users == nil {
		return o, fmt.Errorf("helper: %s is corrupt", path)
	}
	return o, nil
}

// SaveOwned replaces the recorded databases and users in one transaction.
func SaveOwned(path string, o Owned) error {
	return (&Ledger{Path: path}).Update(func(current *Owned) { *current = o })
}

// Ledger represents the ownership table shared by CLI and helper processes.
// Each write starts an immediate SQLite transaction before reading the ledger.
type Ledger struct{ Path string }

// NewLedger checks that path is loadable (missing is fine) and returns the Ledger.
func NewLedger(path string) (*Ledger, error) {
	if _, err := LoadOwned(path); err != nil {
		return nil, err
	}
	return &Ledger{Path: path}, nil
}

func (l *Ledger) Snapshot() (Owned, error) { return LoadOwned(l.Path) }

func (l *Ledger) Update(change func(*Owned)) error {
	if err := hostdb.InitializeAt(context.Background(), l.Path); err != nil {
		return err
	}
	conn, err := hostdb.Open(l.Path, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	owned, err := readOwned(tx)
	if err != nil {
		return err
	}
	change(&owned)
	if err := WriteOwned(tx, owned); err != nil {
		return err
	}
	return tx.Commit()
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

type ownedReader interface {
	Query(string, ...any) (*sql.Rows, error)
}

func readOwned(conn ownedReader) (Owned, error) {
	out := Owned{DBs: []string{}, Users: []string{}}
	rows, err := conn.Query("SELECT kind, name FROM owned_resources ORDER BY rowid")
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name string
		if err := rows.Scan(&kind, &name); err != nil {
			return out, err
		}
		if kind == "database" {
			out.DBs = append(out.DBs, name)
		} else {
			out.Users = append(out.Users, name)
		}
	}
	return out, rows.Err()
}

// WriteOwned replaces the ledger inside the caller's transaction.
func WriteOwned(tx *sql.Tx, o Owned) error {
	if _, err := tx.Exec("DELETE FROM owned_resources"); err != nil {
		return err
	}
	for _, group := range []struct {
		kind  string
		names []string
	}{{"database", o.DBs}, {"user", o.Users}} {
		for _, name := range group.names {
			if _, err := tx.Exec("INSERT INTO owned_resources (kind, name) VALUES (?, ?)", group.kind, name); err != nil {
				return err
			}
		}
	}
	return nil
}
