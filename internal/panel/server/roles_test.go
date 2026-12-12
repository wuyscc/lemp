package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

// roleApp serves a panel with one ready user per role, all with the same password.
func roleApp(t *testing.T) *fiber.App {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	h, _ := auth.HashPassword("secret-password")
	for _, role := range []auth.Role{auth.RoleAdmin, auth.RoleOperator, auth.RoleViewer} {
		if _, err := db.Exec(`INSERT INTO users (username, hash, must_change, created_at, role) VALUES (?, ?, 0, 0, ?)`, string(role), h, string(role)); err != nil {
			t.Fatal(err)
		}
	}
	e, err := state.Load("../../../testdata/env.json")
	if err != nil {
		t.Fatal(err)
	}
	return New(auth.New(db), e, db, rpc.NewClientWithCaller(&fakeHelper{}))
}

func roleLogin(t *testing.T, app *fiber.App, user string) string {
	t.Helper()
	res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"`+user+`","password":"secret-password"}`, "", true)
	for _, c := range res.Cookies() {
		if c.Name == "lemp_session" {
			return c.Value
		}
	}
	t.Fatalf("%s: no session cookie (status %d)", user, res.StatusCode)
	return ""
}

func TestMeReportsTheRole(t *testing.T) {
	app := roleApp(t)
	for _, role := range []string{"admin", "operator", "viewer"} {
		_, out := do(t, app, "GET", "/api/v1/auth/me", "", roleLogin(t, app, role), false)
		if got := out["data"].(map[string]any)["role"]; got != role {
			t.Fatalf("%s: me.role = %v", role, got)
		}
	}
}

func TestViewerCannotChangeAnything(t *testing.T) {
	app := roleApp(t)
	viewer := roleLogin(t, app, "viewer")
	if res, _ := do(t, app, "GET", "/api/v1/sites", "", viewer, false); res.StatusCode != 200 {
		t.Fatalf("viewer GET sites: %d", res.StatusCode)
	}
	res, out := do(t, app, "POST", "/api/v1/sites", `{"domain":"x.example.com"}`, viewer, true)
	if res.StatusCode != 403 || out["error"].(map[string]any)["code"] != "forbidden" {
		t.Fatalf("viewer POST sites: %d %v", res.StatusCode, out)
	}
	if res, _ := do(t, app, "POST", "/api/v1/auth/logout", "", viewer, true); res.StatusCode != 200 && res.StatusCode != 204 {
		t.Fatalf("viewer logout: %d", res.StatusCode)
	}
	operator := roleLogin(t, app, "operator")
	if res, _ := do(t, app, "POST", "/api/v1/sites", `{"domain":"x.example.com"}`, operator, true); res.StatusCode == 403 {
		t.Fatalf("operator POST sites was refused")
	}
}

func TestRequireAdmin(t *testing.T) {
	app := fiber.New(fiber.Config{ErrorHandler: api.ErrorHandler})
	app.Get("/x", func(c fiber.Ctx) error {
		c.Locals(userKey, &auth.User{Role: auth.Role(c.Query("role"))})
		return c.Next()
	}, requireAdmin, func(c fiber.Ctx) error { return c.SendString("ok") })
	for role, want := range map[string]int{"admin": 200, "operator": 403, "viewer": 403, "": 403} {
		res, err := app.Test(mustReq(t, "/x?role="+role))
		if err != nil || res.StatusCode != want {
			t.Fatalf("role %q: %v %v, want %d", role, res, err, want)
		}
	}
}

func mustReq(t *testing.T, url string) *http.Request {
	t.Helper()
	return httptest.NewRequest("GET", url, nil)
}

func TestOnlyAdminsChangeTheTimezone(t *testing.T) {
	app := roleApp(t)
	for role, forbidden := range map[string]bool{"admin": false, "operator": true, "viewer": true} {
		res, _ := do(t, app, "PUT", "/api/v1/system/timezone", `{"zone":"UTC"}`, roleLogin(t, app, role), true)
		if (res.StatusCode == 403) != forbidden {
			t.Fatalf("%s: PUT timezone = %d, forbidden want %v", role, res.StatusCode, forbidden)
		}
	}
}
