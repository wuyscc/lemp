// Package statecutover imports legacy host data before replacing an installation.
package statecutover

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"meow/internal/core/hostdb"
	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/core/sys"
)

// Prepare stops installed legacy panel writers and imports their data. A
// published state.db is the completion marker. The updater checkpoint retains
// the binaries required to complete service setup after a process interruption.
func Prepare(ctx context.Context, root, unitDir string, runner sys.Runner) error {
	r := sys.NewRoot(root)
	if _, err := os.Stat(r.Path(hostdb.Path)); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	legacy, err := hostdb.HasLegacy(root)
	if err != nil {
		return err
	}
	if unitDir == "" {
		unitDir = r.Path("etc/systemd/system")
	}
	var units []string
	for _, name := range []string{"meow-panel.service", "meow-helper.service"} {
		if _, err := os.Stat(filepath.Join(unitDir, name)); err == nil {
			units = append(units, name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if len(units) != 0 {
		if _, err := runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: append([]string{"stop"}, units...)}); err != nil {
			return fmt.Errorf("stop legacy panel writers: %w", err)
		}
	}
	if !legacy {
		return hostdb.Initialize(ctx, root)
	}
	unlock, err := lockLegacy(r)
	if err != nil {
		return err
	}
	defer unlock()

	// Reuse the stopped installation as the authoritative source until the
	// staged database is published. Each attempt preserves its own originals.
	archive, err := hostdb.ArchiveLegacy(root)
	if err != nil {
		return fmt.Errorf("archive legacy state: %w", err)
	}
	owned, err := db.LoadLegacyOwned(filepath.Join(archive, "db-owned.json"))
	if err != nil {
		return err
	}
	sites, err := isolation.LoadLegacyRegistry(filepath.Join(archive, "sites.json"))
	if err != nil {
		return err
	}
	return hostdb.Build(ctx, root, func(state *sql.DB) error {
		tx, err := state.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := db.WriteOwned(tx, owned); err != nil {
			return err
		}
		if err := isolation.WriteEntries(tx, sites); err != nil {
			return err
		}
		for table, count := range map[string]int{"owned_resources": len(owned.DBs) + len(owned.Users), "isolated_sites": len(sites)} {
			var imported int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&imported); err != nil {
				return err
			}
			if imported != count {
				return fmt.Errorf("imported %d %s records, expected %d", imported, table, count)
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		panel := filepath.Join(archive, "panel.db")
		if _, err := os.Stat(panel); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		// SQLite may create shared-memory sidecars even on a read-only
		// connection. Keep the verified migration archive sealed as published.
		work, err := os.MkdirTemp("", "meow-panel-import-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(work)
		for _, name := range []string{"panel.db", "panel.db-wal"} {
			if err := copyPanelFile(filepath.Join(archive, name), filepath.Join(work, name)); err != nil {
				return err
			}
		}
		return hostdb.ImportPanel(ctx, state, filepath.Join(work, "panel.db"))
	})
}

func lockLegacy(r sys.Root) (func(), error) {
	var files []*os.File
	unlock := func() {
		for _, f := range files {
			f.Close()
		}
	}
	registry := r.Path(hostdb.LegacySites)
	for _, path := range []string{filepath.Dir(r.Path(hostdb.LegacyOwned)), registry + ".lock"} {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if strings.HasSuffix(path, ".lock") {
			if _, err := os.Stat(filepath.Dir(path)); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				unlock()
				return nil, err
			}
			flags |= unix.O_CREAT
		}
		fd, err := unix.Open(path, flags, 0600)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			unlock()
			return nil, err
		}
		files = append(files, os.NewFile(uintptr(fd), path))
		if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			unlock()
			return nil, fmt.Errorf("legacy state is busy: %w", err)
		}
	}
	return unlock, nil
}

func copyPanelFile(src, dst string) error {
	in, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) && strings.HasSuffix(src, "-wal") {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
