package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
)

// confirmEnv runs ApplyConfig with a real locking txn under a temp root and
// records what each step saw.
type confirmEnv struct {
	t        *testing.T
	root     string
	path     string
	restarts []restartSeen
	probes   int
}

type restartSeen struct {
	file      string // the option file when the restart ran
	locked    bool   // another acquirer found the config lock busy
	cancelled bool
	deadline  time.Time
}

func newConfirmEnv(t *testing.T) *confirmEnv {
	root := t.TempDir()
	return &confirmEnv{t: t, root: root, path: filepath.Join(root, "etc", "mysql", "conf.d", "zz-lemp.cnf")}
}

// lockedElsewhere reports whether a fresh acquirer (no token in its ctx)
// finds the config lock busy, i.e. the flock is really held.
func (e *confirmEnv) lockedElsewhere() bool {
	_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(e.root), hostlock.Options{})
	if err != nil {
		return errors.Is(err, hostlock.ErrBusy)
	}
	release()
	return false
}

func (e *confirmEnv) change(restart func(n int, ctx context.Context) error, probe func() (bool, error)) ConfigChange {
	return ConfigChange{
		Path: e.path, Body: []byte("new\n"),
		Txn: txn.New(sys.NewFake(), nil, nil, nil).WithLock(e.root),
		Restart: func(ctx context.Context) error {
			b, _ := os.ReadFile(e.path)
			d, _ := ctx.Deadline()
			e.restarts = append(e.restarts, restartSeen{file: string(b), locked: e.lockedElsewhere(), cancelled: ctx.Err() != nil, deadline: d})
			return restart(len(e.restarts), ctx)
		},
		Probe: func(context.Context) (bool, error) {
			e.probes++
			if !e.lockedElsewhere() {
				e.t.Error("probe ran without the config lock")
			}
			return probe()
		},
	}
}

func (e *confirmEnv) seed(body string, mode os.FileMode) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(e.path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(e.path, []byte(body), mode); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Chmod(e.path, mode); err != nil {
		e.t.Fatal(err)
	}
}

func (e *confirmEnv) file() (string, os.FileMode) {
	e.t.Helper()
	b, err := os.ReadFile(e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	st, err := os.Stat(e.path)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b), st.Mode().Perm()
}

func ok(int, context.Context) error { return nil }

func TestApplyConfigKeepsAFileTheServerTook(t *testing.T) {
	e := newConfirmEnv(t)
	e.seed("old\n", 0o600)
	if err := ApplyConfig(context.Background(), e.change(ok, func() (bool, error) { return true, nil })); err != nil {
		t.Fatal(err)
	}
	if body, mode := e.file(); body != "new\n" || mode != 0o644 {
		t.Fatalf("file %q mode %v, want the new body at 0644", body, mode)
	}
	if len(e.restarts) != 1 || e.probes != 1 {
		t.Fatalf("restarts=%d probes=%d, want 1 and 1", len(e.restarts), e.probes)
	}
	if r := e.restarts[0]; r.file != "new\n" || !r.locked {
		t.Fatalf("restart saw %+v, want the new file under the lock", r)
	}
	if e.lockedElsewhere() {
		t.Fatal("the config lock is still held after the change")
	}
}

