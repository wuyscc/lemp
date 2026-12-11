package isolation

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
)

// lockAccount serializes allocation and retirement of a domain across CLI
// processes and the helper's account subprocesses.
func lockAccount(root, domain string) (func(), error) {
	return lockDomain(root, domain, "site-account-locks")
}

// lifecycleWait is how long LockLifecycle waits for another holder.
var lifecycleWait = 2 * time.Minute

// LockLifecycle serializes changes to a domain's serving and account state.
// It returns a ctx that carries the lock, so nested calls with it re-enter.
func LockLifecycle(ctx context.Context, root, domain string) (context.Context, func(), error) {
	return LockLifecycleWithin(ctx, root, domain, lifecycleWait)
}

// LockLifecycleWithin is LockLifecycle with the caller's wait, for the panel
// helper, whose requests must answer before their deadline.
func LockLifecycleWithin(ctx context.Context, root, domain string, wait time.Duration) (context.Context, func(), error) {
	if _, err := PathsFor(root, domain); err != nil {
		return nil, nil, err
	}
	return hostlock.Acquire(ctx, hostlock.Spec{
		Path:  sys.NewRoot(root).Path(filepath.Join("var/lib/lemp/site-locks", domain)),
		Label: "the site " + domain,
		Rank:  hostlock.RankSite,
	}, hostlock.Options{Wait: wait})
}

func lockDomain(root, domain, directory string) (func(), error) {
	if _, err := PathsFor(root, domain); err != nil {
		return nil, err
	}
	dir := sys.NewRoot(root).Path(filepath.Join("var/lib/lemp", directory))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, domain), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// CheckPurge verifies that the site folder can be removed without touching
// other mounted filesystems. The account process checks again before deletion.
func CheckPurge(root, domain string) error {
	paths, err := PathsFor(root, domain)
	if err != nil {
		return err
	}
	return checkPurgePath(root, paths.Base)
}

func checkPurgePath(root, base string) error {
	for _, path := range []string{Home(root), base} {
		st, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return fmt.Errorf("%s is not a real directory", path)
		}
	}
	if runtime.GOOS != "linux" {
		return nil
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
	for line := range strings.SplitSeq(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		path := decode.Replace(fields[4])
		if path == base || strings.HasPrefix(path, base+string(os.PathSeparator)) {
			return fmt.Errorf("unmount %s before deleting %s", path, base)
		}
	}
	return nil
}

// Restrict access before retiring the UID so a newly allocated account
// cannot reach leftovers if removal fails.
func (p Provisioner) closeTree(ctx context.Context, paths Paths) error {
	if _, err := os.Lstat(paths.Base); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return p.chmod(ctx, "0700", paths.Base)
}
