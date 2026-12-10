package server

import (
	"testing"

	"meow/internal/core/packages"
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
