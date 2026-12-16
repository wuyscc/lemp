package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/totp"
)

// bearerReq sends a request authenticated with a bearer token (and no cookie).
func (se *siteEnv) bearerReq(t *testing.T, token, method, url, body string, csrf bool) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if csrf {
		req.Header.Set("X-Requested-With", "meow-panel")
	}
	res, err := se.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	var out map[string]any
	json.Unmarshal(b, &out)
	return res.StatusCode, out
}

func (se *siteEnv) audit(t *testing.T, query string) []map[string]any {
	t.Helper()
	code, out := se.req(t, "GET", "/api/v1/security/audit"+query, nil)
	if code != 200 {
		t.Fatalf("audit %s: %d %v", query, code, out)
	}
	var rows []map[string]any
	for _, r := range out["data"].([]any) {
		rows = append(rows, r.(map[string]any))
	}
	return rows
}

func (se *siteEnv) newToken(t *testing.T, scope string, days int) (string, float64) {
	t.Helper()
	code, out := se.req(t, "POST", "/api/v1/security/tokens", map[string]any{"name": "ci", "scope": scope, "expires_in_days": days})
	if code != 201 {
		t.Fatalf("create token: %d %v", code, out)
	}
	d := out["data"].(map[string]any)
	return d["token"].(string), d["id"].(float64)
}

func TestAuditRecordsMutationsOnly(t *testing.T) {
	se := newSiteEnv(t)
	se.req(t, "GET", "/api/v1/sites", nil)
	se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "bad domain"}) // 422
	se.req(t, "POST", "/api/v1/auth/login", map[string]any{"username": "bob", "password": "wrong-password-x"})
	se.req(t, "POST", "/api/v1/auth/login", map[string]any{"username": "SuperSecretPassword123", "password": "x"})
	rows := se.audit(t, "")
	if len(rows) != 4 { // setup login in newSiteEnv + the 3 above
		t.Fatalf("rows: %v", rows)
	}
	byAction := map[string][]map[string]any{}
	for _, r := range rows {
		byAction[r["action"].(string)] = append(byAction[r["action"].(string)], r)
	}
	if s := byAction["sites.create"]; len(s) != 1 || s[0]["status"] != 422.0 || s[0]["path"] != "/api/v1/sites" || s[0]["username"] != "bob" || s[0]["method"] != "POST" || s[0]["request_id"] == "" {
		t.Errorf("site create: %v", s)
	}
	logins := byAction["auth.login"]
	if len(logins) != 3 {
		t.Fatalf("logins: %v", logins)
	}
	var failedKnown, failedUnknown map[string]any
	for _, l := range logins {
		if l["status"] == 401.0 && l["username"] == "bob" {
			failedKnown = l
		}
		if l["status"] == 401.0 && l["username"] == "" {
			failedUnknown = l
		}
	}
	if failedKnown == nil || failedUnknown == nil {
		t.Fatalf("failed logins not attributed as expected: %v", logins)
	}
	raw, _ := json.Marshal(rows)
	for _, secret := range []string{"wrong-password-x", "SuperSecretPassword123", se.tok} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("audit leaks %q", secret)
		}
	}
}

func TestAuditRouteParamsAndQueryNotRecorded(t *testing.T) {
	se := newSiteEnv(t)
	se.req(t, "DELETE", "/api/v1/sites/999?token=hunter2", nil)
	rows := se.audit(t, "?filter[method]=DELETE")
	if len(rows) != 1 || rows[0]["path"] != "/api/v1/sites/:id" || rows[0]["action"] != "sites.delete" || rows[0]["status"] != 404.0 {
		t.Errorf("%v", rows)
	}
}

