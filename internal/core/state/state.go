package state

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
)

// stateLockWait bounds the wait for the state lock in every caller (CLI,
// helper RPC and helper job alike).
const stateLockWait = 30 * time.Second

// Store is meow's installed state: the key=value state file and the env.json
// contract the panel reads. Port of init/lib/state.sh.
type Store struct {
	Root     string           // prefixes default paths (tests); "" = real /
	FilePath string           // explicit state file path; bypasses Root
	EnvPath  string           // explicit env.json path; bypasses Root
	Version  string           // recorded by WriteInstalled
	Now      func() time.Time // nil = time.Now
}

func (s Store) File() string {
	if s.FilePath != "" {
		return s.FilePath
	}
	return sys.NewRoot(s.Root).Path("etc/meow-lemp/state")
}

func (s Store) EnvFile() string {
	if s.EnvPath != "" {
		return s.EnvPath
	}
	return sys.NewRoot(s.Root).Path("etc/lemp/env.json")
}

// Get returns the last value for key, or "" when unset or unreadable.
func (s Store) Get(key string) string { return ReadKey(s.File(), key) }

// ReadKey returns the last value for key in the state file at file, or ""
// when unset or unreadable. The panel helper reads its configured state file
// through it, so both parse the file the same way.
func ReadKey(file, key string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	val := ""
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			val = v
		}
	}
	return val
}

// lockState takes the state lock, which guards read-modify-writes of the
// state file and env.json. It uses a fresh context.Background() on purpose:
// the state lock ranks innermost, so its order check fails only when a lock
// is taken under it, and these critical sections call nothing that locks.
// That keeps callers of Set and friends free of a ctx parameter.
func (s Store) lockState() (func(), error) {
	_, release, err := hostlock.Acquire(context.Background(), hostlock.State(s.Root), hostlock.Options{Wait: stateLockWait})
	if err != nil {
		return nil, err
	}
	return release, nil
}

// Set replaces or appends key in the state file under the state lock.
func (s Store) Set(key, value string) error {
	release, err := s.lockState()
	if err != nil {
		return err
	}
	defer release()
	return s.setLocked(key, value)
}

// Unset removes key from the state file under the state lock.
func (s Store) Unset(key string) error {
	release, err := s.lockState()
	if err != nil {
		return err
	}
	defer release()
	return s.unsetLocked(key)
}

// SetIfUnset records key only when it has no value yet (missing or empty, as
// Get reports it). It returns whether it wrote, so of several concurrent
// callers exactly one wins.
func (s Store) SetIfUnset(key, value string) (bool, error) {
	release, err := s.lockState()
	if err != nil {
		return false, err
	}
	defer release()
	if s.Get(key) != "" {
		return false, nil
	}
	if err := s.setLocked(key, value); err != nil {
		return false, err
	}
	return true, nil
}

func (s Store) setLocked(key, value string) error {
	var keep []string
	if b, err := os.ReadFile(s.File()); err == nil {
		for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			if l != "" && !strings.HasPrefix(l, key+"=") {
				keep = append(keep, l)
			}
		}
	}
	keep = append(keep, key+"="+value)
	return writeAtomic(s.File(), []byte(strings.Join(keep, "\n")+"\n"))
}

func (s Store) unsetLocked(key string) error {
	b, err := os.ReadFile(s.File())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if l != "" && !strings.HasPrefix(l, key+"=") {
			keep = append(keep, l)
		}
	}
	body := ""
	if len(keep) > 0 {
		body = strings.Join(keep, "\n") + "\n"
	}
	return writeAtomic(s.File(), []byte(body))
}

