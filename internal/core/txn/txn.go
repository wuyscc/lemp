// Package txn is the Go port of init/lib/txn.sh: snapshot config files, validate
// the change, then keep (and reload) it or roll it back.
package txn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
)

// UI is an optional observer for transaction progress, logging, and dry-run.
type UI interface {
	Info(format string, args ...any)
	LogOutput(b []byte)
	DrySkip(what string) bool
	LogPath() string
	TailLog(n int) string
	ErrRaw(s string)
	Tail(s string, n int) string
}

// Distro is what txn needs from the distro adapter for nginx transactions.
type Distro interface {
	NginxFixLabels(ctx context.Context) error
}

// PHPDistro is an optional extension of Distro for transactions that validate
// or reload php-fpm:<version> targets.
type PHPDistro interface {
	PHPFPMBin(ver string) string
	PHPFPMService(ver string) string
}

// Services is what txn needs from the service manager (svc.Manager).
type Services interface {
	Reload(ctx context.Context, svc string) error
	Restart(ctx context.Context, svc string) error
}

// Step mutates one managed resource and returns an undo function plus whether
// anything actually changed.
type Step func() (undo func() error, changed bool, err error)

// CheckError is returned when configuration validation rejects a change and
// the transaction has rolled back.
type CheckError struct {
	Target      string
	Label       string
	Cmd         string
	Output      []byte
	Err         error
	RollbackErr error
	Details     string
}

func (e *CheckError) Error() string {
	msg := fmt.Sprintf("%s rejected the new configuration; the change was rolled back: %v", e.Label, e.Err)
	if e.Details != "" {
		if strings.HasPrefix(e.Details, "\n") {
			msg += e.Details
		} else {
			msg += " " + e.Details
		}
	}
	if e.RollbackErr != nil {
		msg += fmt.Sprintf("\nrollback: %v", e.RollbackErr)
	}
	return msg
}

func (e *CheckError) Unwrap() error { return e.Err }

// ReloadError is returned when reloading or restarting a service fails after
// validation; the transaction has rolled back and re-applied the old config.
type ReloadError struct {
	Service     string
	Verb        string
	Err         error
	RollbackErr error
	ReapplyErr  error
}

func (e *ReloadError) Error() string {
	msg := fmt.Sprintf("%s %s: %v", e.Verb, e.Service, e.Err)
	if e.RollbackErr != nil {
		msg += fmt.Sprintf(" (rollback: %v)", e.RollbackErr)
	}
	return msg
}

func (e *ReloadError) Unwrap() error { return e.Err }

// Txn holds one open change at a time.
type Txn struct {
	runner   sys.Runner
	ui       UI
	distro   Distro
	svcs     Services
	dir      string
	undos    []func() error
	lock     *hostlock.Spec
	lockWait func(context.Context) time.Duration
	dryRun   bool
	release  func()
}

// New returns a Txn. ui may be nil. It takes no lock until WithLock.
func New(r sys.Runner, u UI, d Distro, s Services) *Txn {
	return &Txn{runner: r, ui: u, distro: d, svcs: s}
}

// DefaultLockWait is how long Begin and Transact wait for the configuration
// lock unless WithLockWait says otherwise.
const DefaultLockWait = 2 * time.Minute

// WithLock makes t hold root's nginx/PHP configuration lock from Begin or
// Transact until the change ends: on commit, rollback, a rejected check, a
// failed reload or a transaction with no change. A passing Check keeps it.
// A dry run (WithDryRun) takes no lock.
func (t *Txn) WithLock(root string) *Txn {
	spec := hostlock.Config(root)
	t.lock = &spec
	return t
}

// WithLockWait sets how long Begin and Transact wait for the configuration
// lock; wait gets their ctx, so it can leave room before a deadline.
func (t *Txn) WithLockWait(wait func(context.Context) time.Duration) *Txn {
	t.lockWait = wait
	return t
}

// WithDryRun marks t as part of a dry run, which takes no configuration lock.
// The UI's DrySkip still decides which service actions are skipped.
func (t *Txn) WithDryRun(dry bool) *Txn {
	t.dryRun = dry
	return t
}

