package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/sys"
)

// ReleaseApproval identifies the official full release reviewed in the panel.
type ReleaseApproval struct {
	Version string `json:"version" validate:"required"`
	SHA256  string `json:"sha256" validate:"required,len=64,hexadecimal"`
}

func (a ReleaseApproval) Valid() bool {
	sum, err := hex.DecodeString(a.SHA256)
	return IsStableRelease(a.Version) && err == nil && len(sum) == sha256.Size
}

// CheckReleaseApproval reads the checksum for an exact official release tag.
func CheckReleaseApproval(ctx context.Context, client HTTPDoer, version, arch string) (ReleaseApproval, error) {
	if !IsStableRelease(version) {
		return ReleaseApproval{}, fmt.Errorf("invalid release tag %q", version)
	}
	asset, err := AssetName(EditionFull, arch)
	if err != nil {
		return ReleaseApproval{}, err
	}
	release, err := checkRelease(ctx, client, ReleaseURL("", version), asset, version)
	if err != nil {
		return ReleaseApproval{}, err
	}
	approval := ReleaseApproval{Version: version, SHA256: strings.ToLower(release.sha256)}
	if !approval.Valid() {
		return ReleaseApproval{}, errors.New("invalid release checksum")
	}
	return approval, nil
}

// ReleaseAttempt records a detached update's outcome across panel restarts.
type ReleaseAttempt struct {
	ReleaseApproval
	State string `json:"state"`
}

type ReleaseAttempts struct{ Root string }

const releaseAttemptsDir = "/var/lib/lemp/release-attempts"

func (s ReleaseAttempts) path(id string) (string, error) {
	bytes, err := hex.DecodeString(id)
	if err != nil || len(bytes) != 8 || id != strings.ToLower(id) {
		return "", os.ErrNotExist
	}
	return sys.NewRoot(s.Root).Path(filepath.Join(releaseAttemptsDir, id+".json")), nil
}

func (s ReleaseAttempts) Read(id string) (ReleaseAttempt, error) {
	path, err := s.path(id)
	if err != nil {
		return ReleaseAttempt{}, err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return ReleaseAttempt{}, err
	}
	var attempt ReleaseAttempt
	err = json.Unmarshal(body, &attempt)
	if err == nil && !attempt.ReleaseApproval.Valid() {
		err = errors.New("invalid stored release approval")
	}
	return attempt, err
}

func (s ReleaseAttempts) Begin(id string, approval ReleaseApproval) error {
	if !approval.Valid() {
		return errors.New("invalid release approval")
	}
	dir := sys.NewRoot(s.Root).Path(releaseAttemptsDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// The helper only admits an attempt when no self-update unit is active.
	// Keep recent receipts available across panel restarts.
	if entries, err := os.ReadDir(dir); err == nil {
		cutoff := time.Now().Add(-7 * 24 * time.Hour)
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok {
				continue
			}
			path, err := s.path(id)
			if err != nil {
				continue
			}
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) {
				_ = os.Remove(path)
			}
		}
	}
	return s.write(id, ReleaseAttempt{ReleaseApproval: approval, State: "running"})
}

func (s ReleaseAttempts) write(id string, attempt ReleaseAttempt) error {
	path, err := s.path(id)
	if err != nil {
		return err
	}
	body, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	return sys.WriteFileWith(path, body, 0600, sys.WriteOptions{SyncDir: true})
}

// RunPanelUpdate uses the recorded approval and saves the final result once the
// updater has finished installation and server finalization.
func (u *Updater) RunPanelUpdate(ctx context.Context, id string) error {
	store := ReleaseAttempts{Root: u.Root}
	attempt, err := store.Read(id)
	if err != nil {
		return err
	}
	if attempt.State != "running" {
		return errors.New("release attempt has already finished")
	}
	if u.DryRun || (u.UI != nil && u.UI.DryRun()) {
		return errors.New("panel update does not support a dry run")
	}
	selected := *u
	selected.BaseURL, selected.Ref = "", attempt.Version
	selected.Edition = EditionFull
	selected.approvedSHA256 = attempt.SHA256
	// The panel already confirmed the exact release. This execution mode does
	// not take its source or interaction policy from the process environment.
	selected.File, selected.ChecksumFile = "", ""
	err = selected.Run(ctx, false)
	attempt.State = "completed"
	if err != nil {
		attempt.State = "failed"
	}
	return errors.Join(err, store.write(id, attempt))
}