func TestAuditListFilters(t *testing.T) {
	se := newSiteEnv(t)
	ins := func(ts int64, user, method, path string, status int) {
		se.db.Exec(`INSERT INTO audit_log (ts, username, method, path, status) VALUES (?, ?, ?, ?, ?)`, ts, user, method, path, status)
	}
	d := func(s string) int64 { x, _ := time.Parse("2006-01-02", s); return x.Unix() }
	ins(d("2020-01-01")+10, "alice", "POST", "/api/v1/sites", 201)
	ins(d("2020-01-02")+10, "alice", "DELETE", "/api/v1/databases/:id", 404)
	ins(d("2020-01-03")+10, "carol", "PUT", "/api/v1/php/:version/ini", 500)
	ids := func(q string) string {
		var s []string
		for _, r := range se.audit(t, "?"+q) {
			if r["ts"].(string) < "2021" {
				s = append(s, r["path"].(string))
			}
		}
		return strings.Join(s, ",")
	}
	for q, want := range map[string]string{
		"filter[user]=alice": "/api/v1/databases/:id,/api/v1/sites",
		"filter[method]=put": "/api/v1/php/:version/ini",
		"filter[status]=404": "/api/v1/databases/:id",
		"filter[status]=5xx": "/api/v1/php/:version/ini",
		"q=data":             "/api/v1/databases/:id",
		"filter[from]=2020-01-02&filter[to]=2020-01-02": "/api/v1/databases/:id",
		"filter[from]=2020-01-02":                       "/api/v1/php/:version/ini,/api/v1/databases/:id",
		"sort=ts&filter[to]=2020-01-02":                 "/api/v1/sites,/api/v1/databases/:id",
	} {
		if got := ids(q); got != want {
			t.Errorf("%s: got %q want %q", q, got, want)
		}
	}
	for _, q := range []string{"filter[status]=abc", "filter[method]=GET", "filter[from]=yesterday", "sort=password", "per_page=500"} {
		if code, _ := se.req(t, "GET", "/api/v1/security/audit?"+q, nil); code != 422 {
			t.Errorf("%s: %d", q, code)
		}
	}
	_, out := se.req(t, "GET", "/api/v1/security/audit?per_page=2&page=2", nil)
	if m := out["meta"].(map[string]any); m["per_page"] != 2.0 || m["total"].(float64) < 3 {
		t.Errorf("meta %v", m)
	}
}

func TestAuditPrune(t *testing.T) {
	se := newSiteEnv(t)
	now := time.Now()
	for _, age := range []time.Duration{200 * 24 * time.Hour, 179 * 24 * time.Hour} {
		se.db.Exec(`INSERT INTO audit_log (ts, method, path, status) VALUES (?, 'POST', '/x', 200)`, now.Add(-age).Unix())
	}
	n, err := PruneAudit(se.db, now, AuditRetention)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
}

func TestBearerTokenScopes(t *testing.T) {
	se := newSiteEnv(t)
	read, _ := se.newToken(t, "read", 0)
	write, wid := se.newToken(t, "write", 30)

	if code, _ := se.bearerReq(t, read, "GET", "/api/v1/sites", "", false); code != 200 {
		t.Errorf("read GET: %d", code)
	}
	if code, out := se.bearerReq(t, read, "POST", "/api/v1/sites", `{}`, false); code != 403 || out["error"].(map[string]any)["code"] != "insufficient_scope" {
		t.Errorf("read POST: %d %v", code, out)
	}
	if code, _ := se.bearerReq(t, write, "POST", "/api/v1/sites", `{}`, false); code != 422 { // reached the handler, no CSRF header needed
		t.Errorf("write POST: %d", code)
	}
	// the cookie still needs the CSRF header
	if res, _ := do(t, se.app, "POST", "/api/v1/sites", `{}`, se.tok, false); res.StatusCode != 403 {
		t.Errorf("cookie without csrf: %d", res.StatusCode)
	}
	if code, _ := se.bearerReq(t, "lemp_"+strings.Repeat("0", 64), "GET", "/api/v1/sites", "", false); code != 401 {
		t.Errorf("unknown token: %d", code)
	}
	// a bad bearer never falls back to a valid cookie
	req := httptest.NewRequest("GET", "/api/v1/sites", nil)
	req.Header.Set("Authorization", "Bearer nope")
	req.Header.Set("Cookie", "lemp_session="+se.tok)
	if res, _ := se.app.Test(req); res.StatusCode != 401 {
		t.Errorf("bad bearer with cookie: %d", res.StatusCode)
	}
	// bearer does not skip the CSRF requirement of login
	if code, _ := se.bearerReq(t, write, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, false); code != 403 {
		t.Errorf("login with bearer, no csrf: %d", code)
	}

	// audit records the token id
	var found bool
	for _, r := range se.audit(t, "?filter[status]=422") {
		if r["token_id"] == wid && r["username"] == "bob" {
			found = true
		}
	}
	if !found {
		t.Error("token id not audited")
	}

	// revoked
	if code, _ := se.req(t, "DELETE", "/api/v1/security/tokens/"+itoa(wid), nil); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _ := se.bearerReq(t, write, "GET", "/api/v1/sites", "", false); code != 401 {
		t.Errorf("revoked token: %d", code)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/security/tokens/9999", nil); code != 404 {
		t.Errorf("revoke unknown: %d", code)
	}
}

