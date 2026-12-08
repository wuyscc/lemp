package server

import (
	"errors"
	"testing"

	"meow/internal/panel/helper/rpc"
)

func TestPHPLegacyEndpoints(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionPHPLegacy:
			return rpc.PHPLegacyResult{Versions: []rpc.PHPLegacyVersion{{Version: "5.6", EOL: "2018-12-31"}}}, true
		case rpc.ActionPHPInstall:
			v, ok := args.(rpc.PHPInstallArgs)
			if !ok || v.PHP != "5.6" || !v.AllowEOL {
				t.Errorf("helper received %+v, want explicit legacy consent", args)
			}
			return rpc.ToolRunResult{Job: "legacy-job"}, true
		}
		return nil, false
	}

	code, out := se.req(t, "GET", "/api/v1/php/legacy", nil)
	if code != 200 {
		t.Fatalf("legacy catalog: %d %v", code, out)
	}
	versions := out["data"].(map[string]any)["versions"].([]any)
	if len(versions) != 1 || versions[0].(map[string]any)["version"] != "5.6" ||
		versions[0].(map[string]any)["eol"] != "2018-12-31" {
		t.Fatalf("unexpected catalog: %v", versions)
	}
	code, out = se.req(t, "POST", "/api/v1/php/install", map[string]any{"version": "5.6", "allow_eol": true})
	if code != 202 || out["data"].(map[string]any)["job"] != "legacy-job" {
		t.Fatalf("legacy install: %d %v", code, out)
	}

	se.h.fail[rpc.ActionPHPLegacy] = errors.New("network error")
	code, out = se.req(t, "GET", "/api/v1/php/legacy", nil)
	if errCode, _, _ := errOf(out); code != 502 || errCode != "php_legacy_unverified" {
		t.Fatalf("legacy catalog failure: %d %v", code, out)
	}
}
