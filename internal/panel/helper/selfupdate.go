package helper

import (
	"context"
	"encoding/json"
	"strings"

	"meow/internal/core/hostunit"
	"meow/internal/panel/helper/rpc"
)

const selfUpdateUnitPrefix = "meow-self-update-"

// systemSelfUpdate launches `meow update` in a detached transient systemd
// unit so binary replacement and the subsequent restart of meow-helper and
// meow-panel run outside the helper's sandbox and survive helper shutdown.
func (s *Server) systemSelfUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	runner := hostunit.Runner{Sys: s.cfg.Runner}
	if units, err := runner.ActiveUnits(ctx, selfUpdateUnitPrefix+"*.service"); err == nil && len(units) > 0 {
		return nil, errf(rpc.CodeBusy, "a meow update is already running")
	}

	id, err := newJobID()
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	unit := selfUpdateUnitPrefix + id + ".service"
	runner.Env = helperEnv
	if res, err := runner.Start(ctx, hostunit.UnitSpec{
		Unit:        unit,
		ServiceType: "exec",
		Env:         []string{"MEOW_YES=1"},
		Command:     []string{"/usr/local/bin/meow", "update"},
	}); err != nil {
		if ctx.Err() != nil {
			return nil, errf(rpc.CodeTimeout, "systemd-run: "+ctx.Err().Error())
		}
		return nil, errf(rpc.CodeExecFailed, strings.TrimSpace("systemd-run: "+err.Error()+"\n"+string(combinedOutput(res))))
	}
	return rpc.SelfUpdateResult{Unit: unit}, nil
}
