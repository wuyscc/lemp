package server

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func chanBody(typ string, cfg, sec map[string]any) map[string]any {
	return map[string]any{"name": typ + "-chan", "type": typ, "config": cfg, "secrets": sec}
}

func TestChannelsRequireAuthAndSession(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/monitoring/status"}, {"GET", "/api/v1/monitoring/channels"}, {"POST", "/api/v1/monitoring/channels"},
		{"PUT", "/api/v1/monitoring/channels/1"}, {"DELETE", "/api/v1/monitoring/channels/1"}, {"POST", "/api/v1/monitoring/channels/1/test"},
		{"GET", "/api/v1/monitoring/settings"}, {"PUT", "/api/v1/monitoring/settings"}} {
		if res, _ := do(t, se.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	tok, _ := se.newToken(t, "write", 0)
	for _, r := range [][2]string{{"POST", "/api/v1/monitoring/channels"}, {"PUT", "/api/v1/monitoring/channels/1"},
		{"DELETE", "/api/v1/monitoring/channels/1"}, {"POST", "/api/v1/monitoring/channels/1/test"}} {
		code, out := se.bearerReq(t, tok, r[0], r[1], `{}`, false)
		if code != 403 || out["error"].(map[string]any)["code"] != "session_required" {
			t.Errorf("%v: %d %v", r, code, out)
		}
	}
	for _, p := range []string{"/api/v1/monitoring/status", "/api/v1/monitoring/channels", "/api/v1/monitoring/settings"} {
		if code, _ := se.bearerReq(t, tok, "GET", p, "", false); code != 200 {
			t.Errorf("token GET %s: %d", p, code)
		}
	}
}

func TestChannelCRUDNeverReturnsSecrets(t *testing.T) {
	se := newSiteEnv(t)
	const url = "https://hooks.example.com/services/TOP-SECRET-PATH"
	code, out := se.req(t, "POST", "/api/v1/monitoring/channels", chanBody("webhook", nil, map[string]any{"url": url, "signing_secret": "sign-me-123"}))
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	d := out["data"].(map[string]any)
	id := fmt.Sprint(int(d["id"].(float64)))
	set := d["secrets_set"].(map[string]any)
	if set["url"] != true || set["signing_secret"] != true || set["bot_token"] != nil {
		t.Errorf("secrets_set %v", set)
	}
	// update keeps the stored secrets when left empty
	upd := chanBody("webhook", nil, map[string]any{})
	upd["enabled"] = false
	if code, out = se.req(t, "PUT", "/api/v1/monitoring/channels/"+id, upd); code != 200 || out["data"].(map[string]any)["enabled"] != false {
		t.Fatalf("%d %v", code, out)
	}
	if out["data"].(map[string]any)["secrets_set"].(map[string]any)["url"] != true {
		t.Error("url lost on update")
	}
	for _, p := range []string{"/api/v1/monitoring/channels", "/api/v1/monitoring/channels/" + id} {
		res, _ := do(t, se.app, "GET", p, "", se.tok, false)
		raw, _ := io.ReadAll(res.Body)
		if res.StatusCode == 200 && (strings.Contains(string(raw), "TOP-SECRET") || strings.Contains(string(raw), "sign-me")) {
			t.Errorf("secret in %s: %s", p, raw)
		}
	}
	// the database holds it sealed
	var blob []byte
	se.mon.db.QueryRow(`SELECT secret FROM notification_channels`).Scan(&blob)
	var cfg string
	se.mon.db.QueryRow(`SELECT config FROM notification_channels`).Scan(&cfg)
	if len(blob) == 0 || strings.Contains(string(blob)+cfg, "TOP-SECRET") {
		t.Error("secret stored in the clear")
	}
	if code, _ := se.req(t, "POST", "/api/v1/monitoring/channels", chanBody("webhook", nil, map[string]any{"url": url})); code != 422 { // name taken
		t.Errorf("duplicate name: %d", code)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/monitoring/channels/"+id, nil); code != 200 {
		t.Errorf("delete %d", code)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/monitoring/channels/"+id, nil); code != 404 {
		t.Errorf("delete again %d", code)
	}
}

func TestChannelValidation(t *testing.T) {
	se := newSiteEnv(t)
	good := "123456:ABCdefGHIjklMNOpqrSTUvwxYZ_0123456789"
	cases := []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"http webhook", chanBody("webhook", nil, map[string]any{"url": "http://hooks.example.com/x"}), "secrets.url"},
		{"http localhost without flag", chanBody("webhook", nil, map[string]any{"url": "http://127.0.0.1/x"}), "secrets.url"},
		{"http non-local with flag", chanBody("webhook", map[string]any{"allow_insecure": true}, map[string]any{"url": "http://10.0.0.5/x"}), "secrets.url"},
		{"ftp", chanBody("webhook", nil, map[string]any{"url": "ftp://x.example.com"}), "secrets.url"},
		{"no url", chanBody("webhook", nil, map[string]any{}), "secrets.url"},
		{"userinfo", chanBody("webhook", nil, map[string]any{"url": "https://u:p@x.example.com/"}), "secrets.url"},
		{"bad token", chanBody("telegram", map[string]any{"chat_id": "123"}, map[string]any{"bot_token": "nope"}), "secrets.bot_token"},
		{"bad chat", chanBody("telegram", map[string]any{"chat_id": "a b"}, map[string]any{"bot_token": good}), "config.chat_id"},
		{"email host", chanBody("email", map[string]any{"host": "bad host", "port": 587, "security": "starttls", "from": "a@example.com", "to": "b@example.com"}, nil), "config.host"},
		{"email no security", chanBody("email", map[string]any{"host": "mail.example.com", "port": 587, "from": "a@example.com", "to": "b@example.com"}, nil), "config.security"},
		{"email plain", chanBody("email", map[string]any{"host": "mail.example.com", "port": 25, "security": "none", "from": "a@example.com", "to": "b@example.com"}, nil), "config.security"},
		{"email to", chanBody("email", map[string]any{"host": "mail.example.com", "port": 587, "security": "tls", "from": "a@example.com", "to": "x\r\nBcc: y@example.com"}, nil), "config.to"},
		{"email user without password", chanBody("email", map[string]any{"host": "mail.example.com", "port": 587, "security": "tls", "from": "a@example.com", "to": "b@example.com", "username": "u"}, nil), "secrets.password"},
	}
	for _, c := range cases {
		code, out := se.req(t, "POST", "/api/v1/monitoring/channels", c.body)
		_, _, fields := errOf(out)
		if code != 422 || fields[c.field] == "" {
			t.Errorf("%s: %d %v", c.name, code, out)
		}
	}
	ok := chanBody("webhook", map[string]any{"allow_insecure": true}, map[string]any{"url": "http://localhost:8080/x"})
	if code, out := se.req(t, "POST", "/api/v1/monitoring/channels", ok); code != 201 {
		t.Errorf("localhost with flag: %d %v", code, out)
	}
}

