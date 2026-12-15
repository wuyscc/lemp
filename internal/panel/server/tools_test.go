package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/helper/rpc"
)

func TestToolsRequireSession(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/tools"}, {"POST", "/api/v1/tools/status/run"}, {"GET", "/api/v1/tools/jobs"}, {"GET", "/api/v1/tools/jobs/0123456789abcdef"}} {
		if res, _ := do(t, se.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	tok, _ := se.newToken(t, "write", 0)
	for _, r := range [][2]string{{"GET", "/api/v1/tools"}, {"POST", "/api/v1/tools/status/run"}, {"GET", "/api/v1/tools/jobs"}, {"GET", "/api/v1/tools/jobs/0123456789abcdef"}} {
		code, out := se.bearerReq(t, tok, r[0], r[1], `{}`, false)
		if code != 403 || out["error"].(map[string]any)["code"] != "session_required" {
			t.Errorf("%v: %d %v", r, code, out)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatal(se.h.calls)
	}
}

func TestToolsCatalog(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/tools", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	seen := map[string]map[string]any{}
	for _, r := range rowsOf(out) {
		seen[r["id"].(string)] = r
	}
	for _, id := range rpc.ToolIDs() {
		if seen[id] == nil {
			t.Errorf("tool %s missing from the catalog", id)
		}
	}
	if len(seen) != len(rpc.ToolIDs()) {
		t.Errorf("catalog has %d tools, helper %d", len(seen), len(rpc.ToolIDs()))
	}
	wp := seen[rpc.ToolWPInstall]
	if wp["site"] != "new" || seen[rpc.ToolPMAInstall]["site"] != "new" || seen[rpc.ToolStatus]["site"] != "" {
		t.Fatalf("site kinds: %v", wp)
	}
	if _, ok := seen["pma_attach"]; ok {
		t.Fatal("pma_attach should not be in the tool catalog")
	}
	var php map[string]any
	for _, a := range wp["args"].([]any) {
		if a.(map[string]any)["name"] == "php" {
			php = a.(map[string]any)
		}
	}
	if opts := fmt.Sprint(php["options"]); opts != "[8.3 8.2]" {
		t.Fatalf("php options %s", opts)
	}
	if seen[rpc.ToolPMARemove]["confirm"] != true {
		t.Fatal("remove needs confirmation")
	}
	for _, c := range se.h.calls {
		if c != rpc.ActionPHPList {
			t.Fatalf("catalog must not run mutating helper actions: %v", se.h.calls)
		}
	}
}

func TestToolsRunProxy(t *testing.T) {
	se := newSiteEnv(t)
	var got rpc.ToolRunArgs
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionToolsRun {
			got = args.(rpc.ToolRunArgs)
			return rpc.ToolRunResult{Job: rpc.AppJobID(got.CreationKey)}, true
		}
		return nil, false
	}
	pw := "Sup3r-secret-pw"
	code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", map[string]any{"domain": "wp.example.com", "php": "8.3",
		"admin": map[string]any{"user": "admin", "email": "a@example.com", "password": pw, "title": "Blog"}})
	if code != 202 || out["data"].(map[string]any)["job"] != rpc.AppJobID(got.CreationKey) || got.CreationKey == "" {
		t.Fatalf("%d %v", code, out)
	}
	if got.Tool != rpc.ToolWPInstall || got.Domain != "wp.example.com" || got.PHP != "8.3" || got.Admin == nil || got.Admin.Password != pw {
		t.Fatalf("args %+v", got)
	}
	// audit: who and which tool, never the body
	rows := se.audit(t, "")
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), pw) || strings.Contains(string(b), "wp.example.com") {
		t.Fatalf("audit leaks the request: %s", b)
	}
	var found bool
	for _, r := range rows {
		if r["action"] == "tools.run" && r["detail"] == "tool wp_install" && r["status"] == 202.0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("no audit entry: %s", b)
	}
	// php_set keeps its map
	se.req(t, "POST", "/api/v1/tools/php_set/run", map[string]any{"settings": map[string]string{"memory_limit": "256M"}})
	if got.Tool != rpc.ToolPHPSet || got.Settings["memory_limit"] != "256M" {
		t.Fatalf("%+v", got)
	}
}

