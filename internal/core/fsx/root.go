// Package fsx provides filesystem path helpers for host and test roots.
package fsx

import (
	"os"
	"path/filepath"
)

// Root represents a filesystem root directory ("/" on a live host, or a
// temporary directory in tests). The zero value Root{} defaults to "/".
type Root struct {
	dir string
}

// NewRoot returns a Root for dir. An empty dir defaults to "/"; otherwise dir
// is cleaned with filepath.Clean.
func NewRoot(dir string) Root {
	if dir == "" {
		return Root{dir: "/"}
	}
	return Root{dir: filepath.Clean(dir)}
}

// String returns the root directory path, defaulting to "/" on a zero-value Root.
func (r Root) String() string {
	if r.dir == "" {
		return "/"
	}
	return r.dir
}

// IsHost reports whether r refers to the live host root ("/").
func (r Root) IsHost() bool {
	return r.String() == "/"
}

// Path joins rel onto r using filepath.Join so both leading-slash and relative
// paths resolve cleanly under r without producing double slashes.
func (r Root) Path(rel string) string {
	return filepath.Join(r.String(), rel)
}

// ReadFile reads the file at r.Path(rel).
func (r Root) ReadFile(rel string) ([]byte, error) {
	return os.ReadFile(r.Path(rel))
}