func (se *siteEnv) channelID(t *testing.T, body map[string]any) string {
	t.Helper()
	code, out := se.req(t, "POST", "/api/v1/monitoring/channels", body)
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	return fmt.Sprint(int(out["data"].(map[string]any)["id"].(float64)))
}

func TestWebhookTestSendsSignedJSON(t *testing.T) {
	se := newSiteEnv(t)
	h := &hook{}
	se.ntf.client = newNotifyClient(h.rt())
	id := se.channelID(t, chanBody("webhook", map[string]any{"allow_insecure": true}, map[string]any{"url": "http://127.0.0.1:9/h", "signing_secret": "s3cret"}))
	code, out := se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	if d := out["data"].(map[string]any); code != 200 || d["ok"] != true || d["error"] != "" {
		t.Fatalf("%d %v", code, out)
	}
	if len(h.bodies) != 1 {
		t.Fatalf("%d requests", len(h.bodies))
	}
	b := h.bodies[0]
	if b["event"] != "test" || b["status"] != "ok" || b["message"] == "" || b["ts"] != "2026-03-10T12:00:00Z" || b["check"] == "" {
		t.Errorf("body %v", b)
	}
	// the signature covers the exact body; recompute it from the same payload
	mac := hmac.New(sha256.New, []byte("s3cret"))
	raw := fmt.Sprintf(`{"check":%q,"event":"test","message":%q,"status":"ok","ts":%q}`, b["check"], b["message"], b["ts"])
	mac.Write([]byte(raw))
	if got := h.hdrs[0].Get("X-Signature-256"); got != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("signature %q", got)
	}
}

