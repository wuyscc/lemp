// Package php installs PHP-FPM and owns the PHP ini layers and the user-chosen
// settings (port of init/modules/{php,phpini,phpcfg}.sh).
package php

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"meow/internal/core/distro"
)

// IniDefaults are the install-time values of the install layer.
const IniDefaults = "upload_max_filesize=64M post_max_size=72M max_execution_time=60 max_input_time=60 memory_limit=256M"

const userHeader = "; managed by meow: 'meow php set' edits this file; it loads after the tuned ini\n"

// Ini is the set of ini drop-ins meow owns, one per PHP version. PHP loads them
// in name order and the later file wins: tuning < install < user.
type Ini struct {
	D    distro.Distro
	Root string // prefix for every path (tests); "" = the real system
}

// File is the path of the layer (tuning|install|user) of ver; "" for an unknown layer.
func (i Ini) File(ver, layer string) string {
	var f string
	switch layer {
	case "tuning":
		f = "98-lemp-tuning.ini"
	case "install":
		f = "99-lemp.ini"
	case "user":
		f = "99-meow-user.ini"
	default:
		return ""
	}
	return filepath.Join(i.Root, i.D.PHPIniDir(ver), f)
}

// Default is the install-time value of key, "" when meow does not set it at install.
func (i Ini) Default(key string) string {
	for _, kv := range strings.Fields(IniDefaults) {
		k, v, _ := strings.Cut(kv, "=")
		if k == key {
			return v
		}
	}
	return ""
}

// WriteInstall (re)writes the install layer from IniDefaults.
func (i Ini) WriteInstall(ver string) error {
	var b strings.Builder
	b.WriteString("; managed by lemp\n")
	for _, kv := range strings.Fields(IniDefaults) {
		k, v, _ := strings.Cut(kv, "=")
		b.WriteString(k + " = " + v + "\n")
	}
	f := i.File(ver, "install")
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return fmt.Errorf("write install ini: %w", err)
	}
	if err := writeAtomic(f, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write install ini: %w", err)
	}
	return nil
}

// Get is the effective value of key: user layer, else install, else tuning;
// "" when none sets it. A layer whose value is empty falls through.
func (i Ini) Get(ver, key string) string {
	for _, layer := range []string{"user", "install", "tuning"} {
		f := i.File(ver, layer)
		if st, err := os.Stat(f); err != nil || !st.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if v := lookup(string(b), key); v != "" {
			return v
		}
	}
	return ""
}

// lookup mirrors the awk of phpini_get: the first line whose text before the
// first "=" (minus blanks before it) is key yields the text after the "=" with
// leading blanks removed; a line without "=" that equals key yields itself.
func lookup(content, key string) string {
	for _, line := range lines(content) {
		name := line
		if idx := strings.IndexByte(line, '='); idx >= 0 {
			name = strings.TrimRight(line[:idx], " \t")
		}
		if name != key {
			continue
		}
		if idx := strings.IndexByte(line, '='); idx >= 0 {
			return strings.TrimLeft(line[idx+1:], " \t")
		}
		return line
	}
	return ""
}

// lines splits content into lines the way awk reads records.
func lines(content string) []string {
	if content == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(content, "\n"), "\n")
}

// Set sets key in the user layer, created with its header on first use.
func (i Ini) Set(ver, key, value string) error {
	f := i.File(ver, "user")
	if st, err := os.Stat(f); err != nil || !st.Mode().IsRegular() {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return fmt.Errorf("create user ini: %w", err)
		}
		if err := writeAtomic(f, []byte(userHeader), 0o644); err != nil {
			return fmt.Errorf("create user ini: %w", err)
		}
	}
	if err := SetKey(f, key, value); err != nil {
		return fmt.Errorf("set %s: %w", key, err)
	}
	return nil
}

// SetKey is the one edit for ini-syntax files (drop-ins and FPM pools): the
// first line setting key, active or commented out, becomes "key = value";
// otherwise it is appended. Atomic; the file mode is kept.
func SetKey(path, key, value string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	ls := lines(string(b))
	done := false
	for n, line := range ls {
		idx := strings.IndexByte(line, '=')
		if idx < 0 {
			continue
		}
		s := strings.TrimLeft(line, "; \t\n\v\f\r")
		if idx2 := strings.IndexByte(s, '='); idx2 >= 0 {
			s = strings.TrimRight(s[:idx2], " \t\n\v\f\r")
		}
		if s == key {
			ls[n] = key + " = " + value
			done = true
			break
		}
	}
	if !done {
		ls = append(ls, key+" = "+value)
	}
	return writeAtomic(path, []byte(strings.Join(ls, "\n")+"\n"), st.Mode().Perm())
}

// writeAtomic writes data to path through a temp file in the same directory.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".meow-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	merr := os.Chmod(name, mode)
	for _, e := range []error{werr, cerr, merr} {
		if e != nil {
			os.Remove(name)
			return e
		}
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// WriteAtomic writes data to path through a temp file in the same directory
// and renames it into place with the given mode.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	return writeAtomic(path, data, mode)
}