// Locking reports whether t takes the configuration lock.
func (t *Txn) Locking() bool { return t.lock != nil }

// Lock takes the configuration lock for work that must stay under it around a
// transaction, such as restarting services after a rollback. Begin and
// Transact re-enter it when given the returned ctx. Without WithLock, or with
// WithDryRun(true), it returns ctx and a no-op release.
func (t *Txn) Lock(ctx context.Context) (context.Context, func(), error) {
	if t.lock == nil || t.dryRun {
		return ctx, func() {}, nil
	}
	wait := DefaultLockWait
	if t.lockWait != nil {
		wait = t.lockWait(ctx)
	}
	return hostlock.Acquire(ctx, *t.lock, hostlock.Options{Wait: wait, OnWait: t.onWait})
}

func (t *Txn) onWait(h hostlock.Holder, _ time.Duration) {
	if t.ui == nil {
		return
	}
	t.ui.Info("%s", hostlock.WaitingMessage(t.lock.Label, h))
}

// acquire takes the configuration lock for a change that is opening.
func (t *Txn) acquire(ctx context.Context) error {
	_, release, err := t.Lock(ctx)
	if err != nil {
		return err
	}
	t.release = release
	return nil
}

// Begin takes the configuration lock, then snapshots files; a missing file is
// removed again on rollback. A second Begin discards the previous snapshot.
func (t *Txn) Begin(ctx context.Context, files ...string) error {
	t.end()
	if err := t.acquire(ctx); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "meow-txn-")
	if err != nil {
		t.end()
		return err
	}
	t.dir = dir
	t.undos = make([]func() error, 0, len(files))
	for i, f := range files {
		st, err := os.Stat(f)
		if err != nil || !st.Mode().IsRegular() {
			path := f
			t.undos = append(t.undos, func() error {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
				return nil
			})
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.end()
			return err
		}
		snap := filepath.Join(dir, strconv.Itoa(i))
		if err := os.WriteFile(snap, b, 0o600); err != nil {
			t.end()
			return err
		}
		path, mode := f, st.Mode().Perm()
		t.undos = append(t.undos, func() error {
			data, err := os.ReadFile(snap)
			if err != nil {
				return err
			}
			return sys.WriteFile(path, data, mode)
		})
	}
	return nil
}

// Transact takes the configuration lock, runs steps in order, then validates
// and reloads targets if any step reported a change. Any failure rolls back all
// completed steps in reverse order (and reloads the service if reload failed).
func (t *Txn) Transact(ctx context.Context, restart bool, steps []Step, targets ...string) error {
	t.end()
	if err := t.acquire(ctx); err != nil {
		return err
	}
	changed := false
	for _, st := range steps {
		undo, ch, err := st()
		if undo != nil {
			t.undos = append(t.undos, undo)
		}
		if err != nil {
			rerr := t.Rollback()
			if rerr != nil {
				return errors.Join(err, fmt.Errorf("rollback: %w", rerr))
			}
			return err
		}
		changed = changed || ch
	}
	if !changed {
		t.end()
		return nil
	}
	return t.Commit(ctx, restart, targets...)
}

// end closes the change: it drops the snapshot and releases the
// configuration lock. Every way out of a transaction goes through it.
func (t *Txn) end() {
	if t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	t.dir, t.undos = "", nil
	if t.release != nil {
		t.release()
		t.release = nil
	}
}

// Rollback restores the snapshot atomically in reverse order.
func (t *Txn) Rollback() error {
	err := t.restore()
	t.end()
	return err
}

// restore puts the snapshot back but keeps the change open.
func (t *Txn) restore() error {
	var errs []error
	for i := len(t.undos) - 1; i >= 0; i-- {
		if err := t.undos[i](); err != nil {
			errs = append(errs, err)
		}
	}
	t.undos = nil
	return errors.Join(errs...)
}

