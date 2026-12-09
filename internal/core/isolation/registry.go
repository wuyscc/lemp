package isolation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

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

// Registry is the root-only list of isolated sites, the source of truth for
// which user a site runs as. It re-reads the file on every use because the CLI
// and the panel helper are separate processes.
type Registry struct{ Path string }

// RegistryAt is the registry of the host under root ("" = real /).
func RegistryAt(root string) Registry {
	return Registry{Path: sys.NewRoot(root).Path("etc/meow-lemp/sites.json")}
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

// List returns every entry sorted by domain. A missing file is empty; a file
// of another version is an error, so it is never rewritten with data lost. No
// lock is needed because saves are atomic renames.
func (r Registry) List() ([]Entry, error) {
	b, err := os.ReadFile(r.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f registryFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s is corrupt: %w", r.Path, err)
	}
	if f.Version != registryVersion {
		return nil, fmt.Errorf("%s has unsupported version %d", r.Path, f.Version)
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
				return nil, fmt.Errorf("user %s already belongs to %s", e.User, other.Domain)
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

// update is a read-modify-write that no other writer can interleave.
func (r Registry) update(change func([]Entry) ([]Entry, error)) error {
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	sites, err := r.List()
	if err != nil {
		return err
	}
	sites, err = change(sites)
	if err != nil {
		return err
	}
	slices.SortFunc(sites, byDomain)
	b, err := json.MarshalIndent(registryFile{Version: registryVersion, Sites: sites}, "", "  ")
	if err != nil {
		return err
	}
	return sys.WriteFile(r.Path, append(b, '\n'), 0o600)
}

// lock flocks <Path>.lock (never deleted): the registry itself is replaced on
// every save, and the installer already flocks its directory.
func (r Registry) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(r.Path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil // closing drops the flock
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
