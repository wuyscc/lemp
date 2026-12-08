package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/sys"
)

// Store is meow's installed state: the key=value state file and the env.json
// contract the panel reads. Port of init/lib/state.sh.
type Store struct {
	Root         string           // prefixes default paths (tests); "" = real /
	EnvPath      string           // explicit env.json path; bypasses Root
	SitesRootEnv string           // value of MEOW_SITES_ROOT, passed in by the caller
	Version      string           // recorded by WriteInstalled
	Now          func() time.Time // nil = time.Now
}

func (s Store) File() string { return sys.NewRoot(s.Root).Path("etc/meow-lemp/state") }

func (s Store) EnvFile() string {
	if s.EnvPath != "" {
		return s.EnvPath
	}
	return sys.NewRoot(s.Root).Path("etc/lemp/env.json")
}

// Get returns the last value for key, or "" when unset or unreadable.
func (s Store) Get(key string) string {
	b, err := os.ReadFile(s.File())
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

// Set replaces or appends key in the state file. sites_root is also mirrored
// into an existing env.json (added if absent), leaving every other byte of it
// untouched. An env.json that is not a valid JSON object is an error, where
// bash would silently skip it.
func (s Store) Set(key, value string) error {
	if key == "sites_root" && !cleanPath(value) {
		return fmt.Errorf("sites_root %q must be a clean absolute path of plain characters", value)
	}
	var keep []string
	if b, err := os.ReadFile(s.File()); err == nil {
		for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			if l != "" && !strings.HasPrefix(l, key+"=") {
				keep = append(keep, l)
			}
		}
	}
	keep = append(keep, key+"="+value)
	if err := writeAtomic(s.File(), []byte(strings.Join(keep, "\n")+"\n")); err != nil {
		return err
	}
	if key != "sites_root" {
		return nil
	}
	b, err := os.ReadFile(s.EnvFile())
	if err != nil {
		return nil // no env.json (or unreadable): nothing to mirror
	}
	nb, err := setTopLevelString(b, "sites_root", value)
	if err != nil {
		return fmt.Errorf("update %s: %w", s.EnvFile(), err)
	}
	return writeAtomic(s.EnvFile(), nb)
}

// SitesRoot is the default base dir for new sites.
func (s Store) SitesRoot() string {
	if s.SitesRootEnv != "" {
		return s.SitesRootEnv
	}
	if r := s.Get("sites_root"); r != "" {
		return r
	}
	return "/var/www"
}

// WriteInstalled starts the state file at the end of an install; no-op when dry.
func (s Store) WriteInstalled(dry bool) error {
	if dry {
		return nil
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	out := fmt.Sprintf("installed=%s\nversion=%s\nsites_root=%s\n", now().Format("2006-01-02"), s.Version, s.SitesRoot())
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
	SitesRoot    string   `json:"sites_root"`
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
		SitesRoot: s.SitesRoot(), WebUser: in.WebUser, PHP: []envPHP{},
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

// UpdatePHP atomically updates the PHP list in env.json and updates env.PHP on success.
func (s Store) UpdatePHP(env *Env, phps []PHP) error {
	if env == nil {
		return errors.New("env is nil")
	}
	in := env.ToInput()
	in.PHP = phps
	if s.SitesRootEnv == "" && s.Get("sites_root") == "" && env.SitesRoot != "" {
		s.SitesRootEnv = env.SitesRoot
	}
	if err := s.WriteEnv(in); err != nil {
		return err
	}
	cp := make([]PHP, len(phps))
	copy(cp, phps)
	env.PHP = cp
	return nil
}

// setTopLevelString sets a top-level string key in a JSON object (like jq
// '.key = $v'), splicing bytes so every other byte is preserved. An existing
// key's value is replaced in place; a missing key is appended as the last key.
// Input that is not a valid JSON object is an error (bash silently skips it).
func setTopLevelString(b []byte, key, value string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	val := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	splice := func(start, end int, ins []byte) []byte {
		out := append([]byte{}, b[:start]...)
		out = append(out, ins...)
		return append(out, b[end:]...)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	lastEnd, n := int(dec.InputOffset()), 0
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		end := int(dec.InputOffset())
		if kt.(string) == key {
			return splice(end-len(raw), end, val), nil
		}
		lastEnd = end
		n++
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	kv, _ := json.Marshal(key)
	ins := append(append(kv, ':'), val...)
	if n > 0 {
		ins = append([]byte{','}, ins...)
	}
	return splice(lastEnd, lastEnd, ins), nil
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
