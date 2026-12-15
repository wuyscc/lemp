package helper

import (
	"errors"
	"fmt"
	"testing"

	"meow/internal/core/errs"
	"meow/internal/core/hostlock"
	"meow/internal/panel/helper/rpc"
)

func TestMapCoreErr(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantCode  string
		wantField string
		wantMsg   string
	}{
		{
			name:      "validation with field",
			err:       &errs.Error{Kind: errs.KindValidation, Message: "bad port", Fields: []errs.FieldError{{Field: "port", Message: "bad port"}}},
			wantCode:  rpc.CodeInvalidArgs,
			wantField: "port",
			wantMsg:   "bad port",
		},
		{
			name:     "validation without field",
			err:      &errs.Error{Kind: errs.KindValidation, Message: "invalid"},
			wantCode: rpc.CodeInvalidArgs,
			wantMsg:  "invalid",
		},
		{
			name:     "conflict",
			err:      &errs.Error{Kind: errs.KindConflict, Message: "pending"},
			wantCode: rpc.CodeConflict,
			wantMsg:  "pending",
		},
		{
			name:     "not found",
			err:      errs.Wrap(errs.KindNotFound, "", "", errors.New("missing")),
			wantCode: rpc.CodeNotFound,
			wantMsg:  "missing",
		},
		{
			name:     "busy",
			err:      errs.Wrap(errs.KindBusy, "", "", errors.New("in progress")),
			wantCode: rpc.CodeBusy,
			wantMsg:  "in progress",
		},
		{
			name:     "timeout",
			err:      errs.Wrap(errs.KindTimeout, "", "", errors.New("timed out")),
			wantCode: rpc.CodeTimeout,
			wantMsg:  "timed out",
		},
		{
			name:     "io",
			err:      errs.Wrap(errs.KindIO, "", "", errors.New("disk error")),
			wantCode: rpc.CodeIO,
			wantMsg:  "disk error",
		},
		{
			name:     "execution",
			err:      errs.Wrap(errs.KindExecution, "", "", errors.New("exit 1")),
			wantCode: rpc.CodeExecFailed,
			wantMsg:  "exit 1",
		},
		{
			name:     "hostlock busy",
			err:      fmt.Errorf("lock: %w", hostlock.ErrBusy),
			wantCode: rpc.CodeBusy,
		},
		{
			name:     "plain error",
			err:      errors.New("unexpected"),
			wantCode: rpc.CodeExecFailed,
			wantMsg:  "unexpected",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, got := coreErrResult(struct{}{}, tc.err)
			var he *rpc.Error
			if !errors.As(got, &he) {
				t.Fatalf("expected *rpc.Error, got %T (%v)", got, got)
			}
			if he.Code != tc.wantCode || he.Field != tc.wantField {
				t.Fatalf("got code=%q field=%q, want code=%q field=%q", he.Code, he.Field, tc.wantCode, tc.wantField)
			}
			if tc.wantMsg != "" && he.Message != tc.wantMsg {
				t.Fatalf("got message=%q, want %q", he.Message, tc.wantMsg)
			}
		})
	}
	if out, err := coreErrResult("ok", nil); err != nil || out != "ok" {
		t.Fatalf("coreErrResult(ok, nil) = %q, %v", out, err)
	}
}
