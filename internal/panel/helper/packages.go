package helper

import (
	"context"
	"encoding/json"
	"io"
	"runtime"

	"meow/internal/core/packages"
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
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	env, err := s.stateStore().LoadEnv()
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	manager := packages.Manager{Root: s.cfg.Root, Runner: s.cfg.Runner, Env: env, Arch: runtime.GOARCH}
	return manager.Refresh(ctx, true)
}
