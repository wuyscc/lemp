package helper

import (
	"context"
	"encoding/json"
	"errors"

	"meow/internal/core/hostunit"
	coreupdate "meow/internal/core/update"
	"meow/internal/panel/helper/rpc"
)

// systemSelfUpdate launches `meow update` in a detached transient systemd
// unit so binary replacement and the subsequent restart of meow-helper and
// meow-panel run outside the helper's sandbox and survive helper shutdown.
func (s *Server) systemSelfUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SelfUpdateArgs](raw)
	if err != nil {
		return nil, err
	}
	runner := hostunit.Runner{Sys: s.cfg.Runner, Env: helperEnv}
	launch, err := coreupdate.StartPanelUpdate(ctx, s.cfg.Root, runner, coreupdate.ReleaseApproval(args))
	if err != nil {
		return nil, mapPanelUpdateError(err)
	}
	return rpc.SelfUpdateResult{Unit: launch.Unit, ID: launch.ID}, nil
}

func (s *Server) systemSelfUpdateStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SelfUpdateStatusArgs](raw)
	if err != nil {
		return nil, err
	}
	runner := hostunit.Runner{Sys: s.cfg.Runner, Env: helperEnv}
	attempt, err := coreupdate.PanelUpdateStatus(ctx, s.cfg.Root, runner, args.ID)
	if err != nil {
		return nil, mapPanelUpdateError(err)
	}
	return rpc.SelfUpdateStatus{Version: attempt.Version, State: attempt.State}, nil
}

func mapPanelUpdateError(err error) error {
	var pe *coreupdate.PanelUpdateError
	if !errors.As(err, &pe) {
		return errf(rpc.CodeExecFailed, err.Error())
	}
	switch pe.Kind {
	case coreupdate.PanelUpdateErrInvalid:
		return errf(rpc.CodeInvalidArgs, pe.Error())
	case coreupdate.PanelUpdateErrBusy:
		return errf(rpc.CodeBusy, pe.Error())
	case coreupdate.PanelUpdateErrNotFound:
		return errf(rpc.CodeNotFound, pe.Error())
	case coreupdate.PanelUpdateErrTimeout:
		return errf(rpc.CodeTimeout, pe.Error())
	case coreupdate.PanelUpdateErrIO:
		return errf(rpc.CodeIO, pe.Error())
	default:
		return errf(rpc.CodeExecFailed, pe.Error())
	}
}
