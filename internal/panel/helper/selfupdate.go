package helper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"meow/internal/core/hostunit"
	coreupdate "meow/internal/core/update"
	"meow/internal/panel/helper/rpc"
)

const selfUpdateUnitPrefix = "meow-self-update-"

// systemSelfUpdate launches `meow update` in a detached transient systemd
// unit so binary replacement and the subsequent restart of meow-helper and
// meow-panel run outside the helper's sandbox and survive helper shutdown.
func (s *Server) systemSelfUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SelfUpdateArgs](raw)
	if err != nil {
		return nil, err
	}
	approval := coreupdate.ReleaseApproval(args)
	if !approval.Valid() {
		return nil, errf(rpc.CodeInvalidArgs, "invalid release approval")
	}
	runner := hostunit.Runner{Sys: s.cfg.Runner, Env: helperEnv}
	units, err := runner.ActiveUnits(ctx, selfUpdateUnitPrefix+"*.service")
	if err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	if len(units) > 0 {
		return nil, errf(rpc.CodeBusy, "a meow update is already running")
	}

	id, err := newJobID()
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	unit := selfUpdateUnitPrefix + id + ".service"
	if err := (coreupdate.ReleaseAttempts{Root: s.cfg.Root}).Begin(id, approval); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if res, err := runner.Start(ctx, hostunit.UnitSpec{
		Unit:        unit,
		ServiceType: "exec",
		Command:     []string{"/usr/local/bin/meow", "update", "--panel-attempt", id},
	}); err != nil {
		if ctx.Err() != nil {
			return nil, errf(rpc.CodeTimeout, "systemd-run: "+ctx.Err().Error())
		}
		return nil, errf(rpc.CodeExecFailed, strings.TrimSpace("systemd-run: "+err.Error()+"\n"+string(combinedOutput(res))))
	}
	return rpc.SelfUpdateResult{Unit: unit, ID: id}, nil
}

func (s *Server) systemSelfUpdateStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.SelfUpdateStatusArgs](raw)
	if err != nil {
		return nil, err
	}
	store := coreupdate.ReleaseAttempts{Root: s.cfg.Root}
	attempt, err := store.Read(args.ID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errf(rpc.CodeNotFound, "release attempt not found")
	}
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if attempt.State == "running" {
		unit := selfUpdateUnitPrefix + args.ID + ".service"
		runner := hostunit.Runner{Sys: s.cfg.Runner, Env: helperEnv}
		units, err := runner.ActiveUnits(ctx, unit)
		if err != nil {
			return nil, errf(rpc.CodeExecFailed, err.Error())
		}
		if !slices.Contains(units, unit) {
			// The worker may have written the receipt and exited during the unit query.
			attempt, err = store.Read(args.ID)
			if err != nil {
				return nil, errf(rpc.CodeIO, err.Error())
			}
			if attempt.State == "running" {
				attempt.State = "interrupted"
			}
		}
	}
	return rpc.SelfUpdateStatus{Version: attempt.Version, State: attempt.State}, nil
}
