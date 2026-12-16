package server

import (
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostsecurity"
	"meow/internal/panel/helper/rpc"
)

func TestHostSecurityRequiresAdministratorForChangesAndScanReports(t *testing.T) {
	app := roleApp(t)
	operator := roleLogin(t, app, "operator")
	for _, request := range []struct{ method, path, body string }{
		{"PUT", "/security/ssh", `{"port":2222}`},
		{"PUT", "/security/nftables", `{"ports":[8443]}`},
		{"PUT", "/security/probes", `{"mode":"direct"}`},
		{"GET", "/security/probes/findings", ""},
		{"PUT", "/security/probes/monitor", `{"mode":"report"}`},
		{"POST", "/security/probes/action", `{"action":"block"}`},
		{"POST", "/security/change/finish", `{}`},
		{"GET", "/security/clamav", ""},
		{"PUT", "/security/clamav", `{}`},
		{"POST", "/security/clamav/install", ""},
		{"POST", "/security/clamav/update", ""},
		{"POST", "/security/clamav/scan", `{}`},
		{"GET", "/security/clamav/jobs/0123456789abcdef", ""},
		{"GET", "/security/clamav/reports/" + strings.Repeat("a", 64), ""},
	} {
		res, _ := do(t, app, request.method, "/api/v1"+request.path, request.body, operator, true)
		if res.StatusCode != 403 {
			t.Errorf("%s %s status %d; want 403", request.method, request.path, res.StatusCode)
		}
	}
}

func TestClamAVConsoleStartAndPoll(t *testing.T) {
	se := newSiteEnv(t)
	const id = "0123456789abcdef"
	for _, kind := range []string{"install", "update", "scan"} {
		se.h.on = func(action string, args any) (any, bool) {
			switch action {
			case rpc.ActionClamAVInstall, rpc.ActionClamAVUpdate, rpc.ActionClamAVScan:
				if action != "security.clamav."+kind {
					t.Fatalf("unexpected start action %s", action)
				}
				return rpc.ToolRunResult{Job: id}, true
			case rpc.ActionClamAVJob:
				a := args.(rpc.ToolStatusArgs)
				if a.Job != id || a.Offset != 5 {
					t.Fatalf("unexpected status request: %+v", a)
				}
				job := rpc.ClamAVJobResult{ToolStatusResult: rpc.ToolStatusResult{
					ToolJob: rpc.ToolJob{ID: id, Tool: "security.clamav." + kind, State: "running", StartedAt: time.Now().UTC()},
					Output:  "ClamAV\n", Offset: 5, NextOffset: 12,
				}}
				if kind == "scan" {
					job.Reports = []hostsecurity.ClamAVReportSummary{{ID: strings.Repeat("a", 64), Job: id, Domain: "example.org", Status: "detected", FindingCount: 1}}
				}
				return job, true
			default:
				return nil, false
			}
		}
		var payload any
		if kind == "scan" {
			payload = map[string]string{"domain": "example.org"}
		}
		code, out := se.req(t, "POST", "/api/v1/security/clamav/"+kind, payload)
		if data, _ := out["data"].(map[string]any); code != 200 || data["job"] != id {
			t.Fatalf("start %s returned %d %v", kind, code, out)
		}
		code, out = se.req(t, "GET", "/api/v1/security/clamav/jobs/"+id+"?offset=5", nil)
		if data, _ := out["data"].(map[string]any); code != 200 || data["next_offset"] != 12.0 || data["output"] != "ClamAV\n" {
			t.Fatalf("poll %s returned %d %v", kind, code, out)
		}
		if kind == "scan" {
			data := out["data"].(map[string]any)
			reports, _ := data["reports"].([]any)
			if len(reports) != 1 || reports[0].(map[string]any)["job"] != id {
				t.Fatalf("scan report missing: %v", out)
			}
		}
	}
}

func TestClamAVReportFindingsRead(t *testing.T) {
	se := newSiteEnv(t)
	id := strings.Repeat("a", 64)
	se.h.on = func(action string, args any) (any, bool) {
		if action != rpc.ActionClamAVReport {
			return nil, false
		}
		if args != (hostsecurity.ClamAVReportArgs{ID: id, Offset: 20}) {
			t.Fatalf("unexpected findings request: %+v", args)
		}
		next := 21
		return hostsecurity.ClamAVFindingPage{Findings: []string{"sample.txt: Example.Test FOUND"}, NextOffset: &next}, true
	}
	const base = "/api/v1/security/clamav/reports/"
	code, out := se.req(t, "GET", base+id+"?offset=20", nil)
	data, _ := out["data"].(map[string]any)
	findings, _ := data["findings"].([]any)
	if code != 200 || data["next_offset"] != 21.0 || len(findings) != 1 || findings[0] != "sample.txt: Example.Test FOUND" {
		t.Fatalf("findings returned %d %v", code, out)
	}
	for _, test := range []struct {
		path string
		want int
	}{
		{base + "invalid", 404},
		{base + id + "?offset=-1", 422},
		{base + id + "?offset=nan", 422},
	} {
		if code, out := se.req(t, "GET", test.path, nil); code != test.want || len(se.h.calls) != 0 {
			t.Errorf("GET %s returned %d %v, helper actions %v", test.path, code, out, se.h.calls)
		}
	}
	se.h.fail = map[string]error{rpc.ActionClamAVReport: &rpc.Error{Code: rpc.CodeNotFound}}
	if code, out := se.req(t, "GET", base+id, nil); code != 404 {
		t.Fatalf("expired report returned %d %v", code, out)
	}
}

func TestHostSecurityRejectsIncompleteStagingRequests(t *testing.T) {
	app := roleApp(t)
	admin := roleLogin(t, app, "admin")
	for _, request := range []struct{ method, path, body string }{
		{"PUT", "/security/ssh", `{"port":2222,"interactive":false,"root_login":"no","max_tries":3,"grace":30}`},
		{"PUT", "/security/nftables", `{"ports":[65536]}`},
		{"POST", "/security/change/finish", `{"id":"0123456789abcdef01234567"}`},
	} {
		res, _ := do(t, app, request.method, "/api/v1"+request.path, request.body, admin, true)
		if res.StatusCode != 422 {
			t.Errorf("%s %s status %d; want 422", request.method, request.path, res.StatusCode)
		}
	}
}

func TestSetProbesPreservesHelperValidationErrors(t *testing.T) {
	se := newSiteEnv(t)
	se.h.fail = map[string]error{
		rpc.ActionSecurityProbesSet: &rpc.Error{
			Code:    rpc.CodeInvalidArgs,
			Field:   "extended_signatures",
			Message: hostsecurity.ErrExtendedProbeFilterMissing.Error(),
		},
	}
	code, out := se.req(t, "PUT", "/api/v1/security/probes", map[string]any{
		"mode":                "direct",
		"extended_signatures": true,
	})
	errCode, msg, fields := errOf(out)
	if code != 422 || errCode != rpc.CodeInvalidArgs || msg != hostsecurity.ErrExtendedProbeFilterMissing.Error() {
		t.Fatalf("PUT /security/probes returned %d %v", code, out)
	}
	if fields["extended_signatures"] != hostsecurity.ErrExtendedProbeFilterMissing.Error() {
		t.Fatalf("unexpected error fields: %v", out)
	}
}
