package helper

import (
	"context"
	"errors"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func TestSystemSelfUpdateStartsDetachedUnit(t *testing.T) {
	s, fx := newTestServer(t)

	out, err := s.systemSelfUpdate(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatalf("systemSelfUpdate: %v", err)
	}
	res := out.(rpc.SelfUpdateResult)
	if !strings.HasPrefix(res.Unit, selfUpdateUnitPrefix) || !strings.HasSuffix(res.Unit, ".service") {
		t.Fatalf("unexpected unit %q", res.Unit)
	}
	var ranSystemdRun bool
	for _, call := range fx.calls {
		if strings.Join(call, " ") == "systemd-run --collect --quiet --service-type=exec --unit="+res.Unit+" --setenv=MEOW_YES=1 /usr/local/bin/meow update" {
			ranSystemdRun = true
		}
	}
	if !ranSystemdRun {
		t.Fatalf("systemd-run not called with expected args; calls = %v", fx.calls)
	}
}

func TestSystemSelfUpdateRefusesConcurrentUnit(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["systemctl list-units --type=service --state=activating,active --no-legend --plain meow-self-update-*.service"] = []byte(
		"meow-self-update-abc.service loaded active running /usr/local/bin/meow update\n",
	)

	_, err := s.systemSelfUpdate(context.Background(), []byte(`{}`))
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeBusy {
		t.Fatalf("got %v, want CodeBusy", err)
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

	_, err := s.systemSelfUpdate(context.Background(), []byte(`{}`))
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeExecFailed {
		t.Fatalf("got %v, want CodeExecFailed", err)
	}
}

type runnerFunc func(context.Context, sys.Cmd) (sys.Result, error)

func (f runnerFunc) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) { return f(ctx, c) }
