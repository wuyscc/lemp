package server

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func errCode(out map[string]any) any {
	e, _ := out["error"].(map[string]any)
	return e["code"]
}

func TestUsersNeedAnAdminSession(t *testing.T) {
	app := roleApp(t)
	for _, role := range []string{"operator", "viewer"} {
		tok := roleLogin(t, app, role)
		if res, _ := do(t, app, "GET", "/api/v1/users", "", tok, false); res.StatusCode != 403 {
			t.Fatalf("%s GET users: %d", role, res.StatusCode)
		}
		if res, _ := do(t, app, "POST", "/api/v1/users", `{"username":"x1","password":"a-long-password","role":"viewer"}`, tok, true); res.StatusCode != 403 {
			t.Fatalf("%s POST users: %d", role, res.StatusCode)
		}
	}
}

func TestUserManagement(t *testing.T) {
	app := roleApp(t)
	admin := roleLogin(t, app, "admin")

	res, out := do(t, app, "GET", "/api/v1/users", "", admin, false)
	if list, _ := out["data"].([]any); res.StatusCode != 200 || len(list) != 3 {
		t.Fatalf("list: %d %v", res.StatusCode, out)
	}

	res, out = do(t, app, "POST", "/api/v1/users", `{"username":"carol","password":"a-long-password","role":"operator"}`, admin, true)
	if res.StatusCode != 201 {
		t.Fatalf("create: %d %v", res.StatusCode, out)
	}
	carol := out["data"].(map[string]any)
	if carol["role"] != "operator" || carol["must_change"] != true || carol["disabled"] != false || carol["password"] != nil {
		t.Fatalf("created: %v", carol)
	}
	id := strconv.Itoa(int(carol["id"].(float64)))
	for body, field := range map[string]string{
		`{"username":"carol","password":"a-long-password","role":"viewer"}`:    "username",
		`{"username":"bad name","password":"a-long-password","role":"viewer"}`: "username",
		`{"username":"dave","password":"short","role":"viewer"}`:               "password",
		`{"username":"dave","password":"a-long-password","role":"root"}`:       "role",
	} {
		res, out := do(t, app, "POST", "/api/v1/users", body, admin, true)
		if res.StatusCode != 422 {
			t.Fatalf("create %s: %d %v (want a %s error)", body, res.StatusCode, out, field)
		}
	}

	res, out = do(t, app, "POST", "/api/v1/users", `{"username":"erin","role":"viewer"}`, admin, true)
	if pw, _ := out["data"].(map[string]any)["password"].(string); res.StatusCode != 201 || len(pw) < 12 {
		t.Fatalf("create with generated password: %d %v", res.StatusCode, out)
	}

	// carol logs in; disabling her ends that session at once.
	do(t, app, "POST", "/api/v1/users/"+id+"/password", `{"password":"carols-password"}`, admin, true)
	carolTok := roleLogin2(t, app, "carol", "carols-password")
	if res, out := do(t, app, "PATCH", "/api/v1/users/"+id, `{"role":"viewer","disabled":true}`, admin, true); res.StatusCode != 200 {
		t.Fatalf("patch: %d %v", res.StatusCode, out)
	}
	if res, _ := do(t, app, "GET", "/api/v1/auth/me", "", carolTok, false); res.StatusCode != 401 {
		t.Fatalf("disabled user's session: %d", res.StatusCode)
	}
	if res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"carol","password":"carols-password"}`, "", true); res.StatusCode != 401 {
		t.Fatalf("disabled user login: %d", res.StatusCode)
	}

	res, out = do(t, app, "POST", "/api/v1/users/"+id+"/password", `{}`, admin, true)
	if pw, _ := out["data"].(map[string]any)["password"].(string); res.StatusCode != 200 || len(pw) < 12 {
		t.Fatalf("reset: %d %v", res.StatusCode, out)
	}
	if res, out := do(t, app, "DELETE", "/api/v1/users/"+id, "", admin, true); res.StatusCode != 200 {
		t.Fatalf("delete: %d %v", res.StatusCode, out)
	}
	if res, _ := do(t, app, "DELETE", "/api/v1/users/"+id, "", admin, true); res.StatusCode != 404 {
		t.Fatalf("delete again: %d", res.StatusCode)
	}
}

// roleLogin2 logs in as user with password pw and returns the session cookie value.
func roleLogin2(t *testing.T, app *fiber.App, user, pw string) string {
	t.Helper()
	res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"`+user+`","password":"`+pw+`"}`, "", true)
	for _, c := range res.Cookies() {
		if c.Name == "lemp_session" {
			return c.Value
		}
	}
	t.Fatalf("%s: no session cookie (status %d)", user, res.StatusCode)
	return ""
}

func TestUserGuards(t *testing.T) {
	app := roleApp(t)
	admin := roleLogin(t, app, "admin")
	_, out := do(t, app, "GET", "/api/v1/auth/me", "", admin, false)
	self := strconv.Itoa(int(out["data"].(map[string]any)["id"].(float64)))

	for _, c := range []struct{ method, path, body, code string }{
		{"PATCH", "/api/v1/users/" + self, `{"role":"viewer"}`, "last_admin"},
		{"PATCH", "/api/v1/users/" + self, `{"disabled":true}`, "own_account"},
		{"DELETE", "/api/v1/users/" + self, ``, "own_account"},
		{"POST", "/api/v1/users/" + self + "/password", `{}`, "own_account"},
	} {
		res, out := do(t, app, c.method, c.path, c.body, admin, true)
		if res.StatusCode != 409 || errCode(out) != c.code {
			t.Fatalf("%s %s %s: %d %v, want 409 %s", c.method, c.path, c.body, res.StatusCode, out, c.code)
		}
	}
	if res, out := do(t, app, "PATCH", "/api/v1/users/"+self, `{}`, admin, true); res.StatusCode != 422 {
		t.Fatalf("empty patch: %d %v", res.StatusCode, out)
	}
}

// The users.update audit detail is stored history: these texts must not change.
func TestUserUpdateAuditDetail(t *testing.T) {
	app, _, db := banApp(t)
	admin := roleLogin2(t, app, "admin", "secret-password")
	var opID int
	if err := db.QueryRow(`SELECT id FROM users WHERE username = 'operator'`).Scan(&opID); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/users/" + strconv.Itoa(opID)
	for _, tc := range []struct{ body, detail string }{
		{`{"role":"viewer"}`, "user %d: role viewer"},
		{`{"role":"operator","disabled":true}`, "user %d: role operator, disabled"},
		{`{"disabled":false}`, "user %d: enabled"},
		{`{"disabled":true}`, "user %d: disabled"},
		{`{"role":"viewer","disabled":false}`, "user %d: role viewer, enabled"},
	} {
		if res, out := do(t, app, "PATCH", path, tc.body, admin, true); res.StatusCode != 200 {
			t.Fatalf("%s: %d %v", tc.body, res.StatusCode, out)
		}
		var detail string
		if err := db.QueryRow(`SELECT detail FROM audit_log WHERE action = 'users.update' ORDER BY id DESC LIMIT 1`).Scan(&detail); err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf(tc.detail, opID); detail != want {
			t.Errorf("%s: detail %q, want %q", tc.body, detail, want)
		}
	}
}
