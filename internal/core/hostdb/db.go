// Package hostdb manages the SQLite state shared by the CLI and panel.
package hostdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"meow/internal/core/sys"

	_ "modernc.org/sqlite"
)

const (
	Path        = "/var/lib/lemp/meow-db/state.db"
	LegacyOwned = "/var/lib/lemp/db-owned.json"
	LegacySites = "/etc/meow-lemp/sites.json"
	LegacyPanel = "/var/lib/meow-panel/panel.db"
	PanelKey    = "/var/lib/meow-panel/backup.key"
)

const coreSchema = `
CREATE TABLE IF NOT EXISTS owned_resources (
    kind TEXT NOT NULL CHECK (kind IN ('database', 'user')),
    name TEXT NOT NULL,
    PRIMARY KEY (kind, name)
);
CREATE TABLE IF NOT EXISTS isolated_sites (
    domain TEXT PRIMARY KEY NOT NULL,
    id TEXT NOT NULL,
    account TEXT NOT NULL UNIQUE,
    uid INTEGER NOT NULL,
    gid INTEGER NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('active', 'provisioning')),
    creation_key TEXT NOT NULL
);
`

func DSN(path, options string) string {
	u := url.URL{Scheme: "file", Path: path, RawQuery: options}
	return u.String()
}

func Open(path string, readOnly bool) (*sql.DB, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("%s must be a private regular SQLite database", path)
	}
	mode := "rw"
	if readOnly {
		mode = "ro"
	}
	db, err := sql.Open("sqlite", DSN(path, "mode="+mode+"&_pragma=busy_timeout(10000)&_pragma=trusted_schema(0)&_pragma=foreign_keys(1)&_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// OpenRegistry returns nil for a host without state. Legacy data requires
// cutover before registry operations can proceed.
func OpenRegistry(path string) (*sql.DB, error) {
	if _, err := os.Lstat(path); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		legacy, err := legacyForPath(path)
		if err != nil {
			return nil, err
		}
		if legacy {
			return nil, errors.New("legacy state requires migration; run sudo meow update")
		}
		return nil, nil
	}
	return Open(path, false)
}

func legacyForPath(path string) (bool, error) {
	root, ok := strings.CutSuffix(path, Path)
	if !ok {
		return false, nil
	}
	return HasLegacy(root)
}

func HasLegacy(root string) (bool, error) {
	for _, name := range []string{LegacyOwned, LegacySites, LegacyPanel} {
		if _, err := os.Lstat(sys.NewRoot(root).Path(name)); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func Create(path string) (*sql.DB, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	db, err := Open(path, false)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(coreSchema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Build publishes a complete database without replacing an existing database.
// A partial build is confined to a private staging directory.
func Build(ctx context.Context, root string, fill func(*sql.DB) error) error {
	return buildAt(ctx, sys.NewRoot(root).Path(Path), fill)
}

func buildAt(ctx context.Context, path string, fill func(*sql.DB) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".state-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	temp := filepath.Join(stage, "state.db")
	db, err := Create(temp)
	if err != nil {
		return err
	}
	if fill != nil {
		err = fill(db)
	}
	if err == nil {
		err = Validate(ctx, db)
	}
	if err == nil {
		var busy, log, checkpointed int
		err = db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &checkpointed)
		if err == nil && busy != 0 {
			err = errors.New("staged database WAL could not be checkpointed")
		}
	}
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	if err := syncPath(temp); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Link(temp, path); err != nil {
		return err
	}
	return syncPath(dir)
}

func Initialize(ctx context.Context, root string) error {
	return InitializeAt(ctx, sys.NewRoot(root).Path(Path))
}

func InitializeAt(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	legacy, err := legacyForPath(path)
	if err != nil {
		return err
	}
	if legacy {
		return errors.New("legacy state requires migration; run sudo meow update")
	}
	if err := buildAt(ctx, path, nil); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func Validate(ctx context.Context, db *sql.DB) error {
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("SQLite integrity check: %s", integrity)
	}
	rows, err := db.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("SQLite foreign key check failed")
	}
	return rows.Err()
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
