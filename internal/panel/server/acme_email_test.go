package server

import (
	"testing"

	"meow/internal/panel/auth"
)

func TestACMEEmailRoutes(t *testing.T) {
	se := newSiteEnv(t)

	code, out := se.req(t, "GET", "/api/v1/system/acme-email", nil)
	if code != 200 || out["data"].(map[string]any)["email"] != "" {
		t.Fatalf("GET unset = %d %v", code, out)
	}

	code, out = se.req(t, "PUT", "/api/v1/system/acme-email", map[string]any{"email": "not-an-email"})
	if _, _, fields := errOf(out); code != 422 || fields["email"] == "" {
		t.Fatalf("PUT invalid = %d %v", code, out)
	}

	code, out = se.req(t, "PUT", "/api/v1/system/acme-email", map[string]any{"email": "ops@example.com"})
	if code != 200 || out["data"].(map[string]any)["email"] != "ops@example.com" {
		t.Fatalf("PUT set = %d %v", code, out)
	}

	code, out = se.req(t, "GET", "/api/v1/system/acme-email", nil)
	if code != 200 || out["data"].(map[string]any)["email"] != "ops@example.com" {
		t.Fatalf("GET saved = %d %v", code, out)
	}

	code, out = se.req(t, "PUT", "/api/v1/system/acme-email", map[string]any{"email": ""})
	if code != 200 || out["data"].(map[string]any)["email"] != "" {
		t.Fatalf("PUT clear = %d %v", code, out)
	}

	// Non-admin cannot update ACME email.
	app := roleApp(t)
	opCookie := roleLogin(t, app, string(auth.RoleOperator))
	res, _ := do(t, app, "PUT", "/api/v1/system/acme-email", `{"email":"op@example.com"}`, opCookie, false)
	if res.StatusCode != 403 {
		t.Fatalf("operator PUT status = %d, want 403", res.StatusCode)
	}
}
