package server

import (
	"strings"
	"testing"
)

// TestRouteAccessTable pins every route whose access class is not the
// default. The classes are written out so that dropping a guard from a
// route, or giving one to a route that had none, fails here. Every
// registered /api/v1 route missing from the table must be authed (a session
// or any API token, writers only for a change, closed while the password
// must be changed), and every row must be a registered route.
func TestRouteAccessTable(t *testing.T) {
	want := map[string]access{
		// Public: no session.
		"GET /api/v1/health":                     public,
		"POST /api/v1/auth/login":                loginStep,
		"POST /api/v1/auth/login/2fa":            loginStep,
		"POST /api/v1/auth/login/passkey/begin":  loginStep,
		"POST /api/v1/auth/login/passkey/finish": loginStep,

		// Open while the password must be changed.
		"GET /api/v1/auth/me":               duringPasswordChange,
		"GET /api/v1/system/version":        duringPasswordChange,
		"GET /api/v1/system/rules":          duringPasswordChange,
		"POST /api/v1/system/version/check": session | duringPasswordChange,
		"POST /api/v1/auth/logout":          session | viewerWrite | duringPasswordChange,
		"POST /api/v1/auth/password":        session | viewerWrite | duringPasswordChange,

		// Session-only: API tokens are refused.
		"POST /api/v1/auth/username":                 session,
		"GET /api/v1/auth/2fa":                       session,
		"POST /api/v1/auth/2fa/setup":                session,
		"POST /api/v1/auth/2fa/enable":               session,
		"POST /api/v1/auth/2fa/disable":              session,
		"POST /api/v1/auth/2fa/recovery/regenerate":  session,
		"GET /api/v1/auth/passkeys":                  session,
		"POST /api/v1/auth/passkeys/register/begin":  session,
		"POST /api/v1/auth/passkeys/register/finish": session,
		"DELETE /api/v1/auth/passkeys/:id":           session,
		"POST /api/v1/security/fail2ban/ban":         session,
		"POST /api/v1/security/fail2ban/unban":       session,
		"GET /api/v1/security/tokens":                session,
		"POST /api/v1/security/tokens":               session,
		"DELETE /api/v1/security/tokens/:id":         session,
		"GET /api/v1/security/sessions":              session,
		"DELETE /api/v1/security/sessions/:id":       session,
		"POST /api/v1/php/install":                   session,
		"DELETE /api/v1/php/:version":                session,
		"POST /api/v1/php/:version/default":          session,
		"POST /api/v1/system/packages/upgrade":       session,
		"GET /api/v1/tools":                          session,
		"POST /api/v1/tools/:tool/run":               session,
		"GET /api/v1/tools/jobs":                     session,
		"GET /api/v1/tools/jobs/:id":                 session,
		"GET /api/v1/tools/jobs/:id/https":           session,
		"GET /api/v1/tools/jobs/:id/site":            session,
		"POST /api/v1/monitoring/channels":           session,
		"PUT /api/v1/monitoring/channels/:id":        session,
		"DELETE /api/v1/monitoring/channels/:id":     session,
		"POST /api/v1/monitoring/channels/:id/test":  session,

		// Admins only, in a session.
		"GET /api/v1/security/bans":               session | admin,
		"PUT /api/v1/security/ssh":                session | admin,
		"PUT /api/v1/security/nftables":           session | admin,
		"POST /api/v1/security/change/finish":     session | admin,
		"GET /api/v1/security/probes/findings":    session | admin,
		"PUT /api/v1/security/probes/monitor":     session | admin,
		"POST /api/v1/security/probes/action":     session | admin,
		"PUT /api/v1/security/probes":             session | admin,
		"GET /api/v1/security/clamav":             session | admin,
		"PUT /api/v1/security/clamav":             session | admin,
		"POST /api/v1/security/clamav/install":    session | admin,
		"POST /api/v1/security/clamav/update":     session | admin,
		"POST /api/v1/security/clamav/scan":       session | admin,
		"GET /api/v1/security/clamav/jobs/:id":    session | admin,
		"GET /api/v1/security/clamav/reports/:id": session | admin,
		"DELETE /api/v1/security/bans/:ip":        session | admin,
		"GET /api/v1/users":                       session | admin,
		"POST /api/v1/users":                      session | admin,
		"PATCH /api/v1/users/:id":                 session | admin,
		"DELETE /api/v1/users/:id":                session | admin,
		"POST /api/v1/users/:id/password":         session | admin,
		"PUT /api/v1/system/timezone":             session | admin,
		"PUT /api/v1/system/acme-email":           session | admin,
		"PUT /api/v1/db-server/remote-access":     session | admin,
		"PUT /api/v1/db-server/logging":           session | admin,
		"GET /api/v1/system/version/notes":        session | admin,
		"POST /api/v1/system/version/update":      session | admin,
		"GET /api/v1/system/version/update/:id":   session | admin,
	}
	registered := registeredRoutes(t)
	for key := range want {
		if !registered[key] {
			t.Errorf("table lists %s, which is not a registered route", key)
		}
	}
	for key := range registered {
		rt, declared := routeTable[key]
		if !declared {
			t.Errorf("%s is registered without a routeTable entry", key)
			continue
		}
		if rt.access != want[key] { // a route missing from want must be authed (0)
			t.Errorf("%s: access %v, want %v", key, rt.access, want[key])
		}
	}
	for key := range routeTable {
		if !registered[key] {
			t.Errorf("routeTable lists %s, which is not registered", key)
		}
	}
}

