package hostdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"meow/internal/core/sys"

	"golang.org/x/sys/unix"
)

const BackupDir = "/var/backups/lemp/state"

type BackupKind string

const (
	Manual    BackupKind = "manual"
	Scheduled BackupKind = "scheduled"
	PreUpdate BackupKind = "pre-update"
	Migration BackupKind = "migration"
)

func Snapshot(ctx context.Context, root string, kind BackupKind) (string, error) {
	if kind != Manual && kind != Scheduled && kind != PreUpdate {
		return "", fmt.Errorf("invalid state backup type %q", kind)
	}
	r := sys.NewRoot(root)
	return publishBackup(root, kind, func(stage string) error {
		db, err := Open(r.Path(Path), true)
		if err != nil {
			return err
		}
		defer db.Close()
		for _, table := range []string{"owned_resources", "isolated_sites"} {
			if _, err := db.ExecContext(ctx, "SELECT 1 FROM "+table+" LIMIT 0"); err != nil {
				return err
			}
		}
		dest := filepath.Join(stage, "state.db")
		// VACUUM INTO reads a consistent SQLite snapshot, including committed WAL
		// pages, and creates a standalone image without sidecars.
		if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
			return err
		}
		if err := os.Chmod(dest, 0600); err != nil {
			return err
		}
		copied, err := Open(dest, true)
		if err != nil {
			return err
		}
		if err := errors.Join(Validate(ctx, copied), copied.Close()); err != nil {
			return err
		}
		if _, err := copyPrivate(r.Path(PanelKey), filepath.Join(stage, "backup.key")); err != nil {
			return err
		}
		return ctx.Err()
	})
}

// ArchiveLegacy keeps the original data and any committed legacy panel WAL
// before migration. Call only after stopping writers.
func ArchiveLegacy(root string) (string, error) {
	r := sys.NewRoot(root)
	return publishBackup(root, Migration, func(stage string) error {
		for _, src := range []string{LegacyOwned, LegacySites, LegacyPanel, LegacyPanel + "-wal", PanelKey} {
			if _, err := copyPrivate(r.Path(src), filepath.Join(stage, filepath.Base(src))); err != nil {
				return err
			}
		}
		return nil
	})
}

func publishBackup(root string, kind BackupKind, fill func(string) error) (string, error) {
	base := sys.NewRoot(root).Path(BackupDir)
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	dir, err := os.Open(base)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	if err := dir.Chmod(0700); err != nil {
		return "", err
	}
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(base, ".partial-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err := fill(stage); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return "", err
	}
	var manifest strings.Builder
	for _, entry := range entries {
		path := filepath.Join(stage, entry.Name())
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		sum := sha256.New()
		_, copyErr := io.Copy(sum, f)
		if err := errors.Join(copyErr, f.Sync(), f.Close()); err != nil {
			return "", err
		}
		fmt.Fprintf(&manifest, "%s  %s\n", hex.EncodeToString(sum.Sum(nil)), entry.Name())
	}
	if err := sys.WriteFileWith(filepath.Join(stage, "SHA256SUMS"), []byte(manifest.String()), 0600, sys.WriteOptions{SyncDir: true}); err != nil {
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	final := filepath.Join(base, string(kind)+"-"+stamp+"-"+strings.TrimPrefix(filepath.Base(stage), ".partial-"))
	if err := os.Rename(stage, final); err != nil {
		return "", err
	}
	if err := dir.Sync(); err != nil {
		return "", err
	}
	if kind == Scheduled {
		return final, pruneScheduled(base)
	}
	return final, nil
}

func pruneScheduled(base string) error {
	pattern := "scheduled-????????T??????.?????????Z-*"
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		match, _ := filepath.Match(pattern, entry.Name())
		if entry.IsDir() && match {
			if info, err := os.Stat(filepath.Join(base, entry.Name(), "SHA256SUMS")); err == nil && info.Mode().IsRegular() {
				names = append(names, entry.Name())
			}
		}
	}
	slices.Sort(names)
	for _, name := range names[:max(0, len(names)-7)] {
		if err := os.RemoveAll(filepath.Join(base, name)); err != nil {
			return err
		}
	}
	return syncPath(base)
}

func copyPrivate(src, dst string) (bool, error) {
	fd, err := unix.Open(src, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read backup file %s: %w", src, err)
	}
	in := os.NewFile(uintptr(fd), src)
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", src)
	}
	switch filepath.Base(src) {
	case "db-owned.json", "sites.json":
		raw, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(raw.Uid) != os.Geteuid() || fi.Mode().Perm()&0077 != 0 {
			return false, fmt.Errorf("invalid ownership or permissions on %s", src)
		}
	case "backup.key":
		if fi.Mode().Perm()&0077 != 0 || fi.Size() == 0 || fi.Size() > 64<<10 {
			return false, fmt.Errorf("invalid permissions or size on %s", src)
		}
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return false, err
	}
	_, err = io.Copy(out, in)
	return true, errors.Join(err, out.Sync(), out.Close())
}