func itoa(f float64) string { return strconv.Itoa(int(f)) }

func TestBearerTokenExpires(t *testing.T) {
	se := newSiteEnv(t)
	tok, id := se.newToken(t, "read", 1)
	se.db.Exec(`UPDATE api_tokens SET expires_at = ? WHERE id = ?`, time.Now().Add(-time.Minute).Unix(), id)
	if code, _ := se.bearerReq(t, tok, "GET", "/api/v1/sites", "", false); code != 401 {
		t.Errorf("expired: %d", code)
	}
}

func TestTokensCannotManageSecurity(t *testing.T) {
	se := newSiteEnv(t)
	tok, _ := se.newToken(t, "write", 0)
	for _, c := range [][2]string{
		{"POST", "/api/v1/security/fail2ban/ban"}, {"POST", "/api/v1/security/fail2ban/unban"},
		{"POST", "/api/v1/security/tokens"}, {"GET", "/api/v1/security/tokens"}, {"DELETE", "/api/v1/security/tokens/1"},
		{"GET", "/api/v1/security/sessions"}, {"DELETE", "/api/v1/security/sessions/1"},
		{"POST", "/api/v1/auth/password"}, {"POST", "/api/v1/auth/logout"}, {"GET", "/api/v1/auth/2fa"},
		{"POST", "/api/v1/auth/2fa/setup"}, {"POST", "/api/v1/auth/2fa/enable"}, {"POST", "/api/v1/auth/2fa/disable"},
		{"POST", "/api/v1/auth/2fa/recovery/regenerate"},
		{"GET", "/api/v1/auth/passkeys"}, {"POST", "/api/v1/auth/passkeys/register/begin"},
		{"POST", "/api/v1/auth/passkeys/register/finish"}, {"DELETE", "/api/v1/auth/passkeys/1"},
	} {
		code, out := se.bearerReq(t, tok, c[0], c[1], `{}`, false)
		if code != 403 || out["error"].(map[string]any)["code"] != "session_required" {
			t.Errorf("%s %s: %d %v", c[0], c[1], code, out)
		}
	}
	if code, _ := se.bearerReq(t, tok, "GET", "/api/v1/auth/me", "", false); code != 200 {
		t.Errorf("me: %d", code)
	}
}

func TestTokenValidationAndListing(t *testing.T) {
	se := newSiteEnv(t)
	for _, b := range []map[string]any{{"name": "", "scope": "read"}, {"name": "x", "scope": "admin"}, {"name": "x", "scope": "read", "expires_in_days": 4000}} {
		if code, _ := se.req(t, "POST", "/api/v1/security/tokens", b); code != 422 {
			t.Errorf("%v: %d", b, code)
		}
	}
	tok, _ := se.newToken(t, "read", 7)
	_, out := se.req(t, "GET", "/api/v1/security/tokens", nil)
	l := out["data"].([]any)
	raw, _ := json.Marshal(l)
	if len(l) != 1 || strings.Contains(string(raw), tok) || strings.Contains(string(raw), "token_hash") || l[0].(map[string]any)["expires_at"] == nil {
		t.Errorf("%s", raw)
	}
}

