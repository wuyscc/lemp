package server

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/state"
	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

func newApp(t *testing.T) *fiber.App {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := auth.New(db)
	h, _ := auth.HashPassword("secret-password")
	db.Exec(`INSERT INTO users (username, hash, must_change, created_at) VALUES ('bob', ?, 1, 0)`, h)
	e, err := state.Load("../../../testdata/env.json")
	if err != nil {
		t.Fatal(err)
	}
	return New(a, e, db, rpc.NewClientWithCaller(&fakeHelper{}))
}

func do(t *testing.T, app *fiber.App, method, url, body, cookie string, csrf bool) (*http.Response, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if csrf {
		req.Header.Set("X-Requested-With", "lemp-panel")
	}
	if cookie != "" {
		req.Header.Set("Cookie", "lemp_session="+cookie)
	}
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	var out map[string]any
	json.Unmarshal(b, &out)
	return res, out
}

func loginTok(t *testing.T, app *fiber.App) string {
	t.Helper()
	res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true)
	for _, c := range res.Cookies() {
		if c.Name == "lemp_session" {
			return c.Value
		}
	}
	t.Fatal("no session cookie")
	return ""
}

// readyTok logs bob in and clears must_change so normal routes are allowed.
func readyTok(t *testing.T, app *fiber.App) string {
	t.Helper()
	tok := loginTok(t, app)
	if res, _ := do(t, app, "POST", "/api/v1/auth/password", `{"current":"secret-password","new":"another-password"}`, tok, true); res.StatusCode != 200 {
		t.Fatalf("password change: %d", res.StatusCode)
	}
	return tok
}

func TestHealthAndNotFound(t *testing.T) {
	app := newApp(t)
	for url, want := range map[string]int{"/api/v1/health": 200, "/api/v1/nope": 401} {
		res, err := app.Test(httptest.NewRequest("GET", url, nil))
		if err != nil || res.StatusCode != want {
			t.Errorf("%s: %v %v", url, res, err)
		}
	}
	if res, _ := do(t, app, "GET", "/api/v1/nope", "", readyTok(t, app), false); res.StatusCode != 404 {
		t.Errorf("authed unknown route: %d", res.StatusCode)
	}
}

func TestCSRFGuard(t *testing.T) {
	app := newApp(t)
	res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", false)
	if res.StatusCode != 403 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestLoginCookieAndMe(t *testing.T) {
	app := newApp(t)
	res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	c := res.Cookies()[0]
	if c.Name != "lemp_session" || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("http cookie %+v", c)
	}
	_, out := do(t, app, "GET", "/api/v1/auth/me", "", c.Value, false)
	d := out["data"].(map[string]any)
	if d["username"] != "bob" || d["must_change"] != true {
		t.Errorf("me %v", out)
	}

	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"username":"bob","password":"secret-password"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "lemp-panel")
	req.Header.Set("X-Forwarded-Proto", "https")
	httpsRes, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if httpsRes.StatusCode != 200 {
		t.Fatalf("https login status %d", httpsRes.StatusCode)
	}
	httpsCookie := httpsRes.Cookies()[0]
	if httpsCookie.Name != "lemp_session" || !httpsCookie.HttpOnly || !httpsCookie.Secure || httpsCookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("https cookie %+v", httpsCookie)
	}
}

