package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

type installCheckpoint struct {
	EnvSHA256 string          `json:"env_sha256"`
	Plan      json.RawMessage `json:"plan"`
}

func (s Store) installCheckpointFile() string {
	return filepath.Join(filepath.Dir(s.File()), "install-checkpoint.json")
}

// LockInstall excludes concurrent installs and resumes for this state directory.
func (s Store) LockInstall() (func(), error) {
	dir := filepath.Dir(s.File())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return s.LockInstallResume()
}

// LockInstallResume locks an existing installation state directory.
func (s Store) LockInstallResume() (func(), error) {
	dir := filepath.Dir(s.File())
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another stack installation is in progress")
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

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
