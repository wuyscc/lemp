package secrets

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"

	"meow/internal/core/sys"
)

// StoreContext binds the credentials file to its purpose.
const StoreContext = "credentials.enc/v1"

// Default paths for the root-owned credentials store, sealing key, and
// legacy plaintext credentials file.
const (
	DefaultStorePath     = "/root/.meow-lemp/credentials.enc"
	DefaultKeyPath       = "/etc/meow-lemp/credentials.key"
	DefaultPlaintextPath = "/root/.meow-lemp/credentials"
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Store is an encrypted name=value credentials file: a sealed JSON object bound
// to StoreContext. A missing file is an empty store.
type Store struct {
	Path          string // credentials.enc
	Sealer        *Sealer
	PlaintextPath string // optional legacy plaintext file; if it exists, Set also appends key=value

	mu sync.Mutex
}

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("invalid credential name %q", name)
	}
	return nil
}

func (s *Store) load() (map[string]string, error) {
	raw, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.Sealer.OpenCtx(StoreContext, raw)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", s.Path, err)
	}
	m := map[string]string{}
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", s.Path, err)
	}
	if m == nil { // sealed JSON "null"
		m = map[string]string{}
	}
	return m, nil
}

// rename is a seam so tests can fail save after the temp file exists.
var rename = os.Rename

func (s *Store) save(m map[string]string) error {
	plain, err := json.Marshal(m)
	if err != nil {
		return err
	}
	sealed, err := s.Sealer.SealCtx(StoreContext, plain)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.Path)
	if err := ensureDir(dir); err != nil {
		return err
	}
	return sys.WriteFileWith(s.Path, sealed, 0o600, sys.WriteOptions{
		SyncDir: true,
		Rename:  rename,
	})
}

// ensureDir creates dir 0700 and tightens an existing one: the directory
// holds the sealed store and its lock, and an older looser mode (for example
// from the bash tooling) should not stay readable by other users.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// lock takes the in-process mutex and an exclusive flock on <Path>.lock (never
// deleted) so writers in other processes cannot interleave a read-modify-write.
// The returned func releases both.
func (s *Store) lock() (func(), error) {
	s.mu.Lock()
	if err := ensureDir(filepath.Dir(s.Path)); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	f, err := os.OpenFile(s.Path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		f.Close()
		s.mu.Unlock()
		return nil, err
	}
	return func() { f.Close(); s.mu.Unlock() }, nil // closing drops the flock
}

// List returns the sorted credential names, never values.
func (s *Store) List() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.load()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	return names, nil
}

// Get returns the value for name and whether it exists.
func (s *Store) Get(name string) (string, bool, error) {
	if err := checkName(name); err != nil {
		return "", false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.load()
	if err != nil {
		return "", false, err
	}
	v, ok := m[name]
	return v, ok, nil
}

// Set stores name=value, resealing the whole file with a fresh nonce.
func (s *Store) Set(name, value string) error {
	return s.set(name, value, true)
}

// SetPrivate stores an encrypted value without the legacy plaintext mirror.
func (s *Store) SetPrivate(name, value string) error {
	return s.set(name, value, false)
}

func (s *Store) set(name, value string, mirror bool) error {
	if err := checkName(name); err != nil {
		return err
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	m, err := s.load()
	if err != nil {
		return err
	}
	m[name] = value
	if err := s.save(m); err != nil {
		return err
	}
	if mirror {
		return s.appendPlaintext(name, value)
	}
	return nil
}

// appendPlaintext appends name=value to PlaintextPath when it already exists on
// disk (e.g. while a legacy -meow-bin panel is still installed). It never
// creates a new plaintext file.
func (s *Store) appendPlaintext(name, value string) error {
	if s.PlaintextPath == "" {
		return nil
	}
	f, err := os.OpenFile(s.PlaintextPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "%s=%s\n", name, value)
	if cerr := f.Chmod(0o600); werr == nil {
		werr = cerr
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// Delete removes name; a missing name is not an error.
func (s *Store) Delete(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	m, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := m[name]; !ok {
		return nil
	}
	delete(m, name)
	return s.save(m)
}

// Import reads bash `key=value` lines (blank lines and # comments skipped, the
// value is everything after the first '=', later duplicates win) and stores
// them in one write. It returns the number of lines imported and does not
// delete the plaintext file.
func (s *Store) Import(plaintextPath string) (int, error) {
	f, err := os.Open(plaintextPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	type kv struct{ k, v string }
	var items []kv
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return 0, fmt.Errorf("import: line without '=': not key=value")
		}
		if err := checkName(k); err != nil {
			return 0, err
		}
		items = append(items, kv{k, v})
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	unlock, err := s.lock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	m, err := s.load()
	if err != nil {
		return 0, err
	}
	for _, it := range items {
		m[it.k] = it.v
	}
	if len(items) == 0 {
		return 0, nil
	}
	if err := s.save(m); err != nil {
		return 0, err
	}
	return len(items), nil
}

const passChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// RandPass returns n random [A-Za-z0-9] characters (24 when n <= 0), drawn
// with rejection sampling so there is no modulo bias.
func RandPass(n int) (string, error) {
	if n <= 0 {
		n = 24
	}
	out := make([]byte, 0, n)
	buf := make([]byte, 64)
	const limit = 256 - 256%len(passChars) // 248
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) < limit && len(out) < n {
				out = append(out, passChars[int(b)%len(passChars)])
			}
		}
	}
	return string(out), nil
}
