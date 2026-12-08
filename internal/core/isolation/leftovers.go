package isolation

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"meow/internal/core/sys"
)

// crontabFiles are where cron keeps the crontab of a user (Debian, RHEL). The
// file outlives userdel, and cron runs it again for the next account of the
// name.
var crontabFiles = []string{"var/spool/cron/crontabs/", "var/spool/cron/"}

// atDirs hold at's queued jobs and the output of running ones (Debian, RHEL).
// A job file belongs to the user who queued it.
var atDirs = []string{"var/spool/cron/atjobs", "var/spool/cron/atspool", "var/spool/at", "var/spool/at/spool"}

// tempDirs are the world-writable directories where any process may leave
// files, which the next account of the UID would own.
var tempDirs = []string{"tmp", "var/tmp", "dev/shm"}

// dropSchedules deletes the crontab and the at jobs of e, so that nothing
// starts a process of the user after it has been killed.
func (p Provisioner) dropSchedules(e Entry) error {
	root := sys.NewRoot(p.Root)
	var errs []error
	for _, dir := range crontabFiles {
		errs = append(errs, removeRegular(root.Path(dir), e.User))
	}
	if e.UID <= 0 {
		return errors.Join(errs...)
	}
	for _, dir := range atDirs {
		errs = append(errs, removeOwned(root.Path(dir), e.UID, false))
	}
	return errors.Join(errs...)
}

// dropTempFiles deletes what the UID of e left in the shared temp directories,
// those of services with a private /tmp included. Only the top entries are
// looked at: in a sticky directory nobody but root can swap an entry of a user
// that has no processes left, while anything below may be someone else's.
func (p Provisioner) dropTempFiles(e Entry) error {
	if e.UID <= 0 {
		return nil
	}
	root := sys.NewRoot(p.Root)
	var dirs []string
	// systemd's PrivateTmp, as PHP-FPM has on Debian: <tmp>/systemd-private-*/tmp.
	for _, d := range []string{"tmp", "var/tmp"} {
		private, err := filepath.Glob(root.Path(d + "/systemd-private-*"))
		if err != nil {
			return err
		}
		for _, dir := range private {
			if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
				continue
			}
			dirs = append(dirs, filepath.Join(dir, "tmp"))
		}
	}
	for _, d := range tempDirs {
		dirs = append(dirs, root.Path(d))
	}
	var errs []error
	for _, dir := range dirs {
		errs = append(errs, removeOwned(dir, e.UID, true))
	}
	return errors.Join(errs...)
}

// removeRegular deletes dir/name if it is a regular file.
func removeRegular(dir, name string) error {
	path := filepath.Join(dir, name)
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// removeOwned deletes the entries of dir that belong to uid, directories with
// all they hold if trees is set, and never follows a symlink. dir must be a
// real directory that others cannot rename entries in: sticky, or writable by
// its owner only.
func removeOwned(dir string, uid int, trees bool) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return nil
	}
	if fi.Mode()&fs.ModeSticky == 0 && fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by others and not sticky, so the files of UID %d in it cannot be removed safely; make it sticky (chmod +t) and run the command again", dir, uid)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	entries, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		fi, err := r.Lstat(entry.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if int(owner(fi)) != uid {
			continue
		}
		if fi.IsDir() && !trees {
			continue
		}
		// RemoveAll works below the entry by file descriptor and unlinks
		// symlinks without following them.
		if err := r.RemoveAll(entry.Name()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