func TestChannelTestErrorsAreTokensOnly(t *testing.T) {
	se := newSiteEnv(t)
	h := &hook{code: 500}
	se.ntf.client = newNotifyClient(h.rt())
	id := se.channelID(t, chanBody("webhook", nil, map[string]any{"url": "https://hooks.example.com/TOKEN-IN-URL"}))
	code, out := se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	d := out["data"].(map[string]any)
	if code != 200 || d["ok"] != false || d["error"] != "http_5xx" {
		t.Fatalf("%d %v", code, out)
	}
	// a transport failure must not echo the URL either
	se.ntf.client = newNotifyClient(rtFunc(func(r *http.Request) (*http.Response, error) { return nil, fmt.Errorf("dial %s: refused", r.URL) }))
	_, out = se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	if d := out["data"].(map[string]any); d["error"] != "request_failed" {
		t.Errorf("%v", d)
	}
	// a redirect is never followed
	var hits int
	se.ntf.client = newNotifyClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		x := resp(302)
		x.Header.Set("Location", "https://evil.example.org/")
		return x, nil
	}))
	_, out = se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	if d := out["data"].(map[string]any); d["error"] != "http_3xx" || hits != 1 {
		t.Errorf("%v hits %d", d, hits)
	}
}

func TestTelegramTest(t *testing.T) {
	se := newSiteEnv(t)
	const tok = "123456:ABCdefGHIjklMNOpqrSTUvwxYZ_0123456789"
	var gotURL string
	var gotBody map[string]string
	h := &hook{}
	se.ntf.client = newNotifyClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		gotURL = r.URL.String()
		res, _ := h.rt()(r)
		gotBody = h.bodies[len(h.bodies)-1]
		return res, nil
	}))
	id := se.channelID(t, chanBody("telegram", map[string]any{"chat_id": "-100123"}, map[string]any{"bot_token": tok}))
	code, out := se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	if code != 200 || out["data"].(map[string]any)["ok"] != true {
		t.Fatalf("%d %v", code, out)
	}
	if gotURL != "https://api.telegram.org/bot"+tok+"/sendMessage" || gotBody["chat_id"] != "-100123" || !strings.Contains(gotBody["text"], "Test") {
		t.Errorf("%s %v", gotURL, gotBody)
	}
}

// fakeSMTP is a minimal SMTP server. tlsMode "implicit" wraps accepted connections,
// "starttls" offers and performs STARTTLS, "plain" offers nothing.
type fakeSMTP struct {
	ln   net.Listener
	mode string
	cfg  *tls.Config
	mu   sync.Mutex
	auth string
	from string
	rcpt string
	data string
}

