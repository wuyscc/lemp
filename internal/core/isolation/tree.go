package isolation

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// chmodTree sets the mode of dir and of every directory and plain file in it.
// The site may be changing the tree meanwhile, so nothing is named by path a
// second time: each entry is opened without following a link, from the open
// directory that holds it, and its mode is set on what was opened. Links,
// pipes and sockets are left alone.
func chmodTree(dir string, dirMode, fileMode uint32) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	return chmodDir(os.NewFile(uintptr(fd), dir), dirMode, fileMode)
}

// chmodDir does chmodTree for an open directory, which it closes.
func chmodDir(d *os.File, dirMode, fileMode uint32) error {
	defer d.Close()
	fd := int(d.Fd())
	if err := unix.Fchmod(fd, dirMode); err != nil {
		return fmt.Errorf("chmod %s: %w", d.Name(), err)
	}
	names, err := d.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := chmodEntry(fd, filepath.Join(d.Name(), name), name, dirMode, fileMode); err != nil {
			return err
		}
	}
	return nil
}

func chmodEntry(parent int, path, name string, dirMode, fileMode uint32) error {
	// Looked at before opening, so that nothing else is ever opened.
	var st unix.Stat_t
	if err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if t := uint32(st.Mode) & unix.S_IFMT; t != unix.S_IFDIR && t != unix.S_IFREG {
		return nil
	}
	// O_NONBLOCK: it may be a pipe by now.
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		// Gone, or a link or a socket by now.
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENXIO) || errors.Is(err, unix.EOPNOTSUPP) {
			return nil
		}
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		return chmodDir(f, dirMode, fileMode)
	case unix.S_IFREG:
		err = unix.Fchmod(fd, fileMode)
	}
	f.Close()
	if err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}
	return nil
}
