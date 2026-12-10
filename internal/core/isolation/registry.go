package isolation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"meow/internal/core/hostdb"
	"meow/internal/core/sys"
)

// Entry is one isolated site.
type Entry struct {
	Domain      string `json:"domain"`
	ID          string `json:"id"`
	User        string `json:"user"`
	UID         int    `json:"uid"`
	GID         int    `json:"gid"`
	State       string `json:"state"`
	CreationKey string `json:"creation_key,omitempty"`
}

// An entry stays in StateProvisioning until the whole site has been created.
const (
	StateProvisioning = "provisioning"
	StateActive       = "active"
)

const registryVersion = 1

type registryFile struct {
	Version int     `json:"version"`
	Sites   []Entry `json:"sites"`
}

// Registry is the shared SQLite record of which user each isolated site runs as.
type Registry struct{ Path string }

// RegistryAt is the registry of the host under root ("" = real /).
func RegistryAt(root string) Registry {
	return Registry{Path: sys.NewRoot(root).Path(hostdb.Path)}
}

// Get returns the entry of domain and whether it is registered.
func (r Registry) Get(domain string) (Entry, bool, error) {
	sites, err := r.List()
	if err != nil {
		return Entry{}, false, err
	}
	i := slices.IndexFunc(sites, func(e Entry) bool { return e.Domain == domain })
	if i < 0 {
		return Entry{}, false, nil
	}
	return sites[i], true, nil
}

// List returns every entry sorted by domain.
func (r Registry) List() ([]Entry, error) {
	db, err := hostdb.OpenRegistry(r.Path)
	if db == nil {
		return nil, err
	}
	defer db.Close()
	return readEntries(db)
}

// LoadLegacyRegistry reads the pre-SQLite registry during cutover.
func LoadLegacyRegistry(path string) ([]Entry, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f registryFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s is corrupt: %w", path, err)
	}
	if f.Version != registryVersion {
		return nil, fmt.Errorf("%s has unsupported version %d", path, f.Version)
	}
	slices.SortFunc(f.Sites, byDomain)
	return f.Sites, nil
}

// Put inserts or replaces the entry of e.Domain. It refuses a user that
// another domain holds, since sharing one would end the isolation.
func (r Registry) Put(e Entry) error {
	return r.save(e, false)
}

func (r Registry) reserve(e Entry) error {
	return r.save(e, true)
}

var errUserReserved = errors.New("user name is already reserved")

func (r Registry) save(e Entry, reserve bool) error {
	if err := e.validate(); err != nil {
		return err
	}
	return r.update(func(sites []Entry) ([]Entry, error) {
		for _, other := range sites {
			if reserve && other.Domain == e.Domain {
				return nil, fmt.Errorf("%s already has an isolated site account", e.Domain)
			}
			if other.User == e.User && other.Domain != e.Domain {
				return nil, fmt.Errorf("user %s already belongs to %s: %w", e.User, other.Domain, errUserReserved)
			}
		}
		return append(without(sites, e.Domain), e), nil
	})
}

// validate keeps out entries that root must not act on. A site still being
// provisioned has no UID until its account exists.
func (e Entry) validate() error {
	if _, err := PathsFor("", e.Domain); err != nil {
		return err
	}
	switch {
	case !ValidUser(e.User):
		return fmt.Errorf("invalid user %q", e.User)
	case e.CreationKey != "" && !ValidCreationKey(e.CreationKey):
		return errors.New("invalid site creation key")
	case e.State != StateProvisioning && e.State != StateActive:
		return fmt.Errorf("invalid state %q", e.State)
	case e.State == StateActive && e.UID <= 0:
		return fmt.Errorf("active site %s has no UID", e.Domain)
	}
	return nil
}

// Delete removes the entry of domain; an unknown domain is not an error and
// writes nothing, so a host without isolated sites gains no files.
func (r Registry) Delete(domain string) error {
	if _, ok, err := r.Get(domain); err != nil || !ok {
		return err
	}
	return r.update(func(sites []Entry) ([]Entry, error) {
		return without(sites, domain), nil
	})
}

func byDomain(a, b Entry) int { return strings.Compare(a.Domain, b.Domain) }

func without(sites []Entry, domain string) []Entry {
	return slices.DeleteFunc(sites, func(e Entry) bool { return e.Domain == domain })
}

// PoolHolder returns the isolated site whose PHP pool file has the name that
// domain's own pool would have: meow-<d>.conf is both the pool of isolated <d>
// and the installer pool of an ordinary site meow-<d>. Any state counts, as a
// half-made site may already have its pool.
func (r Registry) PoolHolder(domain string) (string, bool, error) {
	d, ok := strings.CutPrefix(domain, "meow-")
	if !ok {
		return "", false, nil
	}
	if _, ok, err := r.Get(d); err != nil || !ok {
		return "", false, err
	}
	return d, true, nil
}

type registryReader interface {
	Query(string, ...any) (*sql.Rows, error)
}

func readEntries(db registryReader) ([]Entry, error) {
	rows, err := db.Query("SELECT domain, id, account, uid, gid, state, creation_key FROM isolated_sites ORDER BY domain")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Domain, &e.ID, &e.User, &e.UID, &e.GID, &e.State, &e.CreationKey); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// WriteEntries replaces the isolation registry inside the caller's transaction.
func WriteEntries(tx *sql.Tx, entries []Entry) error {
	if _, err := tx.Exec("DELETE FROM isolated_sites"); err != nil {
		return err
	}
	for _, e := range entries {
		if err := e.validate(); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO isolated_sites (domain, id, account, uid, gid, state, creation_key) VALUES (?, ?, ?, ?, ?, ?, ?)",
			e.Domain, e.ID, e.User, e.UID, e.GID, e.State, e.CreationKey); err != nil {
			return err
		}
	}
	return nil
}

// update takes SQLite's write lock before reading the registry.
func (r Registry) update(change func([]Entry) ([]Entry, error)) error {
	if err := hostdb.InitializeAt(context.Background(), r.Path); err != nil {
		return err
	}
	db, err := hostdb.Open(r.Path, false)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	entries, err := readEntries(tx)
	if err != nil {
		return err
	}
	entries, err = change(entries)
	if err != nil {
		return err
	}
	if err := WriteEntries(tx, entries); err != nil {
		return err
	}
	return tx.Commit()
}