func TestBadLoginAndLockout(t *testing.T) {
	app := newApp(t)
	for i := 0; i < 5; i++ {
		res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"x"}`, "", true)
		if res.StatusCode != 401 {
			t.Fatalf("attempt %d: %d", i, res.StatusCode)
		}
	}
	res, _ := do(t, app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true)
	if res.StatusCode != 429 {
		t.Errorf("locked: %d", res.StatusCode)
	}
	res, out := do(t, app, "POST", "/api/v1/auth/login", `{}`, "", true)
	if res.StatusCode != 422 || out["error"] == nil {
		t.Errorf("validation: %d %v", res.StatusCode, out)
	}
}

func TestRequireAuth(t *testing.T) {
	app := newApp(t)
	for _, u := range []string{"/api/v1/auth/me", "/api/v1/system/env"} {
		if res, _ := do(t, app, "GET", u, "", "", false); res.StatusCode != 401 {
			t.Errorf("%s: %d", u, res.StatusCode)
		}
	}
	tok := readyTok(t, app)
	_, out := do(t, app, "GET", "/api/v1/system/env", "", tok, false)
	d := out["data"].(map[string]any)
	if d["family"] != "debian" || d["php"].([]any)[0] != "8.3" || d["db"].(map[string]any)["engine"] != "mariadb" {
		t.Errorf("env %v", out)
	}
}

func TestLogoutAndPassword(t *testing.T) {
	app := newApp(t)
	tok := loginTok(t, app)
	res, _ := do(t, app, "POST", "/api/v1/auth/password", `{"current":"wrong","new":"another-password"}`, tok, true)
	if res.StatusCode != 422 {
		t.Errorf("wrong current: %d", res.StatusCode)
	}
	res, _ = do(t, app, "POST", "/api/v1/auth/password", `{"current":"secret-password","new":"short"}`, tok, true)
	if res.StatusCode != 422 {
		t.Errorf("short: %d", res.StatusCode)
	}
	res, _ = do(t, app, "POST", "/api/v1/auth/password", `{"current":"secret-password","new":"another-password"}`, tok, true)
	if res.StatusCode != 200 {
		t.Fatalf("change: %d", res.StatusCode)
	}
	_, out := do(t, app, "GET", "/api/v1/auth/me", "", tok, false)
	if out["data"].(map[string]any)["must_change"] != false {
		t.Errorf("must_change not cleared: %v", out)
	}
	do(t, app, "POST", "/api/v1/auth/logout", "", tok, true)
	if res, _ := do(t, app, "GET", "/api/v1/auth/me", "", tok, false); res.StatusCode != 401 {
		t.Errorf("after logout: %d", res.StatusCode)
	}
}

func TestChangeUsername(t *testing.T) {
	app := newApp(t)
	tok := loginTok(t, app)
	res, _ := do(t, app, "POST", "/api/v1/auth/password", `{"current":"secret-password","new":"another-password"}`, tok, true)
	if res.StatusCode != 200 {
		t.Fatalf("password change: %d", res.StatusCode)
	}
	res, _ = do(t, app, "POST", "/api/v1/auth/username", `{"current":"wrong","username":"meowadmin"}`, tok, true)
	if res.StatusCode != 422 {
		t.Errorf("wrong current: %d", res.StatusCode)
	}
	res, _ = do(t, app, "POST", "/api/v1/auth/username", `{"current":"another-password","username":"bad name!"}`, tok, true)
	if res.StatusCode != 422 {
		t.Errorf("invalid username: %d", res.StatusCode)
	}
	res, out := do(t, app, "POST", "/api/v1/auth/username", `{"current":"another-password","username":"meowadmin"}`, tok, true)
	if res.StatusCode != 200 {
		t.Fatalf("rename: %d %v", res.StatusCode, out)
	}
	_, me := do(t, app, "GET", "/api/v1/auth/me", "", tok, false)
	if me["data"].(map[string]any)["username"] != "meowadmin" {
		t.Errorf("me username = %v", me)
	}
}

func loginStatus(t *testing.T, send func(*http.Request) (*http.Response, error), url, ip, pw string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/api/v1/auth/login", strings.NewReader(`{"username":"bob","password":"`+pw+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "lemp-panel")
	req.Header.Set("X-Real-IP", ip)
	res, err := send(req)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode
}

// A loopback peer (nginx) is trusted: lockout is per X-Real-IP, so one client cannot lock out another.
func TestLockoutUsesRealIPFromLoopbackProxy(t *testing.T) {
	app := newApp(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go app.Listener(ln)
	t.Cleanup(func() { app.Shutdown() })
	url := "http://" + ln.Addr().String()
	send := http.DefaultClient.Do
	for i := 0; i < 5; i++ {
		loginStatus(t, send, url, "203.0.113.9", "bad")
	}
	if got := loginStatus(t, send, url, "203.0.113.9", "secret-password"); got != 429 {
		t.Errorf("attacker ip not locked: %d", got)
	}
	if got := loginStatus(t, send, url, "198.51.100.7", "secret-password"); got != 200 {
		t.Errorf("other client locked out by attacker: %d", got)
	}
}

// app.Test peers are 0.0.0.0 (not loopback), so X-Real-IP must be ignored: rotating it cannot evade lockout.
func TestUntrustedPeerCannotSpoofIP(t *testing.T) {
	app := newApp(t)
	send := func(r *http.Request) (*http.Response, error) { return app.Test(r) }
	for i := 0; i < 5; i++ {
		loginStatus(t, send, "", "10.0.0."+string(rune('1'+i)), "bad")
	}
	if got := loginStatus(t, send, "", "10.9.9.9", "secret-password"); got != 429 {
		t.Errorf("spoofed X-Real-IP evaded lockout: %d", got)
	}
}

func TestSPAFallback(t *testing.T) {
	app := fiber.New(fiber.Config{ErrorHandler: api.ErrorHandler})
	app.Use(spa(fstest.MapFS{
		"index.html": {Data: []byte("<html>app</html>")},
		"_app/a.js":  {Data: []byte("x")},
	}))
	for url, want := range map[string]struct {
		code int
		body string
	}{
		"/":            {200, "<html>app</html>"},
		"/sites/3":     {200, "<html>app</html>"},
		"/_app/a.js":   {200, "x"},
		"/api/v1/nope": {404, ""},
	} {
		res, err := app.Test(httptest.NewRequest("GET", url, nil))
		if err != nil || res.StatusCode != want.code {
			t.Fatalf("%s: %v %v", url, res, err)
		}
		b, _ := io.ReadAll(res.Body)
		if want.body != "" && string(b) != want.body {
			t.Errorf("%s: body %q", url, b)
		}
	}
}

// bob starts with must_change: everything but me/password/logout is refused.
func TestMustChangeEnforced(t *testing.T) {
	app := newApp(t)
	tok := loginTok(t, app)
	for _, r := range [][2]string{{"GET", "/api/v1/system/env"}, {"GET", "/api/v1/sites"}, {"POST", "/api/v1/sites"},
		{"PUT", "/api/v1/sites/1"}, {"DELETE", "/api/v1/sites/1"}, {"GET", "/api/v1/php"}, {"PUT", "/api/v1/php/8.3/ini"},
		{"GET", "/api/v1/auth/password"}, {"GET", "/api/v1/nope"}} {
		res, out := do(t, app, r[0], r[1], "{}", tok, true)
		e, _ := out["error"].(map[string]any)
		if res.StatusCode != 403 || e == nil || e["code"] != "password_change_required" {
			t.Errorf("%v: %d %v", r, res.StatusCode, out)
		}
	}
	if res, _ := do(t, app, "GET", "/api/v1/auth/me", "", tok, false); res.StatusCode != 200 {
		t.Errorf("me: %d", res.StatusCode)
	}
	if res, _ := do(t, app, "GET", "/api/v1/system/rules", "", tok, false); res.StatusCode != 200 {
		t.Errorf("system/rules while must_change: %d", res.StatusCode)
	}
	if res, _ := do(t, app, "POST", "/api/v1/auth/password", `{"current":"secret-password","new":"another-password"}`, tok, true); res.StatusCode != 200 {
		t.Fatalf("password: %d", res.StatusCode)
	}
	for _, u := range []string{"/api/v1/system/env", "/api/v1/sites", "/api/v1/php"} {
		if res, _ := do(t, app, "GET", u, "", tok, false); res.StatusCode != 200 {
			t.Errorf("after change %s: %d", u, res.StatusCode)
		}
	}
	if res, _ := do(t, app, "POST", "/api/v1/auth/logout", "", tok, true); res.StatusCode != 200 {
		t.Errorf("logout: %d", res.StatusCode)
	}
}

func TestMustChangeCanLogout(t *testing.T) {
	app := newApp(t)
	tok := loginTok(t, app)
	if res, _ := do(t, app, "POST", "/api/v1/auth/logout", "", tok, true); res.StatusCode != 200 {
		t.Fatalf("logout: %d", res.StatusCode)
	}
	if res, _ := do(t, app, "GET", "/api/v1/auth/me", "", tok, false); res.StatusCode != 401 {
		t.Fatalf("after logout: %d", res.StatusCode)
	}
}
