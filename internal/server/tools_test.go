package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"meow/internal/helper"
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
	for _, id := range helper.ToolIDs() {
		if seen[id] == nil {
			t.Errorf("tool %s missing from the catalog", id)
		}
	}
	if len(seen) != len(helper.ToolIDs()) {
		t.Errorf("catalog has %d tools, helper %d", len(seen), len(helper.ToolIDs()))
	}
	wp := seen[helper.ToolWPInstall]
	if wp["site"] != "new" || seen[helper.ToolPMAAttach]["site"] != "existing" || seen[helper.ToolStatus]["site"] != "" {
		t.Fatalf("site kinds: %v", wp)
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
	if seen[helper.ToolPMARemove]["confirm"] != true {
		t.Fatal("remove needs confirmation")
	}
	if len(se.h.calls) != 0 {
		t.Fatalf("catalog must not call the helper: %v", se.h.calls)
	}
}

func TestToolsRunProxy(t *testing.T) {
	se := newSiteEnv(t)
	var got helper.ToolRunArgs
	se.h.on = func(action string, args any) (any, bool) {
		if action == helper.ActionToolsRun {
			got = args.(helper.ToolRunArgs)
			return helper.ToolRunResult{Job: "0123456789abcdef"}, true
		}
		return nil, false
	}
	pw := "Sup3r-secret-pw"
	code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", map[string]any{"domain": "wp.example.com", "php": "8.3", "pma": true,
		"admin": map[string]any{"user": "admin", "email": "a@example.com", "password": pw, "title": "Blog"}})
	if code != 202 || out["data"].(map[string]any)["job"] != "0123456789abcdef" {
		t.Fatalf("%d %v", code, out)
	}
	if got.Tool != helper.ToolWPInstall || got.Domain != "wp.example.com" || got.PHP != "8.3" || !got.PMA || got.Admin == nil || got.Admin.Password != pw {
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
	if got.Tool != helper.ToolPHPSet || got.Settings["memory_limit"] != "256M" {
		t.Fatalf("%+v", got)
	}
}

func TestToolsRunErrors(t *testing.T) {
	se := newSiteEnv(t)
	if code, _ := se.req(t, "POST", "/api/v1/tools/rm/run", map[string]any{}); code != 404 {
		t.Errorf("unknown tool %d", code)
	}
	for _, b := range []map[string]any{{"domain": "Bad.com"}, {"domain": "a b"}, {"admin": map[string]any{"user": ""}}, {"php": strings.Repeat("9", 9)}} {
		if code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", b); code != 422 {
			t.Errorf("%v: %d %v", b, code, out)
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
		{&helper.Error{Code: helper.CodeBusy, Message: "another tool is still running"}, 409, "busy"},
		{&helper.Error{Code: helper.CodeConflict, Message: "a vhost for this domain already exists"}, 409, "site_exists"},
		{&helper.Error{Code: helper.CodeInvalidArgs, Message: "domain has no managed vhost"}, 422, "no_site"},
		{&helper.Error{Code: helper.CodeInvalidArgs, Message: "tools not configured"}, 503, "tools_unavailable"},
		{&helper.Error{Code: helper.CodeInvalidArgs, Message: "php: version not installed"}, 422, "validation_failed"},
		{errors.New("dial unix: no such file"), 502, "helper_unavailable"},
	}
	for _, c := range cases {
		se.h.fail = map[string]error{helper.ActionToolsRun: c.err}
		code, out := se.req(t, "POST", "/api/v1/tools/wp_install/run", map[string]any{"domain": "wp.example.com"})
		if code != c.status || out["error"].(map[string]any)["code"] != c.code {
			t.Errorf("%v: %d %v", c.err, code, out)
		}
	}
	// the field from the helper reaches the form
	se.h.fail = map[string]error{helper.ActionToolsRun: &helper.Error{Code: helper.CodeInvalidArgs, Message: "settings.memory_limit: not an allowed setting or value"}}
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
		case helper.ActionToolsList:
			return helper.ToolListResult{Jobs: []helper.ToolJob{{ID: "0123456789abcdef", Tool: "status", State: "ok", StartedAt: now}}}, true
		case helper.ActionToolsStatus:
			a := args.(helper.ToolStatusArgs)
			return helper.ToolStatusResult{ToolJob: helper.ToolJob{ID: a.Job, Tool: "pma_install", State: "ok", StartedAt: now},
				Output: "hi\n", Offset: a.Offset, NextOffset: a.Offset + 3, Secrets: []helper.ToolSecret{{Label: "phpMyAdmin login password", Value: "PMAPASS99"}}}, true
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
	se.h.fail = map[string]error{helper.ActionToolsStatus: &helper.Error{Code: helper.CodeNotFound, Message: "no such job"}}
	if code, _ := se.req(t, "GET", "/api/v1/tools/jobs/0123456789abcdef", nil); code != 404 {
		t.Errorf("gone job: %d", code)
	}
}
