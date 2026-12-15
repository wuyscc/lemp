package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"meow/internal/core/sys"
)

// A confirmed change: write one database option file, restart the server,
// and keep the file only when the live server shows it took the setting;
// otherwise put the previous file back and restart the server again with it.
// Tune's database settings and the network option file both go through
// ApplyConfig, under the configuration lock from start to end
// (docs/adr/0001-locking.md).

// Snapshot is the transaction ApplyConfig needs; *txn.Txn implements it.
type Snapshot interface {
	Lock(ctx context.Context) (context.Context, func(), error)
	Begin(ctx context.Context, files ...string) error
	Commit(ctx context.Context, restart bool, targets ...string) error
	Rollback() error
}

// RollbackRestartTimeout bounds the restart with the restored file.
const RollbackRestartTimeout = 120 * time.Second

// ConfigChange is one confirmed option file change.
type ConfigChange struct {
	Path    string // where the file goes (root prefix included); written 0644
	Body    []byte
	Txn     Snapshot
	Restart func(context.Context) error // restarts the database service
	// Probe asks the live server whether it took the new file. err means it
	// could not be asked, which counts as not taken.
	Probe func(context.Context) (took bool, err error)
	// BeforeRollback, if set, runs after a failed restart or probe, still
	// under the lock and before the previous file comes back, so the caller
	// can log why (the journal of the failed start).
	BeforeRollback func(context.Context)
}

// configNotTaken reports a failed runtime change and any recovery error.
type configNotTaken struct {
	Err      error // the restart failure or the probe's error; nil when the probe said no
	Rollback error // restoring the previous file or restarting with it failed
}

func (e *configNotTaken) Error() string {
	msg := "the database server did not take the change"
	if e.Err != nil {
		msg += " (" + e.Err.Error() + ")"
	}
	if e.Rollback != nil {
		return msg + "; rollback failed: " + e.Rollback.Error()
	}
	return msg + "; the previous file was restored"
}

func (e *configNotTaken) Unwrap() error { return e.Err }

// RolledBack reports whether err is ApplyConfig's "the server did not take
// it" failure, after which the previous file is back in place. rollback is
// the error from restoring that file or restarting the server with it, nil
// when the rollback worked.
func RolledBack(err error) (rollback error, ok bool) {
	nt, ok := errors.AsType[*configNotTaken](err)
	if !ok {
		return nil, false
	}
	return nt.Rollback, true
}

// ApplyConfig takes the configuration lock (re-entering it when ctx already
// holds it), snapshots c.Path, writes c.Body, restarts the server and keeps
// the file when c.Probe says the server took it. Anything else restores the
// previous file (removing a file that was new) and restarts the server
// again; RolledBack tells that failure apart. The lock stays held through that
// rollback restart, which outlives a cancelled ctx (context.WithoutCancel
// keeps the lock token, ADR 0001 rule C) but is bounded by
// RollbackRestartTimeout, so a server that hangs on start cannot hold the
// lock forever.
func ApplyConfig(ctx context.Context, c ConfigChange) error {
	return applyVerifiedConfig(ctx, c, c.Restart, func(recovery context.Context) error {
		if err := c.Restart(recovery); err != nil {
			return fmt.Errorf("restart: %w", err)
		}
		return nil
	}, RollbackRestartTimeout)
}

// applyVerifiedConfig owns file and runtime ordering. Live updates and
// restarts differ only in how they apply and recover runtime state.
func applyVerifiedConfig(ctx context.Context, c ConfigChange, apply, recoverRuntime func(context.Context) error, recoveryTimeout time.Duration) error {
	ctx, release, err := c.Txn.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err != nil {
		return err
	}
	if err := c.Txn.Begin(ctx, c.Path); err != nil {
		return fmt.Errorf("snapshot: %w", err)
	}
	if err := sys.WriteFile(c.Path, c.Body, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", c.Path, errors.Join(err, c.Txn.Rollback()))
	}
	nt := &configNotTaken{}
	if nt.Err = apply(ctx); nt.Err == nil {
		var took bool
		if took, nt.Err = c.Probe(ctx); nt.Err == nil && took {
			return c.Txn.Commit(ctx, false)
		}
	}
	if c.BeforeRollback != nil {
		c.BeforeRollback(ctx)
	}
	nt.Rollback = c.Txn.Rollback()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoveryTimeout)
	defer cancel()
	nt.Rollback = errors.Join(nt.Rollback, recoverRuntime(rctx))
	return nt
}
