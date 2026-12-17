package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"meow/internal/core/hostunit"
	"meow/internal/core/packages"
	"meow/internal/core/stack"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) phpPackages(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.PHPVersionArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requirePHP(args.PHP); err != nil {
		return nil, err
	}
	stk := s.newStack(io.Discard)
	env, err := s.stateStore().LoadEnv()
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	stk.Env = env
	if _, err := stk.EnsureDistro(); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	return stk.PHPExtensionCatalog(ctx, args.PHP)
}

func (s *Server) packageStatus(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return packages.New(packages.Options{Root: s.cfg.Root}).Status()
}

func (s *Server) packageCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.checkPackages(ctx, raw, packages.ScopeLEMP)
}

func (s *Server) packageSystem(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return packages.New(packages.Options{Root: s.cfg.Root}).SystemStatus()
}

func (s *Server) packageSystemCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.checkPackages(ctx, raw, packages.ScopeSystem)
}

func (s *Server) checkPackages(ctx context.Context, raw json.RawMessage, scope packages.Scope) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	env, err := s.stateStore().LoadEnv()
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	manager := packages.New(packages.Options{
		Root:           s.cfg.Root,
		Runner:         s.cfg.Runner,
		Env:            env,
		AdvisoryClient: &http.Client{Timeout: 30 * time.Second},
	})
	return manager.Check(ctx, scope, true)
}

// packageUpgradeTimeout bounds how long the panel job follows an upgrade. It
// is not a limit on the upgrade itself: the host unit has no runtime limit,
// and a job that stops following leaves the unit running.
const packageUpgradeTimeout = 3 * time.Hour

// packageUpgrade starts a Package upgrade as a single-flight tools job,
// recorded as "panel job packages.upgrade <scope>".
func (s *Server) packageUpgrade(_ context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PackageUpgradeArgs](raw)
	if err != nil {
		return nil, err
	}
	scope, err := packages.ParseScope(a.Scope)
	if err != nil {
		return nil, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "scope", Message: "expected lemp or system"}
	}
	id, err := s.tools.Start(
		rpc.ActionPackageUpgrade, string(scope), packageUpgradeTimeout, nil,
		func(ctx context.Context, out io.Writer) error {
			return s.runPackageUpgrade(ctx, out, scope)
		},
		nil,
	)
	if err != nil {
		return nil, err
	}
	return rpc.ToolRunResult{Job: id}, nil
}

// runPackageUpgrade runs `meow packages upgrade --yes` in its own transient
// host unit. The helper's sandbox (ProtectSystem=strict) would stop dpkg from
// writing /usr and /etc, and apt must never be killed mid-dpkg: when the job
// stops following (timeout or helper shutdown) the unit keeps running in its
// own cgroup; meow ignores SIGPIPE there, so losing the output pipe does not
// stop the steps after apt. The CLI takes the install lock itself (ADR 0001 rule A) and
// exits with stack.ExitInstallBusy when it is held.
func (s *Server) runPackageUpgrade(ctx context.Context, out io.Writer, scope packages.Scope) error {
	id, err := newJobID()
	if err != nil {
		return err
	}
	unit := "meow-pkg-upgrade-" + id + ".service"
	cmd := []string{"/usr/local/bin/meow", "packages", "upgrade", "--yes"}
	if scope == packages.ScopeSystem {
		cmd = append(cmd, "--system")
	}
	w := hostunit.NewRedactingLineWriter(out)
	_, err = (hostunit.Runner{Sys: s.cfg.Runner}).RunSync(ctx, hostunit.UnitSpec{
		Unit:        unit,
		ServiceType: "exec",
		Stdout:      w,
		Stderr:      w,
		Command:     cmd,
	})
	w.Flush()
	if ctx.Err() != nil {
		// Killing the waiting systemd-run client leaves the unit running.
		return fmt.Errorf("stopped following the package upgrade; it keeps running in %s and still reloads the services and refreshes the package check, but its further output is not shown (see systemctl status %s and /var/log/meow-lemp/cli)", unit, unit)
	}
	if ee, ok := errors.AsType[*sys.ExitError](err); ok && ee.Code == stack.ExitInstallBusy {
		return &jobError{error: errors.New("an install, update or package upgrade is in progress; try again after it finishes"), code: rpc.CodeBusy}
	}
	return err
}
