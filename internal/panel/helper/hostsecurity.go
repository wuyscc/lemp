package helper

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"meow/internal/core/hostlock"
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

func securityChangeResult[T any](result T, err error) (T, error) {
	if err == nil {
		return result, nil
	}
	var he *hostsecurity.Error
	if errors.As(err, &he) {
		switch he.Kind {
		case hostsecurity.KindValidation:
			return result, &rpc.Error{Code: rpc.CodeInvalidArgs, Field: he.Field, Message: he.Error()}
		case hostsecurity.KindConflict:
			return result, errf(rpc.CodeConflict, he.Error())
		}
	}
	if errors.Is(err, hostlock.ErrBusy) {
		return result, errf(rpc.CodeBusy, err.Error())
	}
	return result, errf(rpc.CodeExecFailed, err.Error())
}

func (s *Server) securitySSH(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.hostSecurity().SSH(ctx)
}

func (s *Server) securitySSHStage(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SSHArgs](raw)
	if err != nil {
		return nil, err
	}
	if args.Password == nil || args.Interactive == nil {
		return nil, errf(rpc.CodeInvalidArgs, "both SSH password and keyboard-interactive settings are required")
	}
	return securityChangeResult(s.hostSecurity().StageSSH(ctx, hostsecurity.SSHSettings{
		Port: args.Port, Password: *args.Password, Interactive: *args.Interactive,
		RootLogin: args.RootLogin, MaxTries: args.MaxTries, Grace: args.Grace,
	}))
}

func (s *Server) securityNFT(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.hostSecurity().NFT(ctx)
}

func (s *Server) securityNFTStage(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.NFTArgs](raw)
	if err != nil {
		return nil, err
	}
	return securityChangeResult(s.hostSecurity().StageNFT(ctx, args.Ports))
}

func (s *Server) securityFinish(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SecurityFinishArgs](raw)
	if err != nil {
		return nil, err
	}
	if _, err := hex.DecodeString(args.ID); err != nil || len(args.ID) != 24 || (args.Decision != "confirm" && args.Decision != "cancel") {
		return nil, errf(rpc.CodeInvalidArgs, "an operation ID and confirm or cancel are required")
	}
	return securityChangeResult(struct{}{}, s.hostSecurity().Finish(ctx, args.ID, args.Decision == "confirm", false))
}

func (s *Server) securityProbes(_ context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.hostSecurity().Probes()
}

func (s *Server) securityProbesSet(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[hostsecurity.Probes](raw)
	if err != nil {
		return nil, err
	}
	host := s.hostSecurity()
	if _, err := securityChangeResult(struct{}{}, host.SetProbes(ctx, args)); err != nil {
		return nil, err
	}
	return host.Probes()
}

func (s *Server) clamAV(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	return s.hostSecurity().ClamAV(ctx)
}

func (s *Server) clamAVConfigure(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[hostsecurity.ClamAVConfig](raw)
	if err != nil {
		return nil, err
	}
	host := s.hostSecurity()
	if err := host.ConfigureClamAV(ctx, args); err != nil {
		return securityChangeResult(struct{}{}, err)
	}
	return s.hostSecurity().ClamAV(ctx)
}

func (s *Server) clamAVInstall(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	id, err := s.hostSecurity().StartClamAVInstall(ctx)
	return securityChangeResult(rpc.ToolRunResult{Job: id}, err)
}

func (s *Server) clamAVScan(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.ClamAVScanArgs](raw)
	if err != nil {
		return nil, err
	}
	if args.Domain != "" && !rpc.ValidDomain(args.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	id, err := s.hostSecurity().StartClamAVScan(ctx, args.Domain)
	return securityChangeResult(rpc.ToolRunResult{Job: id}, err)
}

func (s *Server) clamAVUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	id, err := s.hostSecurity().StartClamAVUpdate(ctx)
	return securityChangeResult(rpc.ToolRunResult{Job: id}, err)
}

func (s *Server) clamAVJob(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.ToolStatusArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidJobID(args.Job) || args.Offset < 0 {
		return nil, errf(rpc.CodeInvalidArgs, "invalid job or offset")
	}
	job, err := s.hostSecurity().ClamAVConsoleJob(ctx, args.Job, args.Offset)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errf(rpc.CodeNotFound, "no such ClamAV job")
	}
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	result := rpc.ToolStatusResult{
		ToolJob: rpc.ToolJob{
			ID: args.Job, Tool: "security.clamav." + job.Kind, Domain: job.Domain, State: "running", ExitCode: -1,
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
	return rpc.ClamAVJobResult{ToolStatusResult: result, Reports: job.Reports}, nil
}

func (s *Server) clamAVReport(_ context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.ClamAVReportArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidClamAVReportID(args.ID) || args.Offset < 0 {
		return nil, errf(rpc.CodeInvalidArgs, "invalid report or offset")
	}
	page, err := s.hostSecurity().ClamAVReportFindings(args.ID, args.Offset)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errf(rpc.CodeNotFound, "no such ClamAV report")
	}
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	return page, nil
}
