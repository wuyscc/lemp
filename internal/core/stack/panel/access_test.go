package panel

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestPlanAccess(t *testing.T) {
	for _, tc := range []struct {
		name       string
		existing   string
		publicHTTP bool
		retainTLS  bool
		issue      bool
	}{
		{name: "fresh HTTPS", issue: true},
		{name: "retry pending HTTPS", existing: "server { listen 80; }\n", issue: true},
		{name: "retained HTTPS", existing: "server {\n    listen 443 ssl;\n}\n", retainTLS: true},
		{name: "explicit HTTP replaces HTTPS", existing: "server {\n    listen 443 ssl;\n}\n", publicHTTP: true},
		{name: "fresh public HTTP", publicHTTP: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, false, nil)
			opts := InstallOptions{Domain: "panel.example.com", HTTP: tc.publicHTTP}
			if tc.existing != "" {
				if err := e.mgr.Vhosts.Write(opts.Domain, "panel", "", "", tc.existing); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := e.mgr.PlanAccess(opts)
			if err != nil {
				t.Fatal(err)
			}
			if plan.RetainsHTTPS() != tc.retainTLS || plan.NeedsCertificate() != tc.issue {
				t.Fatalf("unexpected access plan: %+v", plan)
			}
			if len(e.runner.Calls()) > 0 {
				t.Fatal("review performed a host command")
			}
		})
	}
}

func TestCanceledPanelAccessDoesNotReportPendingHTTPS(t *testing.T) {
	e := newTestEnv(t, false, nil)
	plan, err := e.mgr.PlanAccess(InstallOptions{Domain: "panel.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := e.mgr.installAccess(ctx, plan, "operator@example.com")
	if !errors.Is(err, context.Canceled) || result.State != AccessUnchanged {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}

func TestInstallPreparedRejectsChangedAccessBeforeHostCommands(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeEnvJSON(t, e.mgr.State)
	opts := InstallOptions{Domain: "panel.example.com"}
	if err := e.mgr.Vhosts.Write(opts.Domain, "panel", "", "", "server {\n    listen 443 ssl;\n}\n"); err != nil {
		t.Fatal(err)
	}
	plan, err := e.mgr.PlanAccess(opts)
	if err != nil || !plan.RetainsHTTPS() {
		t.Fatalf("plan = %+v, err = %v", plan, err)
	}
	if err := os.Remove(e.mgr.Layout.Vhost(opts.Domain)); err != nil {
		t.Fatal(err)
	}
	_, err = e.mgr.InstallPrepared(context.Background(), opts, plan)
	if err == nil || !strings.Contains(err.Error(), "panel access changed after review") {
		t.Fatalf("unexpected result: %v", err)
	}
	if len(e.runner.Calls()) != 0 {
		t.Fatal("stale access plan performed host commands")
	}
}
