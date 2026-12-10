package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"os"
	"path/filepath"

	"meow/internal/core/hostdb"
	"meow/internal/core/paneladmin"
	"meow/internal/panel/auth"
	"meow/internal/panel/store"
)

// adminCommand accepts credentials exclusively over stdin. The setup result is
// private stdout for the calling installer, not a service startup log.
func adminCommand(reset bool) {
	name := "setup-admin"
	if reset {
		name = "reset-password"
	}
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	data := fs.String("data", "/var/lib/meow-panel", "data directory")
	stateDB := fs.String("state-db", "", "shared state database path")
	username := fs.String("user", "", "panel username")
	fs.Parse(os.Args[2:])
	if fs.NArg() != 0 || *username == "" {
		log.Fatal("specify the panel username with -user")
	}
	if err := manageAdminOn(context.Background(), reset, *data, *stateDB, *username, os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func manageAdmin(ctx context.Context, reset bool, data, username string, input io.Reader, output io.Writer) error {
	return manageAdminOn(ctx, reset, data, "", username, input, output)
}

func manageAdminOn(ctx context.Context, reset bool, data, stateDB, username string, input io.Reader, output io.Writer) error {
	// 256 Unicode characters take at most 1024 bytes.
	secret, err := io.ReadAll(io.LimitReader(input, 1025))
	if err != nil {
		return errors.New("could not read password from stdin")
	}
	password := string(secret)
	if reset || password != "" {
		if err := paneladmin.ValidatePassword(password); err != nil {
			return err
		}
	}

	if !reset {
		if err := paneladmin.ValidateUsername(username); err != nil {
			return err
		}
		if err := os.MkdirAll(data, 0o750); err != nil {
			return err
		}
	}
	db, err := openAdminDB(data, stateDB, reset)
	if err != nil {
		return err
	}
	defer db.Close()

	service := auth.New(db)
	if reset {
		return service.ResetPassword(ctx, username, password)
	}
	result, err := service.InitializeAdmin(username, password, false)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(result)
}

func openAdminDB(data, stateDB string, reset bool) (*sql.DB, error) {
	if stateDB == "" && data == "/var/lib/meow-panel" {
		stateDB = hostdb.Path
	}
	if stateDB != "" {
		if os.Geteuid() != 0 {
			return nil, errors.New("shared panel administration requires root")
		}
		return hostdb.Open(stateDB, false)
	}
	path := filepath.Join(data, "panel.db")
	if reset {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("panel database is not a regular file")
		}
	}
	return store.Open(path)
}