// registeredRoutes are the app's /api/v1 routes as "METHOD /api/v1/pattern".
func registeredRoutes(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, r := range newApp(t).GetRoutes(true) { // true: skip middleware
		if r.Method == "HEAD" || r.Method == "OPTIONS" || !strings.HasPrefix(r.Path, "/api/v1/") {
			continue
		}
		out[r.Method+" "+r.Path] = true
	}
	if len(out) < 100 {
		t.Fatalf("only %d routes found; route walking is broken", len(out))
	}
	return out
}

// TestRouteGuardsFollowTable sends a request that each route's class must
// refuse, before any handler runs, to every route: the guards really come
// from routeTable.
func TestRouteGuardsFollowTable(t *testing.T) {
	app := roleApp(t)
	viewer, operator := roleLogin(t, app, "viewer"), roleLogin(t, app, "operator")
	se := newSiteEnv(t) // an admin with a write API token
	token, _ := se.newToken(t, "write", 0)
	fresh := newApp(t) // bob must change the password
	mustChange := loginTok(t, fresh)

	errCodeOf := func(out map[string]any) string {
		e, _ := out["error"].(map[string]any)
		s, _ := e["code"].(string)
		return s
	}
	for key, rt := range routeTable {
		method, pattern, _ := strings.Cut(key, " ")
		url := paramRe.ReplaceAllString(pattern, "1")
		if rt.access&public != 0 {
			if res, out := do(t, app, method, url, "{}", "", true); res.StatusCode == 401 && errCodeOf(out) == "unauthenticated" {
				t.Errorf("%s: public route asked for a session", key)
			}
			continue
		}
		if res, out := do(t, app, method, url, "{}", "", true); res.StatusCode != 401 || errCodeOf(out) != "unauthenticated" {
			t.Errorf("%s without a session: %d %v, want 401 unauthenticated", key, res.StatusCode, out)
		}
		if method != "GET" && rt.access&viewerWrite == 0 {
			if res, out := do(t, app, method, url, "{}", viewer, true); res.StatusCode != 403 || errCodeOf(out) != "forbidden" {
				t.Errorf("%s as viewer: %d %v, want 403 forbidden", key, res.StatusCode, out)
			}
		}
		if rt.access&admin != 0 {
			if res, out := do(t, app, method, url, "{}", operator, true); res.StatusCode != 403 || errCodeOf(out) != "forbidden" {
				t.Errorf("%s as operator: %d %v, want 403 forbidden", key, res.StatusCode, out)
			}
		}
		if rt.access&session != 0 {
			if code, out := se.bearerReq(t, token, method, url, "{}", false); code != 403 || errCodeOf(out) != "session_required" {
				t.Errorf("%s with an API token: %d %v, want 403 session_required", key, code, out)
			}
		}
		if rt.access&duringPasswordChange == 0 {
			if res, out := do(t, fresh, method, url, "{}", mustChange, true); res.StatusCode != 403 || errCodeOf(out) != "password_change_required" {
				t.Errorf("%s before the password change: %d %v, want 403 password_change_required", key, res.StatusCode, out)
			}
		}
	}
}
