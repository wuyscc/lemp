package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"meow/internal/panel/backups"
	"meow/internal/panel/helper/rpc"
)

func TestSystemRulesEndpoint(t *testing.T) {
	se := newSiteEnv(t)

	// Unauthenticated request is rejected.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/rules", nil)
	resp, err := se.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /system/rules = %d, want 401", resp.StatusCode)
	}

	// Authenticated request returns helper + server rules.
	code, out := se.req(t, http.MethodGet, "/api/v1/system/rules", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /system/rules = %d: %v", code, out)
	}
	raw, err := json.Marshal(out["data"])
	if err != nil {
		t.Fatalf("marshal data: %v", err)
	}
	var data systemRulesResponse
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	hr := rpc.GetRules()
	if data.Site.MaxDomainLen != hr.Site.MaxDomainLen || data.Site.DomainPattern != hr.Site.DomainPattern {
		t.Errorf("site rules mismatch: got %+v, want %+v", data.Site.SiteRules, hr.Site)
	}
	if data.Site.MonitorPathPattern != monitorPathPattern {
		t.Errorf("monitor_path_pattern = %q, want %q", data.Site.MonitorPathPattern, monitorPathPattern)
	}
	if data.Site.AuthPassword != authPasswordBounds {
		t.Errorf("auth_password = %+v, want %+v", data.Site.AuthPassword, authPasswordBounds)
	}
	if data.Backup.KeepLast != backups.KeepLastBounds || data.Backup.KeepDays != backups.KeepDaysBounds || data.Backup.MaxDatabases != backups.MaxDatabases {
		t.Errorf("backup panel rules mismatch: got keep_last=%+v keep_days=%+v max_databases=%d",
			data.Backup.KeepLast, data.Backup.KeepDays, data.Backup.MaxDatabases)
	}
	if data.Cron.MaxEntries != hr.Cron.MaxEntries {
		t.Errorf("cron.max_entries = %d, want %d", data.Cron.MaxEntries, hr.Cron.MaxEntries)
	}
	for _, k := range []string{"interrupted", "no_key", "helper_unavailable", rpc.CodeNoSpace, rpc.CodeAuthFailed} {
		if data.Backup.ErrorLabels[k] == "" {
			t.Errorf("backup.error_labels missing %q", k)
		}
	}
}
