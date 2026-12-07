package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

type stubCaller struct {
	action string
	args   any
	resp   any
	err    error
}

func (s *stubCaller) Call(_ context.Context, action string, args, out any) error {
	s.action = action
	s.args = args
	if s.err != nil {
		return s.err
	}
	if out != nil && s.resp != nil {
		raw, err := json.Marshal(s.resp)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	return nil
}

func TestNewClientWithCallerAndTypedDispatch(t *testing.T) {
	ctx := context.Background()

	t.Run("result method decodes response", func(t *testing.T) {
		stub := &stubCaller{resp: SvcControlResult{State: "active"}}
		c := NewClientWithCaller(stub)

		res, err := c.SvcControl(ctx, SvcControlArgs{Unit: "nginx", Op: "status"})
		if err != nil {
			t.Fatalf("SvcControl: %v", err)
		}
		if stub.action != ActionSvcControl {
			t.Fatalf("action = %q, want %q", stub.action, ActionSvcControl)
		}
		if !reflect.DeepEqual(stub.args, SvcControlArgs{Unit: "nginx", Op: "status"}) {
			t.Fatalf("args = %#v", stub.args)
		}
		if res.State != "active" {
			t.Fatalf("State = %q, want active", res.State)
		}
	})

	t.Run("void method passes args and returns error", func(t *testing.T) {
		wantErr := &Error{Code: CodeNotFound, Message: "missing"}
		stub := &stubCaller{err: wantErr}
		c := NewClientWithCaller(stub)

		err := c.BackupDelete(ctx, "arc-1")
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if stub.action != ActionBackupDelete {
			t.Fatalf("action = %q, want %q", stub.action, ActionBackupDelete)
		}
		if !reflect.DeepEqual(stub.args, BackupIDArgs{ID: "arc-1"}) {
			t.Fatalf("args = %#v", stub.args)
		}
	})

	t.Run("snippet apply returns resolved result", func(t *testing.T) {
		stub := &stubCaller{resp: NginxSnippetResult{Vars: map[string]string{"k": "v"}}}
		c := NewClientWithCaller(stub)

		res, err := c.NginxSnippetApply(ctx, NginxSnippetArgs{Domain: "example.com", Name: "cors"})
		if err != nil {
			t.Fatalf("NginxSnippetApply: %v", err)
		}
		if stub.action != ActionNginxSnippetApply {
			t.Fatalf("action = %q, want %q", stub.action, ActionNginxSnippetApply)
		}
		if res.Vars["k"] != "v" {
			t.Fatalf("Vars = %#v", res.Vars)
		}
	})
}
