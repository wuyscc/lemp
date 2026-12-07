package server

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMonitorSettingsValidation(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/monitoring/settings", nil)
	d := out["data"].(map[string]any)
	if code != 200 || d["disk_percent"] != 85.0 || d["cert_days"] != 14.0 || d["failures"] != 2.0 || d["interval_seconds"] != 60.0 {
		t.Fatalf("defaults %d %v", code, d)
	}
	for _, bad := range []map[string]any{
		{"enabled": true, "interval_seconds": 5, "failures": 2, "disk_percent": 85, "cert_days": 14, "cooldown_minutes": 60},
		{"enabled": true, "interval_seconds": 60, "failures": 0, "disk_percent": 85, "cert_days": 14, "cooldown_minutes": 60},
		{"enabled": true, "interval_seconds": 60, "failures": 2, "disk_percent": 100, "cert_days": 14, "cooldown_minutes": 60},
	} {
		if code, _ := se.req(t, "PUT", "/api/v1/monitoring/settings", bad); code != 422 {
			t.Errorf("%v: %d", bad, code)
		}
	}
	if code, out = se.req(t, "PUT", "/api/v1/monitoring/settings", map[string]any{
		"enabled": true, "interval_seconds": 60, "failures": 2, "disk_percent": 90, "cert_days": 7, "cooldown_minutes": 30,
	}); code != 200 || out["data"].(map[string]any)["disk_percent"] != 90.0 {
		t.Fatalf("update settings: %d %v", code, out)
	}
}

func TestMonitorStatusHTTPContract(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/monitoring/status", nil)
	d := out["data"].(map[string]any)
	if code != 200 || d["enabled"] != true || d["open_incidents"] == nil || d["recent_incidents"] == nil {
		t.Fatalf("status %d %v", code, out)
	}
}

func TestSiteMonitorFields(t *testing.T) {
	se := newSiteEnv(t)
	body := site("m.example.com")
	body["monitor"], body["monitor_path"] = true, "/status?ok=1"
	code, out := se.req(t, "POST", "/api/v1/sites", body)
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	d := out["data"].(map[string]any)
	if d["monitor"] != true || d["monitor_path"] != "/status?ok=1" {
		t.Fatalf("%v", d)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(jsonNum(d["id"]), ""), ".0")
	body["monitor_path"] = ""
	if code, out = se.req(t, "PUT", "/api/v1/sites/"+id, body); code != 200 || out["data"].(map[string]any)["monitor_path"] != "/" {
		t.Fatalf("%d %v", code, out)
	}
	for _, p := range []string{"status", "//x y", "/a b", "/\n", "/" + strings.Repeat("a", 200)} {
		body["monitor_path"] = p
		if code, _ = se.req(t, "PUT", "/api/v1/sites/"+id, body); code != 422 {
			t.Errorf("%q accepted: %d", p, code)
		}
	}
	body["monitor"], body["monitor_path"] = false, "/"
	_, out = se.req(t, "PUT", "/api/v1/sites/"+id, body)
	if out["data"].(map[string]any)["monitor"] != false {
		t.Errorf("%v", out)
	}
}

func jsonNum(v any) string { b, _ := json.Marshal(v); return string(b) }
