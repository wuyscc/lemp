package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func chanBody(typ string, cfg, sec map[string]any) map[string]any {
	return map[string]any{"name": typ + "-chan", "type": typ, "config": cfg, "secrets": sec}
}

func TestChannelsRequireAuthAndSession(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/monitoring/status"}, {"GET", "/api/v1/monitoring/channels"}, {"POST", "/api/v1/monitoring/channels"},
		{"PUT", "/api/v1/monitoring/channels/1"}, {"DELETE", "/api/v1/monitoring/channels/1"}, {"POST", "/api/v1/monitoring/channels/1/test"},
		{"GET", "/api/v1/monitoring/settings"}, {"PUT", "/api/v1/monitoring/settings"}} {
		if res, _ := do(t, se.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	tok, _ := se.newToken(t, "write", 0)
	for _, r := range [][2]string{{"POST", "/api/v1/monitoring/channels"}, {"PUT", "/api/v1/monitoring/channels/1"},
		{"DELETE", "/api/v1/monitoring/channels/1"}, {"POST", "/api/v1/monitoring/channels/1/test"}} {
		code, out := se.bearerReq(t, tok, r[0], r[1], `{}`, false)
		if code != 403 || out["error"].(map[string]any)["code"] != "session_required" {
			t.Errorf("%v: %d %v", r, code, out)
		}
	}
	for _, p := range []string{"/api/v1/monitoring/status", "/api/v1/monitoring/channels", "/api/v1/monitoring/settings"} {
		if code, _ := se.bearerReq(t, tok, "GET", p, "", false); code != 200 {
			t.Errorf("token GET %s: %d", p, code)
		}
	}
}

func TestChannelHTTPContract(t *testing.T) {
	se := newSiteEnv(t)
	se.ntf.SetHTTPTransport(rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	}))

	// Bind / domain validation -> 422 with fields
	code, out := se.req(t, "POST", "/api/v1/monitoring/channels", chanBody("webhook", nil, map[string]any{"url": "http://hooks.example.com/x"}))
	_, _, fields := errOf(out)
	if code != 422 || fields["secrets.url"] == "" {
		t.Fatalf("validation: %d %v", code, out)
	}

	// Create -> 201
	code, out = se.req(t, "POST", "/api/v1/monitoring/channels", chanBody("webhook", nil, map[string]any{"url": "https://hooks.example.com/hook"}))
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprint(int(out["data"].(map[string]any)["id"].(float64)))

	// List -> 200
	if code, out = se.req(t, "GET", "/api/v1/monitoring/channels", nil); code != 200 || len(out["data"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, out)
	}

	// Update -> 200 / 404
	if code, _ = se.req(t, "PUT", "/api/v1/monitoring/channels/"+id, chanBody("webhook", nil, map[string]any{})); code != 200 {
		t.Fatalf("update: %d", code)
	}
	if code, _ = se.req(t, "PUT", "/api/v1/monitoring/channels/999", chanBody("webhook", nil, map[string]any{"url": "https://hooks.example.com/x"})); code != 404 {
		t.Fatalf("update missing: %d", code)
	}

	// Test -> 200 / 404
	if code, out = se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil); code != 200 || out["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test: %d %v", code, out)
	}
	if code, _ = se.req(t, "POST", "/api/v1/monitoring/channels/999/test", nil); code != 404 {
		t.Fatalf("test missing: %d", code)
	}

	// Delete -> 200 / 404
	if code, _ = se.req(t, "DELETE", "/api/v1/monitoring/channels/"+id, nil); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ = se.req(t, "DELETE", "/api/v1/monitoring/channels/"+id, nil); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}
