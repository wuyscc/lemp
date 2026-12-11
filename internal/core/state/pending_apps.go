package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"meow/internal/core/hostlock"
)

// PendingApp is an optional app that setup selected but has not installed yet.
// It holds only what the installer asks for by name, never credentials.
type PendingApp struct {
	Name   string `json:"name"`
	Domain string `json:"domain,omitempty"`
	// WordPress holds the WordPress admin choices; the password is never kept.
	WordPress *PendingWordPress `json:"wordpress,omitempty"`
	// LaravelScheduler records whether the Laravel scheduler goes into cron.
	LaravelScheduler *bool `json:"laravel_scheduler,omitempty"`
}

// PendingWordPress is the WordPress admin account setup chose, without its
// password.
type PendingWordPress struct {
	Core       bool   `json:"core"`
	AdminUser  string `json:"admin_user,omitempty"`
	AdminEmail string `json:"admin_email,omitempty"`
	Title      string `json:"title,omitempty"`
}

// PendingAppsFile is the path of the pending optional apps record.
func (s Store) PendingAppsFile() string {
	return filepath.Join(filepath.Dir(s.File()), "pending-apps.json")
}

// WritePendingApps records the optional apps that `meow install --resume`
// should still install. An empty list removes the record. Only the install
// holding the install lock through ctx may change it.
func (s Store) WritePendingApps(ctx context.Context, apps []PendingApp) error {
	if !hostlock.Held(ctx, s.installDir()) {
		return errors.New("recording pending optional apps: the install lock is not held")
	}
	if len(apps) == 0 {
		if err := os.Remove(s.PendingAppsFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	body, err := json.Marshal(apps)
	if err != nil {
		return err
	}
	if err := writeAtomic(s.PendingAppsFile(), body); err != nil {
		return fmt.Errorf("recording pending optional apps: %w", err)
	}
	return nil
}

// LoadPendingApps returns the recorded optional apps, or none when there is no
// record. The record must be a regular file owned by this user and writable by
// no one else, because its values become installer answers.
func (s Store) LoadPendingApps() ([]PendingApp, error) {
	path := s.PendingAppsFile()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !ok || owner.Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("the pending optional apps record %s is not a trusted file; remove it to start fresh", path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var apps []PendingApp
	if err := json.Unmarshal(body, &apps); err != nil {
		return nil, fmt.Errorf("reading the pending optional apps record %s (remove it to start fresh): %w", path, err)
	}
	return apps, nil
}
