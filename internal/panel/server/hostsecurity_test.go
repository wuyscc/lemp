package server

import "testing"

func TestHostSecurityRequiresAdministratorForChangesAndScanReports(t *testing.T) {
	app := roleApp(t)
	operator := roleLogin(t, app, "operator")
	for _, request := range []struct{ method, path, body string }{
		{"PUT", "/security/ssh", `{"port":2222}`},
		{"PUT", "/security/nftables", `{"ports":[8443]}`},
		{"PUT", "/security/probes", `{"mode":"direct"}`},
		{"POST", "/security/change/finish", `{}`},
		{"GET", "/security/clamav", ""},
		{"PUT", "/security/clamav", `{}`},
		{"POST", "/security/clamav/install", ""},
		{"POST", "/security/clamav/update", ""},
		{"POST", "/security/clamav/scan", `{}`},
	} {
		res, _ := do(t, app, request.method, "/api/v1"+request.path, request.body, operator, true)
		if res.StatusCode != 403 {
			t.Errorf("%s %s status %d; want 403", request.method, request.path, res.StatusCode)
		}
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
