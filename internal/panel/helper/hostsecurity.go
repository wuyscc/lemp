package helper

import (
	"context"
	"encoding/json"
	"errors"

	"meow/internal/core/fail2ban"
	"meow/internal/core/hostsecurity"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) hostSecurity() hostsecurity.Manager {
	family := "debian"
	if s.cfg.SELinux {
		family = "rhel"
	}
	return hostsecurity.Manager{Root: s.cfg.Root, Runner: s.cfg.Runner, Family: family}
}

func hostSecRead[Out any](s *Server, fn func(hostsecurity.Manager, context.Context) (Out, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if _, err := decodeArgs[struct{}](raw); err != nil {
			return nil, err
		}
		return coreErrResult(fn(s.hostSecurity(), ctx))
	}
}

func hostSecCall[In, Out any](s *Server, fn func(hostsecurity.Manager, context.Context, In) (Out, error)) func(context.Context, json.RawMessage) (any, error) {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		args, err := decodeArgs[In](raw)
		if err != nil {
			return nil, err
		}
		return coreErrResult(fn(s.hostSecurity(), ctx, args))
	}
}

func hostSecRun(s *Server, fn func(hostsecurity.Manager, context.Context) (string, error)) func(context.Context, json.RawMessage) (any, error) {
	return hostSecRead(s, func(m hostsecurity.Manager, ctx context.Context) (rpc.ToolRunResult, error) {
		id, err := fn(m, ctx)
		return rpc.ToolRunResult{Job: id}, err
	})
}

func clamAVJobResult(id string, job hostsecurity.ClamAVConsole) rpc.ClamAVJobResult {
	result := rpc.ToolStatusResult{
		ToolJob: rpc.ToolJob{
			ID: id, Tool: "security.clamav." + job.Kind, Domain: job.Domain, State: "running", ExitCode: -1,
			StartedAt: job.StartedAt, FinishedAt: job.FinishedAt,
		},
		Output: job.Output, Offset: job.Offset, NextOffset: job.NextOffset, Truncated: job.Truncated,
	}
	switch job.State {
	case "completed":
		result.State, result.ExitCode = "ok", 0
	case "failed":
		result.State, result.ExitCode = "failed", 1
	case "interrupted":
		result.State, result.ErrorCode = "failed", "interrupted"
	}
	return rpc.ClamAVJobResult{ToolStatusResult: result, Reports: job.Reports}
}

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
