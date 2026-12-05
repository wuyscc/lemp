package secrets

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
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
)

// StoreContext binds the credentials file to its purpose.
const StoreContext = "credentials.enc/v1"

var nameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Store is an encrypted name=value credentials file: a sealed JSON object bound
// to StoreContext. A missing file is an empty store.
type Store struct {
	Path   string // credentials.enc
	Sealer *Sealer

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
	return m, nil
}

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
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var suf [8]byte
	if _, err := rand.Read(suf[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(s.Path)+".tmp-"+hex.EncodeToString(suf[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(sealed)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, s.Path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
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
	if err := checkName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.load()
	if err != nil {
		return err
	}
	m[name] = value
	return s.save(m)
}

// Delete removes name; a missing name is not an error.
func (s *Store) Delete(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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
	s.mu.Lock()
	defer s.mu.Unlock()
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
