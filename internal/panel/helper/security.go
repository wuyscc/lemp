package helper

import (
	"context"
	"encoding/json"
	"errors"

	"meow/internal/core/fail2ban"
	"meow/internal/core/hostsecurity"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) fail2ban(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	client := fail2ban.Client{Runner: s.cfg.Runner, Env: helperEnv}
	status, err := client.Status(ctx)
	if err != nil {
		return nil, errf(rpc.CodeTimeout, err.Error())
	}
	return status, nil
}

func (s *Server) fail2banChange(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.Fail2banChangeArgs](raw)
	if err != nil {
		return nil, err
	}
	client := fail2ban.Client{Runner: s.cfg.Runner, Env: helperEnv}
	if err := client.Change(ctx, args.Jail, args.IP, args.Ban); err != nil {
		code := rpc.CodeExecFailed
		if errors.Is(err, fail2ban.ErrInvalid) {
			code = rpc.CodeInvalidArgs
		} else if ctx.Err() != nil {
			code = rpc.CodeTimeout
		}
		return nil, errf(code, err.Error())
	}
	return struct{}{}, nil
}

func (s *Server) firewall(ctx context.Context, raw json.RawMessage) (any, error) {
	return hostSecRead(s, hostsecurity.Manager.Firewall)(ctx, raw)
}

func (s *Server) probeUFW(ctx context.Context) (rpc.FirewallBackend, error) {
	return coreErrResult(s.hostSecurity().ProbeUFW(ctx))
}

func (s *Server) probeFirewalld(ctx context.Context) (rpc.FirewallBackend, error) {
	return coreErrResult(s.hostSecurity().ProbeFirewalld(ctx))
}