// WriteInstalled starts the state file at the end of an install; no-op when
// dry. It takes the state lock so it never interleaves with a Set.
func (s Store) WriteInstalled(dry bool) error {
	if dry {
		return nil
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	out := fmt.Sprintf("installed=%s\nversion=%s\n", now().Format("2006-01-02"), s.Version)
	release, err := s.lockState()
	if err != nil {
		return err
	}
	defer release()
	return writeAtomic(s.File(), []byte(out))
}

// EnvInput is everything env.json records. PHP entries arrive with their
// distro-specific paths already resolved.
type EnvInput struct {
	Family, OSID, OSVersion, NginxDir, WebUser, DBEngine, DBService string
	PHP                                                             []PHP
}

type envPHP struct {
	Ver        string `json:"ver"`
	FPMService string `json:"fpm_service"`
	FPMBin     string `json:"fpm_bin"`
	PoolDir    string `json:"pool_dir"`
	IniDir     string `json:"ini_dir"`
	SockDir    string `json:"sock_dir"`
}

type envDB struct {
	Engine  string `json:"engine"`
	Service string `json:"service"`
}

type envOut struct {
	Family       string   `json:"family"`
	OS           string   `json:"os"`
	NginxConfDir string   `json:"nginx_conf_dir"`
	WebUser      string   `json:"web_user"`
	PHP          []envPHP `json:"php"`
	DB           *envDB   `json:"db"`
}

// WriteEnv writes env.json, compact, in the schema and key order the panel expects.
func (s Store) WriteEnv(in EnvInput) error {
	body, err := s.encodeEnv(in)
	if err != nil {
		return err
	}
	return writeAtomic(s.EnvFile(), body)
}

func (s Store) encodeEnv(in EnvInput) ([]byte, error) {
	o := envOut{
		Family: in.Family, OS: in.OSID + " " + in.OSVersion, NginxConfDir: in.NginxDir,
		WebUser: in.WebUser, PHP: []envPHP{},
	}
	for _, p := range in.PHP {
		// An entry without a version is the bash loop's empty-string artifact
		// (PHP_VERSIONS=()); it must not become a bogus php[] element.
		if p.Ver == "" {
			continue
		}
		o.PHP = append(o.PHP, envPHP(p))
	}
	if in.DBEngine != "" {
		svc := in.DBService
		if svc == "" {
			svc = in.DBEngine
		}
		o.DB = &envDB{in.DBEngine, svc}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(o); err != nil {
		return nil, err
	}
	// Validate exactly as Load will, so the panel can read this environment.
	if _, err := parseEnv(s.EnvFile(), buf.Bytes()); err != nil {
		return nil, fmt.Errorf("refusing to write %s: %w", s.EnvFile(), err)
	}
	return buf.Bytes(), nil
}

// LoadEnv reads and validates env.json.
func (s Store) LoadEnv() (*Env, error) {
	if _, err := os.Stat(s.EnvFile()); errors.Is(err, os.ErrNotExist) {
		//lint:ignore ST1005 message text is specified by the bash original
		return nil, fmt.Errorf("No %s - run 'meow install' first.", s.EnvFile())
	}
	return Load(s.EnvFile())
}

// ToInput converts an Env back into an EnvInput for WriteEnv.
func (e *Env) ToInput() EnvInput {
	osID, osVer, _ := strings.Cut(e.OS, " ")
	phps := make([]PHP, len(e.PHP))
	copy(phps, e.PHP)
	return EnvInput{
		Family:    e.Family,
		OSID:      osID,
		OSVersion: osVer,
		NginxDir:  e.NginxConfDir,
		WebUser:   e.WebUser,
		DBEngine:  e.DB.Engine,
		DBService: e.DB.Service,
		PHP:       phps,
	}
}

// UpdatePHPList re-reads env.json under the state lock, replaces its PHP list
// with edit(fresh list), writes it atomically and returns the updated Env.
// edit gets a copy it may modify; an edit error aborts without writing. Use
// it to apply a change as a delta on the current file rather than writing a
// list built from a possibly stale Env. edit runs while the state lock is
// held, so it must not take a lock (state or any other) or do slow work.
func (s Store) UpdatePHPList(edit func([]PHP) ([]PHP, error)) (*Env, error) {
	release, err := s.lockState()
	if err != nil {
		return nil, err
	}
	defer release()
	fresh, err := s.LoadEnv()
	if err != nil {
		return nil, err
	}
	in := fresh.ToInput()
	phps, err := edit(in.PHP)
	if err != nil {
		return nil, err
	}
	in.PHP = phps
	if err := s.WriteEnv(in); err != nil {
		return nil, err
	}
	return s.LoadEnv()
}

// UpdatePHP replaces the PHP list in env.json with phps and updates env.PHP on
// success. It is a whole-list overwrite that can drop a concurrent change made
// since env was read; it is kept only for compatibility. Use UpdatePHPList,
// which edits the fresh list.
func (s Store) UpdatePHP(env *Env, phps []PHP) error {
	if env == nil {
		return errors.New("env is nil")
	}
	if _, err := s.UpdatePHPList(func([]PHP) ([]PHP, error) { return phps, nil }); err != nil {
		return err
	}
	cp := make([]PHP, len(phps))
	copy(cp, phps)
	env.PHP = cp
	return nil
}

// writeAtomic writes data to path via a temp file and rename, creating the
// directory (0755). The file keeps the permission bits of an existing file at
// path, else 0644. Ownership is not preserved (callers run as root and the
// files are root-owned).
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
