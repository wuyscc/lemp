package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func TestHostSecurityActionValidationAndNotFound(t *testing.T) {
	srv, err := New(Config{Root: t.TempDir(), Runner: &fakeExec{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	cases := []struct {
		action string
		args   any
		want   string
	}{
		{rpc.ActionSecuritySSHStage, hostsecurity.SSHArgs{Port: 2222, RootLogin: "no", MaxTries: 3, Grace: 30}, rpc.CodeInvalidArgs},
		{rpc.ActionSecurityFinish, hostsecurity.FinishArgs{ID: "bad", Decision: "confirm"}, rpc.CodeInvalidArgs},
		{rpc.ActionClamAVScan, hostsecurity.ClamAVScanArgs{Domain: "bad domain"}, rpc.CodeInvalidArgs},
		{rpc.ActionClamAVJob, rpc.ToolStatusArgs{Job: "bad", Offset: 0}, rpc.CodeInvalidArgs},
		{rpc.ActionClamAVJob, rpc.ToolStatusArgs{Job: "0123456789abcdef", Offset: 0}, rpc.CodeNotFound},
		{rpc.ActionClamAVReport, hostsecurity.ClamAVReportArgs{ID: "bad", Offset: 0}, rpc.CodeInvalidArgs},
		{rpc.ActionClamAVReport, hostsecurity.ClamAVReportArgs{ID: strings.Repeat("a", 64), Offset: 0}, rpc.CodeNotFound},
	}

	for _, tc := range cases {
		raw, err := json.Marshal(tc.args)
		if err != nil {
			t.Fatalf("%s marshal: %v", tc.action, err)
		}
		resp := srv.Handle(ctx, rpc.Request{Action: tc.action, Args: raw})
		if resp.OK || resp.Error == nil || resp.Error.Code != tc.want {
			t.Errorf("%s(%s): resp = %+v, want error code %s", tc.action, raw, resp, tc.want)
		}
	}
}

func TestClamAVFailedActionLogsStep(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	srv, err := New(Config{Root: t.TempDir(), Runner: sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name == "systemd-run" || cmd.String() == "systemctl enable meow-clamav-daily.timer" {
			return sys.Result{ExitCode: 1, Stderr: []byte("unit error https://user:secret@example.test\n")}, errors.New("exit status 1")
		}
		return sys.Result{}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action string
		args   string
		step   string
	}{
		{rpc.ActionClamAVConfigure, `{"daily":true,"hour":3}`, "enable ClamAV timer"},
		{rpc.ActionClamAVInstall, `{}`, "start ClamAV install job"},
	} {
		logs.Reset()
		resp := srv.Handle(t.Context(), rpc.Request{Action: tc.action, Args: json.RawMessage(tc.args)})
		if resp.OK || resp.Error == nil || resp.Error.Code != rpc.CodeExecFailed {
			t.Fatalf("%s returned %+v", tc.action, resp)
		}
		if line := logs.String(); !strings.Contains(line, tc.action) || !strings.Contains(line, tc.step) ||
			!strings.Contains(line, "unit error https://***@example.test") || strings.Contains(line, "secret") {
			t.Fatalf("missing sanitized failure in helper log: %q", line)
		}
	}
}
