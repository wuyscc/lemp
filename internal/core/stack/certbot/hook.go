package certbot

import (
	"errors"
	"io/fs"
	"os"
	"path"

	"meow/internal/core/sys"
)

// HookPolicy says what InstallReloadHook does with a hook that already exists.
type HookPolicy int

const (
	// RewriteHook always writes the current hook, whatever is there (`meow ssl`).
	RewriteHook HookPolicy = iota
	// KeepEditedHook writes the hook when it is missing and replaces it only
	// when it is byte-for-byte LegacyReloadHook, so a hook the admin edited
	// stays as it is (the panel helper). An existing hook that is not a
	// regular executable file is an error.
	KeepEditedHook
)

// InstallReloadHook puts ReloadHook(lockPath) at name, a slash-separated path
// inside the directory root, creating name's parent directories inside root.
// It never writes outside root. policy decides whether an existing hook is
// replaced.
func InstallReloadHook(root, name, lockPath string, policy HookPolicy) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	if policy == KeepEditedHook {
		if keep, err := keepHook(r, name); err != nil || keep {
			return err
		}
	}
	dir := path.Dir(name)
	if err := r.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	d, err := r.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return sys.WriteFileRoot(d, path.Base(name), ReloadHook(lockPath), 0o755, -1, -1)
}

// keepHook reports whether the existing hook at name must be left alone: it
// exists and is not the legacy unlocked hook.
func keepHook(r *os.Root, name string) (bool, error) {
	st, err := r.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o100 == 0 {
		return false, errors.New("renewal hook is not a regular executable file")
	}
	old, err := r.ReadFile(name)
	if err != nil {
		return false, err
	}
	return string(old) != LegacyReloadHook, nil
}
