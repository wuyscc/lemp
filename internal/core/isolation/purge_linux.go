package isolation

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// purgeFolder walks directory descriptors without crossing even bind mounts.
// A symlink is unlinked at its parent and is never opened.
func purgeFolder(root, domain string) error {
	fd, err := unix.Open(Home(root), unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return purgeEntry(fd, domain)
}

func purgeEntry(parent int, name string) error {
	fd, err := openPurgeDir(parent, name)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.ELOOP):
		return unix.Unlinkat(parent, name, 0)
	case errors.Is(err, unix.EXDEV):
		return fmt.Errorf("refusing to remove mounted path %s: %w", name, err)
	case err != nil:
		return fmt.Errorf("open %s for site deletion: %w", name, err)
	}
	dir := os.NewFile(uintptr(fd), name)
	defer dir.Close()
	children, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := purgeEntry(fd, child.Name()); err != nil {
			return err
		}
	}
	return unix.Unlinkat(parent, name, unix.AT_REMOVEDIR)
}

// Older kernels can enforce the same boundary by comparing mount IDs on the
// already opened directory descriptors, including bind mounts on one device.
func openPurgeDir(parent int, name string) (int, error) {
	const flags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{
		Flags: flags, Resolve: unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS,
	})
	if !errors.Is(err, unix.ENOSYS) {
		return fd, err
	}
	fd, err = unix.Openat(parent, name, flags, 0)
	if err != nil {
		return -1, err
	}
	from, err := mountID(parent)
	if err == nil {
		var to string
		to, err = mountID(fd)
		if err == nil && from != to {
			err = unix.EXDEV
		}
	}
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func mountID(fd int) (string, error) {
	info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(fd))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(info), "\n") {
		if id, ok := strings.CutPrefix(line, "mnt_id:"); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id), nil
		}
	}
	return "", errors.New("could not resolve filesystem mount ID")
}