func TestTwoFactorFlow(t *testing.T) {
	se := newSiteEnv(t)
	_, out := se.req(t, "POST", "/api/v1/auth/2fa/setup", nil)
	d := out["data"].(map[string]any)
	if !strings.HasPrefix(d["uri"].(string), "otpauth://totp/") || d["secret"] == "" {
		t.Fatalf("%v", out)
	}
	secret, err := b32decode(d["secret"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := se.req(t, "POST", "/api/v1/auth/2fa/enable", map[string]any{"code": "000000"}); code != 422 {
		t.Errorf("bad enable: %d", code)
	}
	// not active yet: plain login still works
	if res, _ := do(t, se.app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true); res.StatusCode != 200 || len(res.Cookies()) == 0 {
		t.Errorf("login before enable: %d", res.StatusCode)
	}
	now := time.Now()
	code, out := se.req(t, "POST", "/api/v1/auth/2fa/enable", map[string]any{"code": totp.Code(secret, totp.Step(now))})
	if code != 200 {
		t.Fatalf("enable: %d %v", code, out)
	}
	rc := out["data"].(map[string]any)["recovery_codes"].([]any)
	if len(rc) != 10 {
		t.Fatalf("recovery %v", rc)
	}
	_, out = se.req(t, "GET", "/api/v1/auth/2fa", nil)
	if st := out["data"].(map[string]any); st["enabled"] != true || st["recovery_remaining"] != 10.0 {
		t.Errorf("status %v", st)
	}
	if code, _ := se.req(t, "POST", "/api/v1/auth/2fa/setup", nil); code != 409 {
		t.Errorf("setup when enabled: %d", code)
	}

	// login now needs the second step
	res, out := do(t, se.app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true)
	ld := out["data"].(map[string]any)
	if res.StatusCode != 200 || ld["mfa_required"] != true || len(res.Cookies()) != 0 {
		t.Fatalf("login: %d %v cookies=%v", res.StatusCode, out, res.Cookies())
	}
	mt := ld["mfa_token"].(string)
	if res, _ := do(t, se.app, "GET", "/api/v1/auth/me", "", mt, false); res.StatusCode != 401 {
		t.Error("mfa token works as session")
	}
	post := func(body map[string]any) (int, []*http_cookie) {
		raw, _ := json.Marshal(body)
		res, _ := do(t, se.app, "POST", "/api/v1/auth/login/2fa", string(raw), "", true)
		return res.StatusCode, res.Cookies()
	}
	if c, ck := post(map[string]any{"mfa_token": mt, "code": "000000"}); c != 401 || len(ck) != 0 {
		t.Errorf("wrong code: %d", c)
	}
	if c, _ := post(map[string]any{"mfa_token": mt}); c != 422 {
		t.Errorf("no code: %d", c)
	}
	if c, _ := post(map[string]any{"mfa_token": mt, "code": "1", "recovery_code": "x"}); c != 422 {
		t.Errorf("both codes: %d", c)
	}
	// recovery code completes the login, once
	c, ck := post(map[string]any{"mfa_token": mt, "recovery_code": rc[0]})
	if c != 200 || len(ck) == 0 || ck[0].Name != "lemp_session" {
		t.Fatalf("recovery login: %d", c)
	}
	if c, _ := post(map[string]any{"mfa_token": mt, "recovery_code": rc[0]}); c != 401 {
		t.Errorf("token reuse: %d", c)
	}
	// disable needs password and a code
	if code, _ := se.req(t, "POST", "/api/v1/auth/2fa/disable", map[string]any{"password": "nope-nope-nope", "code": rc[1]}); code != 422 {
		t.Errorf("disable bad password: %d", code)
	}
	if code, _ := se.req(t, "POST", "/api/v1/auth/2fa/disable", map[string]any{"password": "secret-password", "code": rc[1]}); code != 200 {
		t.Errorf("disable: %d", code)
	}
	if code, _ := se.req(t, "POST", "/api/v1/auth/2fa/disable", map[string]any{"password": "secret-password", "code": rc[1]}); code != 409 {
		t.Errorf("disable twice: %d", code)
	}
	if code, _ := se.req(t, "POST", "/api/v1/auth/2fa/recovery/regenerate", map[string]any{"code": "123456"}); code != 409 {
		t.Errorf("regenerate when not enabled: %d", code)
	}
	// nothing sensitive in the audit log
	raw, _ := json.Marshal(se.audit(t, ""))
	if strings.Contains(string(raw), mt) || strings.Contains(string(raw), rc[0].(string)) {
		t.Error("audit leaks mfa token or recovery code")
	}
}

func TestSessionsEndpoints(t *testing.T) {
	se := newSiteEnv(t)
	other := loginTok(t, se.app)
	_, out := se.req(t, "GET", "/api/v1/security/sessions", nil)
	l := out["data"].([]any)
	if len(l) != 2 {
		t.Fatalf("%v", l)
	}
	var cur, oth float64
	for _, x := range l {
		m := x.(map[string]any)
		if m["current"] == true {
			cur = m["id"].(float64)
		} else {
			oth = m["id"].(float64)
		}
	}
	if cur == 0 || oth == 0 {
		t.Fatalf("%v", l)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/security/sessions/"+itoa(oth), nil); code != 200 {
		t.Errorf("revoke: %d", code)
	}
	if res, _ := do(t, se.app, "GET", "/api/v1/auth/me", "", other, false); res.StatusCode != 401 {
		t.Errorf("revoked session still valid: %d", res.StatusCode)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/security/sessions/"+itoa(oth), nil); code != 404 {
		t.Errorf("revoke twice: %d", code)
	}
}

func TestFail2banAndFirewallEndpoints(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionSecurityFail2ban:
			return rpc.Fail2banResult{Installed: true, Running: true, Jails: []rpc.Jail{{Name: "sshd", CurrentlyBanned: 2, BannedIPs: []string{"1.2.3.4"}}}}, true
		case rpc.ActionSecurityFirewall:
			return rpc.FirewallResult{Backends: []rpc.FirewallBackend{{Name: "nftables", Installed: true, Active: true, Ports: []string{"22/tcp"}}}}, true
		}
		return nil, false
	}
	_, out := se.req(t, "GET", "/api/v1/security/fail2ban", nil)
	j := out["data"].(map[string]any)["jails"].([]any)
	if len(j) != 1 || j[0].(map[string]any)["currently_banned"] != 2.0 {
		t.Errorf("%v", out)
	}
	_, out = se.req(t, "GET", "/api/v1/security/firewall", nil)
	if b := out["data"].(map[string]any)["backends"].([]any); len(b) != 1 || b[0].(map[string]any)["name"] != "nftables" {
		t.Errorf("%v", out)
	}
	se.h.fail = map[string]error{rpc.ActionSecurityFail2ban: io.ErrUnexpectedEOF}
	if code, _ := se.req(t, "GET", "/api/v1/security/fail2ban", nil); code != 502 {
		t.Errorf("helper failure: %d", code)
	}
}

