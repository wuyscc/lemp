package server

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/state"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

// banApp serves a panel with an admin and an operator and returns its auth service and database.
func banApp(t *testing.T) (*fiber.App, *auth.Service, *sql.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h, _ := auth.HashPassword("secret-password")
	for _, role := range []string{"admin", "operator"} {
		if _, err := db.Exec(`INSERT INTO users (username, hash, must_change, created_at, role) VALUES (?, ?, 0, 0, ?)`, role, h, role); err != nil {
			t.Fatal(err)
		}
	}
	e, err := state.Load("../../../testdata/env.json")
	if err != nil {
		t.Fatal(err)
	}
	a := auth.New(db)
	return New(a, e, db, rpc.NewClientWithCaller(&fakeHelper{})), a, db
}

func TestLoginBanRefusesAndUnbanLifts(t *testing.T) {
	app, a, _ := banApp(t)
	for i := 0; i < 10; i++ {
		res, _ := do(t, app, "POST", "/api/v1/auth/login", fmt.Sprintf(`{"username":"nobody%d","password":"x"}`, i), "", true)
		if res.StatusCode != 401 {
			t.Fatalf("attempt %d: %d", i, res.StatusCode)
		}
	}
	// Banned: even the right password is refused, and so are the 2FA routes.
	for path, body := range map[string]string{
		"/api/v1/auth/login":                `{"username":"admin","password":"secret-password"}`,
		"/api/v1/auth/login/2fa":            `{"mfa_token":"x","code":"123456"}`,
		"/api/v1/auth/login/passkey/begin":  `{"mfa_token":"x"}`,
		"/api/v1/auth/login/passkey/finish": `{"mfa_token":"x","challenge_token":"y","credential":{}}`,
	} {
		res, out := do(t, app, "POST", path, body, "", true)
		if res.StatusCode != 429 || out["error"].(map[string]any)["code"] != "ip_banned" {
			t.Fatalf("%s while banned: %d %v", path, res.StatusCode, out)
		}
	}

	// An admin session (created past the HTTP guard) can see and lift the ban.
	admin, err := a.Authenticate("admin", "198.51.100.1", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	op, err := a.Authenticate("operator", "198.51.100.2", "secret-password")
	if err != nil {
		t.Fatal(err)
	}
	adminTok, opTok := admin.SessionToken, op.SessionToken
	if res, _ := do(t, app, "GET", "/api/v1/security/bans", "", opTok, false); res.StatusCode != 403 {
		t.Fatalf("operator list bans: %d", res.StatusCode)
	}
	res, out := do(t, app, "GET", "/api/v1/security/bans", "", adminTok, false)
	bans, _ := out["data"].([]any)
	if res.StatusCode != 200 || len(bans) != 1 {
		t.Fatalf("list bans: %d %v", res.StatusCode, out)
	}
	ip := bans[0].(map[string]any)["ip"].(string)
	if res, _ := do(t, app, "DELETE", "/api/v1/security/bans/"+url.PathEscape(ip), "", opTok, true); res.StatusCode != 403 {
		t.Fatalf("operator unban: %d", res.StatusCode)
	}
	if res, out := do(t, app, "DELETE", "/api/v1/security/bans/"+url.PathEscape(ip), "", adminTok, true); res.StatusCode != 200 {
		t.Fatalf("unban: %d %v", res.StatusCode, out)
	}
	if res, _ := do(t, app, "DELETE", "/api/v1/security/bans/"+url.PathEscape(ip), "", adminTok, true); res.StatusCode != 404 {
		t.Fatalf("second unban: %d", res.StatusCode)
	}
	if res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"admin","password":"secret-password"}`, "", true); res.StatusCode != 200 {
		t.Fatalf("login after unban: %d", res.StatusCode)
	}
	if got := actionLabel("DELETE", "/api/v1/security/bans/:ip"); got != "security.ban.remove" {
		t.Fatalf("audit action = %q", got)
	}
}
