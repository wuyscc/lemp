package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"meow/internal/core/packages"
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

	t.Run("package methods dispatch expected actions", func(t *testing.T) {
		stub := &stubCaller{resp: packages.Catalog{Available: []packages.Package{{Name: "php8.3-amqp", Version: "2.1"}}}}
		c := NewClientWithCaller(stub)
		cat, err := c.PHPPackages(ctx, "8.3")
		if err != nil || stub.action != ActionPHPPackages || len(cat.Available) != 1 {
			t.Fatalf("PHPPackages: cat=%+v err=%v action=%q", cat, err, stub.action)
		}

		stub = &stubCaller{resp: packages.Status{Updates: []packages.Update{{Name: "nginx"}}}}
		c = NewClientWithCaller(stub)
		st, err := c.PackageStatus(ctx, false)
		if err != nil || stub.action != ActionPackageStatus || len(st.Updates) != 1 {
			t.Fatalf("PackageStatus(false): st=%+v err=%v action=%q", st, err, stub.action)
		}
		if _, err := c.PackageStatus(ctx, true); err != nil || stub.action != ActionPackageSystem {
			t.Fatalf("PackageStatus(true): err=%v action=%q", err, stub.action)
		}
		if _, err := c.PackageCheck(ctx, false); err != nil || stub.action != ActionPackageCheck {
			t.Fatalf("PackageCheck(false): err=%v action=%q", err, stub.action)
		}
		if _, err := c.PackageCheck(ctx, true); err != nil || stub.action != ActionPackageSystemCheck {
			t.Fatalf("PackageCheck(true): err=%v action=%q", err, stub.action)
		}
	})

	t.Run("nil client returns ErrUnavailable", func(t *testing.T) {
		var c *Client
		if err := c.Call(ctx, ActionTimezoneGet, struct{}{}, nil); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Call on nil client = %v, want ErrUnavailable", err)
		}
		if _, err := c.PHPPackages(ctx, "8.3"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("PHPPackages on nil client = %v, want ErrUnavailable", err)
		}
		if _, err := c.PackageStatus(ctx, false); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("PackageStatus on nil client = %v, want ErrUnavailable", err)
		}
		if _, err := c.PackageCheck(ctx, true); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("PackageCheck on nil client = %v, want ErrUnavailable", err)
		}
	})
}
