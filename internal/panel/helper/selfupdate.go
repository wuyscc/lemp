package helper

import (
	"context"
	"encoding/json"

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
		return nil, mapCoreErr(err)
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
		return nil, mapCoreErr(err)
	}
	return rpc.SelfUpdateStatus{Version: attempt.Version, State: attempt.State}, nil
}