func TestApplyConfigRollsBackWhatTheServerDidNotTake(t *testing.T) {
	for _, tc := range []struct {
		name    string
		restart func(n int, ctx context.Context) error
		probe   func() (bool, error)
		probes  int
		cause   string
	}{
		{name: "restart fails", probes: 0, cause: "exit status 1",
			restart: func(n int, _ context.Context) error {
				if n == 1 {
					return errors.New("exit status 1")
				}
				return nil
			},
			probe: func() (bool, error) { return true, nil }},
		{name: "probe says no", probes: 1, restart: ok,
			probe: func() (bool, error) { return false, nil }},
		{name: "probe cannot ask", probes: 1, cause: "client gone", restart: ok,
			probe: func() (bool, error) { return false, errors.New("client gone") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newConfirmEnv(t)
			e.seed("old\n", 0o640)
			ctx, cancel := context.WithCancel(context.Background())
			c := e.change(func(n int, rctx context.Context) error {
				if n == 1 {
					cancel() // the request goes away after the first restart
				}
				return tc.restart(n, rctx)
			}, tc.probe)
			var before string
			c.BeforeRollback = func(context.Context) {
				before, _ = e.file()
				if !e.lockedElsewhere() {
					t.Error("BeforeRollback ran without the config lock")
				}
			}
			err := ApplyConfig(ctx, c)
			rerr, rolledBack := RolledBack(err)
			if !rolledBack || rerr != nil {
				t.Fatalf("err = %v, RolledBack = %v, %v", err, rerr, rolledBack)
			}
			if tc.cause != "" && !strings.Contains(err.Error(), tc.cause) {
				t.Fatalf("message %q does not name %q", err, tc.cause)
			}
			if body, mode := e.file(); body != "old\n" || mode != 0o640 {
				t.Fatalf("restored %q mode %v, want the old body at 0640", body, mode)
			}
			if before != "new\n" {
				t.Fatalf("BeforeRollback saw %q, want the new file still in place", before)
			}
			if e.probes != tc.probes || len(e.restarts) != 2 {
				t.Fatalf("probes=%d restarts=%d, want %d and 2 (apply, then rollback)", e.probes, len(e.restarts), tc.probes)
			}
			r := e.restarts[1]
			if r.file != "old\n" || !r.locked || r.cancelled {
				t.Fatalf("rollback restart saw %+v, want the old file, the lock, a live ctx", r)
			}
			if r.deadline.IsZero() || time.Until(r.deadline) > RollbackRestartTimeout {
				t.Fatalf("rollback restart is unbounded (deadline %v)", r.deadline)
			}
			if e.lockedElsewhere() {
				t.Fatal("the config lock is still held after the rollback")
			}
		})
	}
}

func TestApplyConfigReportsAFailedRollbackRestart(t *testing.T) {
	e := newConfirmEnv(t)
	e.seed("old\n", 0o644)
	err := ApplyConfig(context.Background(), e.change(func(n int, ctx context.Context) error {
		if n == 2 {
			// what a server that hangs on start returns once the bound passes
			return context.DeadlineExceeded
		}
		return nil
	}, func() (bool, error) { return false, nil }))
	rerr, rolledBack := RolledBack(err)
	if !rolledBack || !errors.Is(rerr, context.DeadlineExceeded) {
		t.Fatalf("err = %v, rollback = %v", err, rerr)
	}
	if !strings.Contains(err.Error(), "but restoring it failed: restart: context deadline exceeded") {
		t.Fatalf("message: %v", err)
	}
	if body, _ := e.file(); body != "old\n" {
		t.Fatalf("file %q, want the old body back", body)
	}
}

func TestApplyConfigRemovesANewFileOnRollback(t *testing.T) {
	e := newConfirmEnv(t)
	err := ApplyConfig(context.Background(), e.change(ok, func() (bool, error) { return false, nil }))
	if _, rolledBack := RolledBack(err); !rolledBack {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(e.path); !os.IsNotExist(err) {
		t.Fatalf("new file left behind: %v", err)
	}
	if e.restarts[1].file != "" {
		t.Fatalf("rollback restart saw %q, want no file", e.restarts[1].file)
	}
}

func TestApplyConfigWritesNothingWhenTheLockIsBusy(t *testing.T) {
	e := newConfirmEnv(t)
	e.seed("old\n", 0o644)
	_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(e.root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	c := e.change(ok, func() (bool, error) { return true, nil })
	c.Txn = txn.New(sys.NewFake(), nil, nil, nil).WithLock(e.root).WithLockWait(func(context.Context) time.Duration { return 0 })
	err = ApplyConfig(context.Background(), c)
	if !errors.Is(err, hostlock.ErrBusy) {
		t.Fatalf("err = %v, want busy", err)
	}
	if _, rolledBack := RolledBack(err); rolledBack {
		t.Fatal("a busy lock is not a rollback")
	}
	if body, _ := e.file(); body != "old\n" || len(e.restarts) != 0 {
		t.Fatalf("file %q restarts %d, want nothing touched", body, len(e.restarts))
	}
}
