package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"meow/internal/core/hostlock"
)

type installCheckpoint struct {
	EnvSHA256 string          `json:"env_sha256"`
	Plan      json.RawMessage `json:"plan"`
}

func (s Store) installCheckpointFile() string {
	return filepath.Join(filepath.Dir(s.File()), "install-checkpoint.json")
}

// HasInstallCheckpoint reports whether fresh setup must leave a checkpoint for resume.
// LoadInstallCheckpoint verifies that the checkpoint can actually be resumed.
func (s Store) HasInstallCheckpoint() bool {
	_, err := os.Lstat(s.installCheckpointFile())
	return !errors.Is(err, os.ErrNotExist)
}

func (s Store) installDir() string { return filepath.Dir(s.File()) }

// LockInstall excludes concurrent installs and resumes for this state
// directory, creating it when missing. It fails fast and returns a ctx that
// carries the lock, so nested calls with that ctx re-enter.
func (s Store) LockInstall(ctx context.Context) (context.Context, func(), error) {
	if err := os.MkdirAll(s.installDir(), 0o755); err != nil {
		return nil, nil, err
	}
	return s.LockInstallResume(ctx)
}

// LockInstallResume locks an existing installation state directory. It
// returns an error matching os.ErrNotExist when there is nothing to resume.
func (s Store) LockInstallResume(ctx context.Context) (context.Context, func(), error) {
	lockCtx, release, err := hostlock.Acquire(ctx, hostlock.Spec{
		Path:       s.installDir(),
		Dir:        true,
		HolderFile: hostlock.Path(s.Root, "install-holder"),
		Label:      "the stack installation",
		Rank:       hostlock.RankInstall,
	}, hostlock.Options{})
	if busy, ok := errors.AsType[*hostlock.BusyError](err); ok {
		return nil, nil, installBusyError{busy}
	}
	if err != nil {
		return nil, nil, err
	}
	return lockCtx, release, nil
}

// installBusyError keeps the fail-fast install message and names the holder.
type installBusyError struct{ *hostlock.BusyError }

func (e installBusyError) Error() string {
	return "another stack installation is in progress (" + e.HeldBy() + ")"
}

func (e installBusyError) Unwrap() error { return e.BusyError }

// WriteInstallEnv records the plan and exact environment produced by the
// successful package phase. A checkpoint is usable only once env.json matches.
func (s Store) WriteInstallEnv(in EnvInput, plan []byte) error {
	envBody, err := s.encodeEnv(in)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(envBody)
	body, err := json.Marshal(installCheckpoint{
		EnvSHA256: hex.EncodeToString(sum[:]),
		Plan:      plan,
	})
	if err != nil {
		return err
	}
	if err := writeAtomic(s.installCheckpointFile(), body); err != nil {
		return fmt.Errorf("writing the install checkpoint: %w", err)
	}
	return writeAtomic(s.EnvFile(), envBody)
}

// LoadInstallCheckpoint returns the original plan and the validated environment
// it was recorded with. The installed marker takes precedence over the checkpoint.
func (s Store) LoadInstallCheckpoint() ([]byte, *Env, error) {
	if _, err := os.Lstat(s.File()); err == nil {
		return nil, nil, errors.New("the installed state already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}

	path := s.installCheckpointFile()
	info, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || !ok || owner.Uid != uint32(os.Geteuid()) {
		return nil, nil, errors.New("the install checkpoint is not a trusted file")
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var checkpoint installCheckpoint
	if err := json.Unmarshal(body, &checkpoint); err != nil {
		return nil, nil, err
	}
	envBody, err := os.ReadFile(s.EnvFile())
	if err != nil {
		return nil, nil, fmt.Errorf("reading the checkpoint environment: %w", err)
	}
	sum := sha256.Sum256(envBody)
	if checkpoint.EnvSHA256 != hex.EncodeToString(sum[:]) {
		return nil, nil, errors.New("the stack environment does not match its install checkpoint")
	}
	env, err := parseEnv(s.EnvFile(), envBody)
	return checkpoint.Plan, env, err
}

// ClearInstallCheckpoint removes the checkpoint after the installed marker is written.
func (s Store) ClearInstallCheckpoint() error {
	return os.Remove(s.installCheckpointFile())
}