type http_cookie = http.Cookie

func b32decode(s string) ([]byte, error) {
	return base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
}

func TestPasskeyFlow(t *testing.T) {
	se := newSiteEnv(t)

	// Initially empty
	code, out := se.req(t, "GET", "/api/v1/auth/passkeys", nil)
	if code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("initial list: %d %v", code, out)
	}

	// Begin registration
	code, out = se.req(t, "POST", "/api/v1/auth/passkeys/register/begin", nil)
	if code != 200 {
		t.Fatalf("register begin: %d %v", code, out)
	}
	regData := out["data"].(map[string]any)
	ctok := regData["challenge_token"].(string)
	opts := regData["options"].(map[string]any)
	challenge := opts["challenge"].(string)
	rpID := opts["rp"].(map[string]any)["id"].(string)
	origin := "http://" + rpID

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credID := []byte("server-test-cred-1")

	// Construct COSE OKP Ed25519 key CBOR: {1: 1, 3: -8, -1: 6, -2: pub}
	cborBytes := func(b []byte) []byte {
		var hdr []byte
		if len(b) < 24 {
			hdr = []byte{0x40 | byte(len(b))}
		} else {
			hdr = []byte{0x58, byte(len(b))}
		}
		return append(hdr, b...)
	}
	cborText := func(s string) []byte {
		return append([]byte{0x60 | byte(len(s))}, s...)
	}
	coseKey := []byte{0xa4} // map(4)
	coseKey = append(coseKey, 0x01, 0x01)
	coseKey = append(coseKey, 0x03, 0x27) // -8 = -1 - 7
	coseKey = append(coseKey, 0x20, 0x06) // -1 = -1 - 0
	coseKey = append(coseKey, 0x21)       // -2 = -1 - 1
	coseKey = append(coseKey, cborBytes(pub)...)

	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x41) // UP | AT
	authData = append(authData, 0, 0, 0, 0)
	authData = append(authData, make([]byte, 16)...)
	var cidLen [2]byte
	binary.BigEndian.PutUint16(cidLen[:], uint16(len(credID)))
	authData = append(authData, cidLen[:]...)
	authData = append(authData, credID...)
	authData = append(authData, coseKey...)

	attObj := []byte{0xa2} // map(2)
	attObj = append(attObj, cborText("fmt")...)
	attObj = append(attObj, cborText("none")...)
	attObj = append(attObj, cborText("authData")...)
	attObj = append(attObj, cborBytes(authData)...)

	cdCreate, _ := json.Marshal(map[string]any{
		"type":      "webauthn.create",
		"challenge": challenge,
		"origin":    origin,
	})
	credPayload := map[string]any{
		"id":    base64.RawURLEncoding.EncodeToString(credID),
		"rawId": base64.RawURLEncoding.EncodeToString(credID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(cdCreate),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
			"transports":        []string{"internal"},
		},
	}

	code, out = se.req(t, "POST", "/api/v1/auth/passkeys/register/finish", map[string]any{
		"challenge_token": ctok,
		"name":            "Laptop Key",
		"credential":      credPayload,
	})
	if code != 200 {
		t.Fatalf("register finish: %d %v", code, out)
	}
	pkID := out["data"].(map[string]any)["id"].(float64)

	// /auth/me reflects passkey_count == 1
	code, out = se.req(t, "GET", "/api/v1/auth/me", nil)
	if code != 200 || out["data"].(map[string]any)["passkey_count"] != 1.0 {
		t.Fatalf("me: %d %v", code, out)
	}

	// Login now requires MFA with passkey method
	res, out := do(t, se.app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true)
	if res.StatusCode != 200 {
		t.Fatalf("login: %d %v", res.StatusCode, out)
	}
	ld := out["data"].(map[string]any)
	if ld["mfa_required"] != true {
		t.Fatalf("expected mfa_required: %v", ld)
	}
	methods := ld["mfa_methods"].([]any)
	if len(methods) != 1 || methods[0] != "passkey" {
		t.Fatalf("mfa_methods: %v", methods)
	}
	mt := ld["mfa_token"].(string)

	// Begin passkey login
	bBody, _ := json.Marshal(map[string]any{"mfa_token": mt})
	res, out = do(t, se.app, "POST", "/api/v1/auth/login/passkey/begin", string(bBody), "", true)
	if res.StatusCode != 200 {
		t.Fatalf("login passkey begin: %d %v", res.StatusCode, out)
	}
	lData := out["data"].(map[string]any)
	lctok := lData["challenge_token"].(string)
	lChal := lData["options"].(map[string]any)["challenge"].(string)

	cdGet, _ := json.Marshal(map[string]any{
		"type":      "webauthn.get",
		"challenge": lChal,
		"origin":    origin,
	})
	var getAuthData []byte
	getAuthData = append(getAuthData, rpHash[:]...)
	getAuthData = append(getAuthData, 0x01, 0, 0, 0, 1) // UP, signCount=1
	cdHash := sha256.Sum256(cdGet)
	sig := ed25519.Sign(priv, append(append([]byte{}, getAuthData...), cdHash[:]...))

	finishBody, _ := json.Marshal(map[string]any{
		"mfa_token":       mt,
		"challenge_token": lctok,
		"credential": map[string]any{
			"id":    base64.RawURLEncoding.EncodeToString(credID),
			"rawId": base64.RawURLEncoding.EncodeToString(credID),
			"type":  "public-key",
			"response": map[string]any{
				"clientDataJSON":    base64.RawURLEncoding.EncodeToString(cdGet),
				"authenticatorData": base64.RawURLEncoding.EncodeToString(getAuthData),
				"signature":         base64.RawURLEncoding.EncodeToString(sig),
			},
		},
	})
	res, out = do(t, se.app, "POST", "/api/v1/auth/login/passkey/finish", string(finishBody), "", true)
	if res.StatusCode != 200 || len(res.Cookies()) == 0 || res.Cookies()[0].Name != "lemp_session" {
		t.Fatalf("login passkey finish: %d %v cookies=%v", res.StatusCode, out, res.Cookies())
	}

	// Delete passkey
	if code, _ := se.req(t, "DELETE", "/api/v1/auth/passkeys/"+itoa(pkID), nil); code != 200 {
		t.Errorf("delete passkey: %d", code)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/auth/passkeys/"+itoa(pkID), nil); code != 404 {
		t.Errorf("delete passkey twice: %d", code)
	}

	// Plain login works again
	if res, _ := do(t, se.app, "POST", "/api/v1/auth/login", `{"username":"bob","password":"secret-password"}`, "", true); res.StatusCode != 200 || len(res.Cookies()) == 0 {
		t.Errorf("plain login after delete: %d", res.StatusCode)
	}
}