// Check validates each target; on rejection it rolls back and returns an error
// naming the target. On success the change stays open.
func (t *Txn) Check(ctx context.Context, targets ...string) error {
	for _, tg := range targets {
		var c sys.Cmd
		var label string
		switch {
		case tg == "nginx":
			if t.ui != nil {
				t.ui.Info("Testing the nginx configuration")
			}
			c, label = sys.Cmd{Name: "nginx", Args: []string{"-t"}}, "nginx"
		case strings.HasPrefix(tg, "php-fpm:"):
			ver := strings.TrimPrefix(tg, "php-fpm:")
			php, ok := t.distro.(PHPDistro)
			if !ok {
				rerr := t.Rollback()
				return &CheckError{
					Target:      tg,
					Label:       "PHP-FPM " + ver,
					Err:         errors.New("PHP-FPM distro support not configured"),
					RollbackErr: rerr,
				}
			}
			if t.ui != nil {
				t.ui.Info("Testing the PHP-FPM %s configuration", ver)
			}
			c, label = sys.Cmd{Name: php.PHPFPMBin(ver), Args: []string{"-t"}}, "PHP-FPM "+ver
		default:
			continue
		}
		res, err := t.runner.Run(ctx, c)
		if t.ui != nil {
			t.ui.LogOutput(res.Stdout)
			t.ui.LogOutput(res.Stderr)
		}
		if tg == "nginx" && t.distro != nil {
			_ = t.distro.NginxFixLabels(ctx) // nginx -t as root can leave a mislabeled pid file
		}
		if err != nil {
			rerr := t.Rollback()
			out := make([]byte, 0, len(res.Stdout)+len(res.Stderr))
			out = append(out, res.Stdout...)
			out = append(out, res.Stderr...)
			ce := &CheckError{
				Target:      tg,
				Label:       label,
				Cmd:         c.Name,
				Output:      out,
				Err:         err,
				RollbackErr: rerr,
			}
			if t.ui != nil {
				if lp := t.ui.LogPath(); lp != "" {
					t.ui.ErrRaw(t.ui.TailLog(15))
					ce.Details = "(details: " + lp + ")"
				} else if tail := t.ui.Tail(strings.TrimSpace(string(out))+"\n", 15); strings.TrimSpace(tail) != "" {
					ce.Details = "\n" + strings.TrimSuffix(tail, "\n")
				}
			}
			return ce
		}
	}
	return nil
}

// Commit validates, reloads (or restarts) each target's service, and drops the
// snapshot. If reload/restart fails, it rolls back and re-applies the old config.
// Dry-run validates but does not touch services.
func (t *Txn) Commit(ctx context.Context, restart bool, targets ...string) error {
	if err := t.Check(ctx, targets...); err != nil {
		return err
	}
	var attempted []string
	for _, tg := range targets {
		var svc string
		switch {
		case tg == "nginx":
			svc = "nginx"
		case strings.HasPrefix(tg, "php-fpm:"):
			php, ok := t.distro.(PHPDistro)
			if !ok {
				verb := "reload"
				if restart {
					verb = "restart"
				}
				rerr := t.restore()
				t.end()
				return &ReloadError{
					Service:     tg,
					Verb:        verb,
					Err:         errors.New("PHP-FPM distro support not configured"),
					RollbackErr: rerr,
				}
			}
			svc = php.PHPFPMService(strings.TrimPrefix(tg, "php-fpm:"))
		default:
			continue
		}
		verb := "reload"
		if restart {
			verb = "restart"
		}
		if t.ui != nil && t.ui.DrySkip(verb+" "+svc) {
			continue
		}
		apply := t.svcs.Reload
		if restart {
			apply = t.svcs.Restart
		}
		attempted = append(attempted, svc)
		if err := apply(ctx, svc); err != nil {
			// Re-apply the old config before another change can take the lock.
			rerr := t.restore()
			recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			var reapplyErr error
			for _, service := range slices.Backward(attempted) {
				if err := apply(recovery, service); err != nil {
					reapplyErr = errors.Join(reapplyErr, fmt.Errorf("%s: %w", service, err))
				}
			}
			t.end()
			return &ReloadError{
				Service:     svc,
				Verb:        verb,
				Err:         err,
				RollbackErr: rerr,
				ReapplyErr:  reapplyErr,
			}
		}
	}
	t.end()
	return nil
}
