package helper

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"meow/internal/core/hostsecurity"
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
