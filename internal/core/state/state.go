package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Store is meow's installed state: the key=value state file and the env.json
// contract the panel reads. Port of init/lib/state.sh.
type Store struct {
	Root         string           // prefixes both paths (tests); "" = real /
	SitesRootEnv string           // value of MEOW_SITES_ROOT, passed in by the caller
	Version      string           // recorded by WriteInstalled
	Now          func() time.Time // nil = time.Now
}

func (s Store) File() string    { return s.Root + "/etc/meow-lemp/state" }
func (s Store) EnvFile() string { return s.Root + "/etc/lemp/env.json" }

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
// into an existing env.json, leaving every other byte of it untouched.
func (s Store) Set(key, value string) error {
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
	nb, err := replaceTopLevelString(b, "sites_root", value)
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
	o := envOut{
		Family: in.Family, OS: in.OSID + " " + in.OSVersion, NginxConfDir: in.NginxDir,
		SitesRoot: s.SitesRoot(), WebUser: in.WebUser, PHP: []envPHP{},
	}
	for _, p := range in.PHP {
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
		return err
	}
	return writeAtomic(s.EnvFile(), buf.Bytes())
}

// LoadEnv reads and validates env.json.
func (s Store) LoadEnv() (*Env, error) {
	if _, err := os.Stat(s.EnvFile()); errors.Is(err, os.ErrNotExist) {
		//lint:ignore ST1005 message text is specified by the bash original
		return nil, fmt.Errorf("No %s - run 'meow install' first.", s.EnvFile())
	}
	return Load(s.EnvFile())
}

// replaceTopLevelString swaps the value of a top-level key in a JSON object,
// splicing bytes so key order and every other field are preserved.
func replaceTopLevelString(b []byte, key, value string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		if kt.(string) != key {
			continue
		}
		end := int(dec.InputOffset())
		start := end - len(raw)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(value); err != nil {
			return nil, err
		}
		out := append([]byte{}, b[:start]...)
		out = append(out, bytes.TrimSuffix(buf.Bytes(), []byte("\n"))...)
		return append(out, b[end:]...), nil
	}
	if _, err := dec.Token(); err != nil && err != io.EOF {
		return nil, err
	}
	return nil, fmt.Errorf("no %q key", key)
}

// writeAtomic writes data to path via a temp file and rename, creating the
// directory (0755) and leaving the file 0644.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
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
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
