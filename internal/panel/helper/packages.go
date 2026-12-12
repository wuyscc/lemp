package helper

import (
	"context"
	"encoding/json"
	"io"
	"runtime"

	"meow/internal/core/packages"
	"meow/internal/core/stack"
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
	return (packages.Manager{Root: s.cfg.Root}).Status()
}

func (s *Server) packageCheck(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.checkPackages(ctx, raw, packages.ScopeLEMP)
}

func (s *Server) packageSystem(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return (packages.Manager{Root: s.cfg.Root}).SystemStatus()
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
	manager := packages.Manager{Root: s.cfg.Root, Runner: s.cfg.Runner, Env: env, Arch: runtime.GOARCH}
	return manager.Check(ctx, scope, true)
}

// packageUpgrade starts a Package upgrade as a single-flight tools job. The
// job runs the upgrade in process and takes the install lock itself, fail
// fast, recorded as "panel job packages.upgrade <scope>".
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
		rpc.ActionPackageUpgrade, string(scope), s.cfg.ToolTimeout, nil,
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

func (s *Server) runPackageUpgrade(ctx context.Context, out io.Writer, scope packages.Scope) error {
	stk := s.newStack(out)
	if _, err := stk.LoadAll(); err != nil {
		return err
	}
	_, err := stk.UpgradePackages(ctx, stack.PackageUpgradeOptions{Scope: scope})
	if busy, ok := busyError(err); ok {
		return &jobError{error: err, code: busy.Code}
	}
	return err
}