func TestToolsRunErrors(t *testing.T) {
	se := newSiteEnv(t)
	if code, _ := se.req(t, "POST", "/api/v1/tools/rm/run", map[string]any{}); code != 404 {
		t.Errorf("unknown tool %d", code)
	}
	for _, tc := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{"domain": "Bad.com"}, "domain"},
		{map[string]any{"domain": "a b"}, "domain"},
		{map[string]any{"admin": map[string]any{"user": ""}}, "admin.user"},
		{map[string]any{"php": strings.Repeat("9", 9)}, "php"},
	} {
		code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", tc.body)
		_, _, fields := errOf(out)
		if code != 422 || fields[tc.field] == "" {
			t.Errorf("%v: %d fields=%v %v", tc.body, code, fields, out)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatalf("helper called: %v", se.h.calls)
	}
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&rpc.Error{Code: rpc.CodeBusy, Message: "another tool is still running"}, 409, "busy"},
		{&rpc.Error{Code: rpc.CodeConflict, Message: "a vhost for this domain already exists"}, 409, "site_exists"},
		{&rpc.Error{Code: rpc.CodeNoSite, Message: "domain has no managed vhost"}, 422, "no_site"},
		{&rpc.Error{Code: rpc.CodeInvalidArgs, Field: "php", Message: "version not installed"}, 422, "validation_failed"},
		{&net.OpError{Op: "dial", Net: "unix", Err: errors.New("no such file")}, 502, "helper_unavailable"},
	}
	for _, c := range cases {
		se.h.fail = map[string]error{rpc.ActionToolsRun: c.err}
		code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", map[string]any{"domain": "wp.example.com"})
		if code != c.status || out["error"].(map[string]any)["code"] != c.code {
			t.Errorf("%v: %d %v", c.err, code, out)
		}
	}
	// the field from the helper reaches the form
	se.h.fail = map[string]error{rpc.ActionToolsRun: &rpc.Error{Code: rpc.CodeInvalidArgs, Field: "settings.memory_limit", Message: "not an allowed setting or value"}}
	_, out := se.req(t, "POST", "/api/v1/tools/php_set/run", map[string]any{"settings": map[string]string{"memory_limit": "x"}})
	if _, _, f := errOf(out); f["settings.memory_limit"] == "" {
		t.Fatalf("%v", out)
	}
}

func TestToolsJobsAndStatus(t *testing.T) {
	se := newSiteEnv(t)
	now := time.Now().UTC()
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionToolsList:
			return rpc.ToolListResult{Jobs: []rpc.ToolJob{{ID: "0123456789abcdef", Tool: "status", State: "ok", StartedAt: now}}}, true
		case rpc.ActionToolsStatus:
			a := args.(rpc.ToolStatusArgs)
			return rpc.ToolStatusResult{ToolJob: rpc.ToolJob{ID: a.Job, Tool: "pma_install", State: "ok", StartedAt: now},
				Output: "hi\n", Offset: a.Offset, NextOffset: a.Offset + 3, Secrets: []rpc.ToolSecret{{Label: "phpMyAdmin login password", Value: "PMAPASS99"}}}, true
		}
		return nil, false
	}
	code, out := se.req(t, "GET", "/api/v1/tools/jobs", nil)
	if rows := rowsOf(out); code != 200 || len(rows) != 1 || rows[0]["tool"] != "status" {
		t.Fatalf("%d %v", code, out)
	}
	code, out = se.req(t, "GET", "/api/v1/tools/jobs/0123456789abcdef?offset=7", nil)
	d, _ := out["data"].(map[string]any)
	if code != 200 || d["offset"] != 7.0 || d["next_offset"] != 10.0 || d["output"] != "hi\n" || len(d["secrets"].([]any)) != 1 {
		t.Fatalf("%d %v", code, out)
	}
	for _, u := range []string{"/api/v1/tools/jobs/nope", "/api/v1/tools/jobs/0123456789ABCDEF"} {
		if code, _ := se.req(t, "GET", u, nil); code != 404 {
			t.Errorf("%s: %d", u, code)
		}
	}
	for _, o := range []string{"-1", "x", "1.5"} {
		if code, _ := se.req(t, "GET", "/api/v1/tools/jobs/0123456789abcdef?offset="+o, nil); code != 422 {
			t.Errorf("offset %s: %d", o, code)
		}
	}
	se.h.on = nil
	se.h.fail = map[string]error{rpc.ActionToolsStatus: &rpc.Error{Code: rpc.CodeNotFound, Message: "no such job"}}
	if code, _ := se.req(t, "GET", "/api/v1/tools/jobs/0123456789abcdef", nil); code != 404 {
		t.Errorf("gone job: %d", code)
	}
}