func newFakeSMTP(t *testing.T, mode string) (*fakeSMTP, *tls.Config) {
	t.Helper()
	ts := httptest.NewUnstartedServer(nil)
	ts.StartTLS()
	t.Cleanup(ts.Close)
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, mode: mode, cfg: &tls.Config{Certificates: ts.TLS.Certificates}}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f, &tls.Config{RootCAs: pool}
}

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	if f.mode == "implicit" {
		c = tls.Server(c, f.cfg)
	}
	r := bufio.NewReader(c)
	say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		up := strings.ToUpper(line)
		f.mu.Lock()
		switch {
		case strings.HasPrefix(up, "EHLO"):
			say("250-fake")
			if f.mode == "starttls" {
				say("250-STARTTLS")
			}
			say("250 AUTH PLAIN")
		case up == "STARTTLS":
			say("220 go ahead")
			c = tls.Server(c, f.cfg)
			r = bufio.NewReader(c)
			say = func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
		case strings.HasPrefix(up, "AUTH PLAIN"):
			f.auth = line
			say("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			f.from = line
			say("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			f.rcpt = line
			say("250 ok")
		case up == "DATA":
			say("354 go")
			var sb strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				sb.WriteString(l)
			}
			f.data = sb.String()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			f.mu.Unlock()
			return
		default:
			say("250 ok")
		}
		f.mu.Unlock()
	}
}

func (f *fakeSMTP) addr() (string, int) {
	h, p, _ := net.SplitHostPort(f.ln.Addr().String())
	n, _ := strconv.Atoi(p)
	return h, n
}

func TestEmailTest(t *testing.T) {
	for _, mode := range []string{"implicit", "starttls"} {
		t.Run(mode, func(t *testing.T) {
			se := newSiteEnv(t)
			f, roots := newFakeSMTP(t, mode)
			se.ntf.client = newNotifyClient(nil)
			se.ntf.tlsConf = roots
			host, port := f.addr()
			sec := "tls"
			if mode == "starttls" {
				sec = "starttls"
			}
			id := se.channelID(t, chanBody("email", map[string]any{"host": host, "port": port, "security": sec, "username": "mailer",
				"from": "panel@example.com", "to": "ops@example.com"}, map[string]any{"password": "pw-123"}))
			code, out := se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
			if d := out["data"].(map[string]any); code != 200 || d["ok"] != true {
				t.Fatalf("%d %v", code, out)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !strings.Contains(f.from, "panel@example.com") || !strings.Contains(f.rcpt, "ops@example.com") || f.auth == "" ||
				!strings.Contains(f.data, "Subject: [meow panel] Test notification") {
				t.Errorf("from %q rcpt %q auth %q data %q", f.from, f.rcpt, f.auth, f.data)
			}
		})
	}
}

func TestEmailRefusesUnverifiedTLSAndMissingStartTLS(t *testing.T) {
	se := newSiteEnv(t)
	// default roots do not know the test CA: verification must fail, not be skipped
	f, _ := newFakeSMTP(t, "implicit")
	host, port := f.addr()
	id := se.channelID(t, chanBody("email", map[string]any{"host": host, "port": port, "security": "tls", "from": "a@example.com", "to": "b@example.com"}, nil))
	_, out := se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	if d := out["data"].(map[string]any); d["ok"] != false || d["error"] != "tls_failed" {
		t.Errorf("untrusted cert: %v", d)
	}
	p, _ := newFakeSMTP(t, "plain")
	host, port = p.addr()
	se.ntf.tlsConf = nil
	if code, out := se.req(t, "PUT", "/api/v1/monitoring/channels/"+id, chanBody("email", map[string]any{"host": host, "port": port, "security": "starttls", "from": "a@example.com", "to": "b@example.com"}, nil)); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	_, out = se.req(t, "POST", "/api/v1/monitoring/channels/"+id+"/test", nil)
	if d := out["data"].(map[string]any); d["ok"] != false || d["error"] != "tls_failed" {
		t.Errorf("no STARTTLS: %v", d)
	}
}

func TestNotifyLegacyFallback(t *testing.T) {
	se := newSiteEnv(t)
	sealed, err := se.ntf.sealer.Seal([]byte(`{"password":"legacy-smtp-pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := se.ntf.openSecrets(&Channel{secret: sealed})
	if err != nil || got.Password != "legacy-smtp-pw" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}
