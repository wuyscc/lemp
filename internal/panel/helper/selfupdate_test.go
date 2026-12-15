package helper

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"meow/internal/core/sys"
	coreupdate "meow/internal/core/update"
	"meow/internal/panel/helper/rpc"
)

const approvedRelease = `{"version":"v0.2.0","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`

func TestSystemSelfUpdateStartsDetachedUnit(t *testing.T) {
	s, fx := newTestServer(t)

	out, err := s.systemSelfUpdate(context.Background(), []byte(approvedRelease))
	if err != nil {
		t.Fatalf("systemSelfUpdate: %v", err)
	}
	res := out.(rpc.SelfUpdateResult)
	if !rpc.ValidJobID(res.ID) || res.Unit != coreupdate.SelfUpdateUnitPrefix+res.ID+".service" {
		t.Fatalf("unexpected unit %q", res.Unit)
	}
	var ranSystemdRun bool
	for _, call := range fx.calls {
		if strings.Join(call, " ") == "systemd-run --collect --quiet --service-type=exec --unit="+res.Unit+" /usr/local/bin/meow update --panel-attempt "+res.ID {
			ranSystemdRun = true
		}
	}
	if !ranSystemdRun {
		t.Fatalf("systemd-run not called with expected args; calls = %v", fx.calls)
	}

	attempt, err := (coreupdate.ReleaseAttempts{Root: s.cfg.Root}).Read(res.ID)
	if err != nil || attempt.Version != "v0.2.0" || attempt.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("approved release receipt = %+v, %v", attempt, err)
	}
	statusArgs, err := json.Marshal(rpc.SelfUpdateStatusArgs{ID: res.ID})
	if err != nil {
		t.Fatal(err)
	}
	activeKey := "systemctl list-units --type=service --state=activating,active,deactivating --no-legend --plain " + res.Unit
	fx.out[activeKey] = []byte(res.Unit + " loaded active running meow update\n")
	status, err := s.systemSelfUpdateStatus(t.Context(), statusArgs)
	if err != nil || status != (rpc.SelfUpdateStatus{Version: "v0.2.0", State: "running"}) {
		t.Fatalf("active update = %+v, %v", status, err)
	}
	delete(fx.out, activeKey)
	status, err = s.systemSelfUpdateStatus(t.Context(), statusArgs)
	if err != nil || status != (rpc.SelfUpdateStatus{Version: "v0.2.0", State: "interrupted"}) {
		t.Fatalf("interrupted update = %+v, %v", status, err)
	}
}

func TestSystemSelfUpdateRefusesConcurrentUnit(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["systemctl list-units --type=service --state=activating,active,deactivating --no-legend --plain meow-self-update-*.service"] = []byte(
		"meow-self-update-abc.service loaded active running /usr/local/bin/meow update\n",
	)

	_, err := s.systemSelfUpdate(context.Background(), []byte(approvedRelease))
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeBusy {
		t.Fatalf("got %v, want CodeBusy", err)
	}
}

func TestSystemSelfUpdateFailsClosedWhenUnitQueryFails(t *testing.T) {
	s, _ := newTestServer(t)
	s.cfg.Runner = runnerFunc(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		if c.Name != "systemctl" {
			t.Errorf("unexpected command %s", c.Name)
		}
		return sys.Result{}, errors.New("systemd query failed")
	})
	_, err := s.systemSelfUpdate(t.Context(), []byte(approvedRelease))
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeExecFailed {
		t.Fatalf("got %v, want CodeExecFailed", err)
	}
}

func TestSystemSelfUpdatePropagatesSystemdRunFailure(t *testing.T) {
	s, _ := newTestServer(t)
	origRunner := s.cfg.Runner
	s.cfg.Runner = runnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		if c.Name == "systemd-run" {
			return sys.Result{Stderr: []byte("failed")}, errors.New("exit 1")
		}
		return origRunner.Run(ctx, c)
	})

	_, err := s.systemSelfUpdate(context.Background(), []byte(approvedRelease))
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeExecFailed {
		t.Fatalf("got %v, want CodeExecFailed", err)
	}
}

type runnerFunc func(context.Context, sys.Cmd) (sys.Result, error)

func (f runnerFunc) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) { return f(ctx, c) }
