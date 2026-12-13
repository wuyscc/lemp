package txn

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"meow/internal/core/sys"
)

// ErrNotRegular is returned by RootPut, RootWrite, and RootRemove when the
// target entry exists inside the root directory and is not a regular file.
var ErrNotRegular = errors.New("managed file is not a regular file")

type rootSnapshot struct {
	dir, base string
	existed   bool
	data      []byte
	uid, gid  int
	perm      fs.FileMode
}

func takeRoot(d *os.Root, dir, base string) (rootSnapshot, error) {
	sn := rootSnapshot{dir: dir, base: base}
	fi, err := d.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return sn, nil
	}
	if err != nil {
		return sn, err
	}
	if !fi.Mode().IsRegular() {
		return sn, ErrNotRegular
	}
	if sn.data, err = d.ReadFile(base); err != nil {
		return sn, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return sn, errors.New("unexpected stat type")
	}
	sn.existed, sn.uid, sn.gid, sn.perm = true, int(st.Uid), int(st.Gid), fi.Mode().Perm()
	return sn, nil
}

// RootPut returns a Step that atomically writes dir/base inside an os.Root
// jail, owned by dir's owner (and group gid if >= 0, otherwise dir's group).
func RootPut(dir, base, content string, perm fs.FileMode, gid int) Step {
	return rootWrite(dir, base, content, perm, gid, true)
}

// RootWrite returns a Step like RootPut, using the process's normal ownership
// for newly written files.
func RootWrite(dir, base, content string, perm fs.FileMode) Step {
	return rootWrite(dir, base, content, perm, -1, false)
}

func rootWrite(dir, base, content string, perm fs.FileMode, gid int, useDirOwner bool) Step {
	return func() (func() error, bool, error) {
		d, err := os.OpenRoot(dir)
		if err != nil {
			return nil, false, err
		}
		defer d.Close()
		sn, err := takeRoot(d, dir, base)
		if err != nil {
			return nil, false, err
		}
		uid, group := -1, gid
		if useDirOwner {
			fi, err := d.Stat(".")
			if err != nil {
				return nil, false, err
			}
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok {
				return nil, false, errors.New("unexpected stat type")
			}
			uid = int(st.Uid)
			if group < 0 {
				group = int(st.Gid)
			}
		}
		if err := sys.WriteFileRoot(d, base, []byte(content), perm, uid, group); err != nil {
			return nil, false, err
		}
		return sn.restore, true, nil
	}
}

// RootRemove returns a Step that removes dir/base inside an os.Root jail if it
// exists. Missing files report changed == false and undo == nil.
func RootRemove(dir, base string) Step { return RootRemoveIf(dir, base, nil) }

// RootRemoveIf is RootRemove for a file whose content, read inside the step,
// passes ok (nil passes everything). A file that fails it is kept and reports
// changed == false, so the decision is made on the file the step removes, not
// on an earlier read.
func RootRemoveIf(dir, base string, ok func(content []byte) bool) Step {
	return func() (func() error, bool, error) {
		d, err := os.OpenRoot(dir)
		if err != nil {
			return nil, false, err
		}
		defer d.Close()
		sn, err := takeRoot(d, dir, base)
		if err != nil || !sn.existed || ok != nil && !ok(sn.data) {
			return nil, false, err
		}
		if err := d.Remove(base); err != nil {
			return nil, false, err
		}
		return sn.restore, true, nil
	}
}

func (sn rootSnapshot) restore() error {
	d, err := os.OpenRoot(sn.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if !sn.existed {
		if err := d.Remove(sn.base); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return sys.WriteFileRoot(d, sn.base, sn.data, sn.perm, sn.uid, sn.gid)
}
