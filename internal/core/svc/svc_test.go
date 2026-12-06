package svc

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func setup() (Manager, *sys.Fake, *bytes.Buffer) {
	f := sys.NewFake()
	out := &bytes.Buffer{}
	u := ui.New(ui.Options{Out: out, Err: &bytes.Buffer{}, DebugDir: "/nonexistent-meow-test", Runner: f})
	return Manager{UI: u, Runner: f}, f, out
}

func TestActions(t *testing.T) {
	m, f, out := setup()
	ctx := context.Background()
	for _, err := range []error{m.Enable(ctx, "nginx"), m.Restart(ctx, "nginx"), m.Reload(ctx, "php-fpm")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"systemctl enable --now nginx", "systemctl restart nginx", "systemctl reload php-fpm"}
	if !reflect.DeepEqual(f.Lines(), want) {
		t.Fatalf("%v", f.Lines())
	}
	for _, d := range []string{"Enabling and starting nginx", "Restarting nginx", "Reloading php-fpm"} {
		if !strings.Contains(out.String(), d) {
			t.Errorf("missing %q in %q", d, out.String())
		}
	}
}

func TestActiveEnabled(t *testing.T) {
	m, f, _ := setup()
	f.On("systemctl is-active --quiet a", sys.Result{ExitCode: 3}, &sys.ExitError{Cmd: sys.Cmd{Name: "systemctl"}, Code: 3})
	f.On("systemctl is-enabled --quiet a", sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "systemctl"}, Code: 1})
	ctx := context.Background()
	if m.Active(ctx, "a") || m.Enabled(ctx, "a") {
		t.Fatal("want false")
	}
	if !m.Active(ctx, "b") || !m.Enabled(ctx, "b") {
		t.Fatal("want true")
	}
	if l := f.Lines(); l[2] != "systemctl is-active --quiet b" || l[3] != "systemctl is-enabled --quiet b" {
		t.Fatalf("%v", l)
	}
}

func TestEnableFailure(t *testing.T) {
	m, f, _ := setup()
	f.On("systemctl restart x", sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "systemctl"}, Code: 1})
	if err := m.Restart(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "Failed: Restarting x") {
		t.Fatalf("%v", err)
	}
}
