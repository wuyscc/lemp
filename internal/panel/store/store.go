// Package store opens the direct SQLite store for local development and tests.
package store

import (
	"context"
	"database/sql"
	"path/filepath"

	"meow/internal/core/hostdb"
)

func Open(path string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", hostdb.DSN(path, "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := hostdb.MigratePanel(context.Background(), db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
