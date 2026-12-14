package server

import (
	"testing"

	"meow/internal/core/packages"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
)

func TestPackageEndpointsUseCatalogAndExactExtensionJobs(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionPHPPackages:
			if got := args.(rpc.PHPVersionArgs).PHP; got != "8.3" {
				t.Fatalf("unexpected PHP version: %s", got)
			}
			return packages.Catalog{Available: []packages.Package{{Name: "php8.3-amqp", Version: "2.1"}}}, true
		case rpc.ActionPHPExtAdd, rpc.ActionPHPExtRemove:
			got := args.(rpc.PHPExtArgs)
			if got.PHP != "8.3" || !got.ExactPackage || len(got.Extensions) != 1 || got.Extensions[0] != "php8.3-amqp" {
				t.Fatalf("unexpected package job: %+v", got)
			}
			return rpc.ToolRunResult{Job: "example"}, true
		case rpc.ActionPackageStatus, rpc.ActionPackageCheck:
			return packages.Status{Updates: []packages.Update{{Name: "nginx", Installed: "1.27.0", Candidate: "1.28.0"}}}, true
		default:
			return nil, false
		}
	}
	for _, tc := range []struct {
		method, path, action string
		body                 any
		code                 int
	}{
		{"GET", "/api/v1/php/8.3/packages", rpc.ActionPHPPackages, nil, 200},
		{"POST", "/api/v1/php/8.3/packages", rpc.ActionPHPExtAdd, map[string]string{"package": "php8.3-amqp"}, 202},
		{"DELETE", "/api/v1/php/8.3/packages/php8.3-amqp", rpc.ActionPHPExtRemove, nil, 202},
		{"GET", "/api/v1/system/packages", rpc.ActionPackageStatus, nil, 200},
		{"POST", "/api/v1/system/packages/check", rpc.ActionPackageCheck, nil, 200},
	} {
		se.h.calls = nil
		code, out := se.req(t, tc.method, tc.path, tc.body)
		if code != tc.code || len(se.h.calls) == 0 || se.h.calls[len(se.h.calls)-1] != tc.action || out["data"] == nil {
			t.Errorf("%s %s: status=%d output=%v calls=%v", tc.method, tc.path, code, out, se.h.calls)
		}
	}
}

func TestSystemPackageEndpointsReportEveryUpgradablePackage(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, _ any) (any, bool) {
		switch action {
		case rpc.ActionPackageSystem, rpc.ActionPackageSystemCheck:
			return packages.Status{Updates: []packages.Update{{Name: "bash", Installed: "5.1", Candidate: "5.2"}}}, true
		}
		return nil, false
	}
	for _, tc := range []struct{ method, path, action string }{
		{"GET", "/api/v1/system/packages/system", rpc.ActionPackageSystem},
		{"POST", "/api/v1/system/packages/system/check", rpc.ActionPackageSystemCheck},
	} {
		code, out := se.req(t, tc.method, tc.path, nil)
		data, _ := out["data"].(map[string]any)
		updates, _ := data["updates"].([]any)
		if code != 200 || len(se.h.calls) != 1 || se.h.calls[0] != tc.action || len(updates) != 1 ||
			updates[0].(map[string]any)["name"] != "bash" || data["stale"] != false {
			t.Errorf("%s %s: status=%d output=%v calls=%v", tc.method, tc.path, code, out, se.h.calls)
		}
	}
}

func TestPackageUpgradeStartsHelperJob(t *testing.T) {
	se := newSiteEnv(t)
	var scopes []string
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionPackageUpgrade {
			scopes = append(scopes, args.(rpc.PackageUpgradeArgs).Scope)
			return rpc.ToolRunResult{Job: "0123456789abcdef"}, true
		}
		return nil, false
	}
	code, out := se.req(t, "POST", "/api/v1/system/packages/upgrade", map[string]string{"scope": "system"})
	data, _ := out["data"].(map[string]any)
	if code != 202 || data["job"] != "0123456789abcdef" || data["tool"] != rpc.ActionPackageUpgrade || len(scopes) != 1 || scopes[0] != "system" {
		t.Fatalf("status=%d output=%v scopes=%v", code, out, scopes)
	}
	if code, _ := se.req(t, "POST", "/api/v1/system/packages/upgrade", map[string]string{"scope": "all"}); code != 422 || len(se.h.calls) != 0 {
		t.Fatalf("unknown scope: status=%d calls=%v", code, se.h.calls)
	}
	se.h.fail = map[string]error{rpc.ActionPackageUpgrade: &rpc.Error{Code: rpc.CodeBusy, Message: "another tool is still running"}}
	if code, out := se.req(t, "POST", "/api/v1/system/packages/upgrade", map[string]string{"scope": "lemp"}); code != 409 {
		t.Fatalf("busy: status=%d output=%v", code, out)
	}
	tok, _ := se.newToken(t, "write", 0)
	if code, out := se.bearerReq(t, tok, "POST", "/api/v1/system/packages/upgrade", `{"scope":"lemp"}`, false); code != 403 {
		t.Fatalf("bearer token: status=%d output=%v", code, out)
	}
}

func TestNilHelperClientReturnsHelperUnavailable(t *testing.T) {
	se := newSiteEnv(t)
	app := New(auth.New(se.db), se.env, se.db, nil)
	tok := loginTok(t, app)

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{"GET", "/api/v1/php/8.3/packages", ""},
		{"POST", "/api/v1/php/8.3/packages", `{"package":"php8.3-amqp"}`},
		{"DELETE", "/api/v1/php/8.3/packages/php8.3-amqp", ""},
		{"GET", "/api/v1/system/packages", ""},
		{"POST", "/api/v1/system/packages/check", ""},
		{"GET", "/api/v1/system/packages/system", ""},
		{"POST", "/api/v1/system/packages/system/check", ""},
		{"POST", "/api/v1/system/packages/upgrade", `{"scope":"lemp"}`},
		{"GET", "/api/v1/system/timezone", ""},
		{"PUT", "/api/v1/system/timezone", `{"zone":"UTC"}`},
		{"GET", "/api/v1/php/legacy", ""},
	} {
		resp, out := do(t, app, tc.method, tc.path, tc.body, tok, true)
		errCode, _, _ := errOf(out)
		if resp.StatusCode != 502 || errCode != "helper_unavailable" {
			t.Errorf("%s %s: status=%d code=%q output=%v", tc.method, tc.path, resp.StatusCode, errCode, out)
		}
	}
}
