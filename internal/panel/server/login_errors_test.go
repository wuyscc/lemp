package server

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
)

func TestLoginErrMapsEveryOutcome(t *testing.T) {
	other := errors.New("disk full")
	for _, tc := range []struct {
		err    error
		status int
		code   string
		detail string
	}{
		{auth.ErrIPBanned, 429, "ip_banned", "ip banned"},
		{auth.ErrLocked, 429, "locked", "locked"},
		{auth.ErrInvalidCredentials, 401, "invalid_credentials", "invalid credentials"},
		{auth.ErrInvalidCode, 401, "invalid_code", "invalid code"},
		{auth.ErrInvalidWebAuthn, 401, "invalid_passkey", "invalid passkey"},
		{auth.ErrInvalidMFAToken, 401, "invalid_mfa_token", "invalid mfa token"},
		{fmt.Errorf("wrapped: %w", auth.ErrLocked), 429, "locked", "locked"},
		{other, 0, "", ""},
	} {
		if isLoginOutcome(tc.err) != (tc.status != 0) {
			t.Errorf("isLoginOutcome(%v) = %v; login only looks up the named user for a login outcome", tc.err, !(tc.status != 0))
		}
		app := fiber.New()
		var got error
		var detail string
		var actor *auth.User
		app.Get("/", func(c fiber.Ctx) error {
			got = loginErr(c, &auth.User{ID: 7}, tc.err)
			detail, actor = auditOf(c).detail, auditOf(c).actor
			return nil
		})
		if _, err := app.Test(httptest.NewRequest("GET", "/", nil)); err != nil {
			t.Fatal(err)
		}
		if tc.status == 0 {
			if got != other || detail != "" || actor != nil {
				t.Errorf("%v: got %v, detail %q, actor %v; want it unchanged and unaudited", tc.err, got, detail, actor)
			}
			continue
		}
		var ae *api.Error
		if !errors.As(got, &ae) || ae.Status != tc.status || ae.Code != tc.code || detail != tc.detail || actor == nil || actor.ID != 7 {
			t.Errorf("%v: got %+v, detail %q, actor %v; want %d %s %q", tc.err, got, detail, actor, tc.status, tc.code, tc.detail)
		}
	}
}

// Failed login steps leave an audit row with a fixed detail; the actor is named
// only when the username exists.
func TestLoginFailuresAuditFixedDetail(t *testing.T) {
	app, _, db := banApp(t)
	for _, tc := range []struct {
		path, body, action, username, detail string
	}{
		{"/api/v1/auth/login", `{"username":"admin","password":"wrong"}`, "auth.login", "admin", "invalid credentials"},
		{"/api/v1/auth/login", `{"username":"hunter2-typed-here","password":"wrong"}`, "auth.login", "", "invalid credentials"},
		{"/api/v1/auth/login/2fa", `{"mfa_token":"x","code":"123456"}`, "auth.login.2fa", "", "invalid mfa token"},
		{"/api/v1/auth/login/passkey/begin", `{"mfa_token":"x"}`, "auth.login.passkey.begin", "", "invalid mfa token"},
		{"/api/v1/auth/login/passkey/finish", `{"mfa_token":"x","challenge_token":"y","credential":{}}`, "auth.login.passkey.finish", "", "invalid mfa token"},
	} {
		if res, _ := do(t, app, "POST", tc.path, tc.body, "", true); res.StatusCode != 401 {
			t.Fatalf("%s: %d", tc.path, res.StatusCode)
		}
		var action, username, detail string
		if err := db.QueryRow(`SELECT action, username, detail FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&action, &username, &detail); err != nil {
			t.Fatal(err)
		}
		if action != tc.action || username != tc.username || detail != tc.detail {
			t.Errorf("%s %s: audit = %q %q %q; want %q %q %q", tc.path, tc.body, action, username, detail, tc.action, tc.username, tc.detail)
		}
	}
}
