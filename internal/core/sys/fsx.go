// Package fsx holds small filesystem helpers shared by the core packages.
package sys

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
)

// WriteOptions configures WriteFileWith.
type WriteOptions struct {
	SyncDir bool
	Rename  func(oldpath, newpath string) error // nil defaults to os.Rename
}

// WriteFile writes data to path atomically: a temp file in the same
// directory is written, synced, chmodded to mode and renamed into place. The
// temp file is removed on every error path.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	return WriteFileWith(path, data, mode, WriteOptions{})
}

// WriteFileWith is like WriteFile, with optional directory sync and rename hook.
func WriteFileWith(path string, data []byte, mode os.FileMode, opts WriteOptions) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".meow-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err := writeTemp(tmp, data, mode, -1, -1); err != nil {
		os.Remove(name)
		return err
	}
	rename := opts.Rename
	if rename == nil {
		rename = os.Rename
	}
	if err := rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	if opts.SyncDir {
		// Best effort: some filesystems cannot sync a directory, and the data
		// is already safely renamed.
		if d, err := os.Open(dir); err == nil {
			_ = d.Sync()
			d.Close()
		}
	}
	return nil
}

// WriteFileRoot atomically writes data to base inside dir via a temp file and
// rename, setting mode and (when uid >= 0 or gid >= 0) ownership.
func WriteFileRoot(dir *os.Root, base string, data []byte, mode os.FileMode, uid, gid int) error {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := "." + base + ".tmp-" + hex.EncodeToString(rnd[:])
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = writeTemp(f, data, mode, uid, gid)
	if err == nil {
		err = dir.Rename(tmp, base)
	}
	if err != nil {
		dir.Remove(tmp)
	}
	return err
}

func writeTemp(f *os.File, data []byte, mode os.FileMode, uid, gid int) error {
	_, err := f.Write(data)
	if err == nil && (uid >= 0 || gid >= 0) {
		err = f.Chown(uid, gid)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
