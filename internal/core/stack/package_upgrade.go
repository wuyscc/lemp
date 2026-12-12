package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/packages"
	"meow/internal/core/txn"
)

// PackageUpgradeOptions configure UpgradePackages.
type PackageUpgradeOptions struct {
	Scope packages.Scope
	// Confirm approves the pending list before anything is upgraded; nil
	// approves it. Returning false stops without changing the host.
	Confirm func(pending []packages.Update) (bool, error)
}

// ErrUpgradeCancelled is returned when Confirm declines the upgrade.
var ErrUpgradeCancelled = errors.New("package upgrade cancelled")

// ExitInstallBusy is the exit status of meow packages upgrade when the
// install lock is held (EX_TEMPFAIL), so the panel helper, which runs the
// command in a host unit, can report the job as busy.
const ExitInstallBusy = 75

// UpgradeInProgressError reports a busy install lock: an install, a resume,
// meow update or another package upgrade holds it.
type UpgradeInProgressError struct{ *hostlock.BusyError }

func (e UpgradeInProgressError) Error() string {
	return "an install, update or package upgrade is in progress (" + e.HeldBy() + "); try again after it finishes"
}

func (e UpgradeInProgressError) Unwrap() error { return e.BusyError }

// UpgradePackages applies the pending package upgrades of opts.Scope (a
// Package upgrade, see GLOSSARY.md). It takes the install lock fail fast, so
// no install or meow update interleaves, refreshes repository metadata, runs
// apt or dnf (which outlive a cancelled ctx), and only then restarts the
// database (EL only) and reloads nginx and the affected PHP-FPM services; the reloads hold the config lock, apt never
// does (ADR 0001 rule B). It refreshes the package check last. A dry run
// reports the cached list and the command, and runs nothing.
//
// The env and distro must be loaded. It returns the packages it upgraded.
func (s *Stack) UpgradePackages(ctx context.Context, opts PackageUpgradeOptions) ([]packages.Update, error) {
	if s.Env == nil || s.Distro == nil {
		return nil, errors.New("the stack environment is not loaded")
	}
	pm := s.packageManager()
	u := s.opts.UI
	if s.opts.DryRun {
		cached, err := pm.Cached(opts.Scope)
		if err != nil {
			return nil, err
		}
		s.reportPending(opts.Scope, cached.Updates)
		if len(cached.Updates) > 0 {
			u.Info("[dry-run] would run: %s", pm.UpgradeCmd(opts.Scope, cached.Updates))
			if units := s.affectedUnits(pm.Affected(cached.Updates)); len(units) > 0 {
				u.Info("[dry-run] would then restart or reload: %s", strings.Join(units, ", "))
			}
		}
		return nil, nil
	}

	lockCtx, unlock, err := s.opts.State.LockInstallResume(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("meow has not set up this server")
	}
	if busy, ok := errors.AsType[*hostlock.BusyError](err); ok {
		return nil, UpgradeInProgressError{busy}
	}
	if err != nil {
		return nil, fmt.Errorf("locking the stack installation: %w", err)
	}
	defer unlock()
	ctx = lockCtx

	u.Info("Refreshing repository metadata")
	pending, err := pm.Pending(ctx, opts.Scope)
	if err != nil {
		return nil, err
	}
	s.reportPending(opts.Scope, pending)
	if len(pending) == 0 {
		s.refreshPackageCheck(ctx)
		return nil, nil
	}
	if opts.Confirm != nil {
		ok, err := opts.Confirm(pending)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrUpgradeCancelled
		}
	}
	// apt and dnf handle SIGINT, SIGTERM and SIGHUP themselves; a cancelled
	// ctx would SIGKILL them mid-dpkg. The lock token survives (rule C).
	upgraded, err := pm.Upgrade(context.WithoutCancel(ctx), u, opts.Scope, pending)
	if err != nil {
		s.refreshPackageCheck(ctx)
		return nil, err
	}
	restartErr := s.restartUpgraded(ctx, pm.Affected(upgraded))
	s.refreshPackageCheck(ctx)
	if restartErr != nil {
		return upgraded, fmt.Errorf("packages upgraded, but a service did not restart: %w", restartErr)
	}
	if len(upgraded) > 0 {
		u.OK("Upgraded %d package(s)", len(upgraded))
	}
	return upgraded, nil
}

func (s *Stack) reportPending(scope packages.Scope, pending []packages.Update) {
	label := "LEMP"
	if scope == packages.ScopeSystem {
		label = "system"
	}
	if len(pending) == 0 {
		s.info("No %s package updates available.", label)
		return
	}
	s.info("%d %s package update(s):", len(pending), label)
	for _, p := range pending {
		s.info("  %s %s -> %s", p.Name, p.Installed, p.Candidate)
	}
}

// affectedUnits names the units restartUpgraded acts on, in its order.
func (s *Stack) affectedUnits(a packages.Affected) []string {
	var units []string
	if db := s.dbRestartUnit(a); db != "" {
		units = append(units, db)
	}
	if a.Nginx {
		units = append(units, "nginx")
	}
	for _, p := range s.Env.PHP {
		for _, ver := range a.PHP {
			if p.Ver == ver {
				if unit := PHPServiceUnit(s.Distro, p); unit != "" {
					units = append(units, unit)
				}
			}
		}
	}
	return units
}

// dbRestartUnit is the database unit to restart after its packages were
// upgraded. Only EL needs it: Debian's mariadb and mysql maintainer scripts
// restart the server themselves, and a second restart is another outage.
func (s *Stack) dbRestartUnit(a packages.Affected) string {
	if !a.DB || s.Env.Family != "rhel" {
		return ""
	}
	return DBServiceUnit(s.Env)
}

// restartUpgraded restarts the database (EL only), outside the config lock since it
// reads no nginx or PHP configuration, then reloads nginx and PHP-FPM under
// the config lock so no half-written configuration is loaded. A PHP-FPM
// reload is a graceful restart that runs the new binary and lets running
// requests finish. It tries every unit and joins the failures.
func (s *Stack) restartUpgraded(ctx context.Context, a packages.Affected) error {
	if !a.Any() {
		return nil
	}
	var errs []error
	if db := s.dbRestartUnit(a); db != "" {
		errs = append(errs, s.Svc.Restart(ctx, db))
	}
	reload := s.affectedUnits(packages.Affected{Nginx: a.Nginx, PHP: a.PHP})
	if len(reload) == 0 {
		return errors.Join(errs...)
	}
	lockCtx, release, err := hostlock.Acquire(ctx, hostlock.Config(s.opts.Root), hostlock.Options{Wait: txn.DefaultLockWait})
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	defer release()
	for _, unit := range reload {
		errs = append(errs, s.Svc.Reload(lockCtx, unit))
	}
	return errors.Join(errs...)
}

// refreshPackageCheck records the post-upgrade package state for the panel
// and meow update --check-packages. A failure only warns.
func (s *Stack) refreshPackageCheck(ctx context.Context) {
	// It runs after an interrupted upgrade too, so it outlives ctx briefly.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	status, err := s.packageManager().Refresh(ctx, true)
	switch {
	case err != nil:
		s.opts.UI.Warn("Could not refresh the package check: %v", err)
	case status.Error != "":
		s.opts.UI.Warn("Package check: %s", status.Error)
	}
}
