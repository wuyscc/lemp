package monitoring

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/secrets"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

type stubHelper struct{}

func (stubHelper) Call(context.Context, string, any, any) error { return nil }

type stubNotifier struct {
	mu       sync.Mutex
	events   []Event
	channels int
}

func (s *stubNotifier) Notify(_ context.Context, ev Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return true
}

func (s *stubNotifier) EnabledCount() (int, error) {
	return s.channels, nil
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func resp(code int) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("remote text SECRET")), Header: http.Header{}}
}

type hook struct {
	mu     sync.Mutex
	bodies []map[string]string
	hdrs   []http.Header
	code   int
}

func (h *hook) rt() rtFunc {
	return func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]string
		json.Unmarshal(raw, &b)
		h.mu.Lock()
		h.bodies, h.hdrs = append(h.bodies, b), append(h.hdrs, r.Header)
		code := h.code
		h.mu.Unlock()
		if code == 0 {
			code = 200
		}
		return resp(code), nil
	}
}

func (h *hook) events() (out []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, b := range h.bodies {
		out = append(out, b["event"]+" "+b["check"])
	}
	return
}

type scriptedMonHelper struct {
	fail  map[string]error
	svc   map[string]string
	phps  []rpc.PHPVersionInfo
	certs []rpc.CertInfo
	nft   hostsecurity.NFTStatus
	clam  hostsecurity.ClamAVStatus
}

func decodeOut(res, out any) error {
	if out == nil {
		return nil
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (h *scriptedMonHelper) Call(_ context.Context, action string, args any, out any) error {
	if err := h.fail[action]; err != nil {
		return err
	}
	switch action {
	case rpc.ActionSvcList:
		units := rpc.Services(h.phps, state.DB{})
		svcs := make([]rpc.Service, 0, len(units)+1)
		for _, u := range units {
			st := h.svc[u.Unit]
			if st == "" {
				st = "active"
			}
			svcs = append(svcs, rpc.Service{UnitInfo: u, Status: st})
		}
		svcs = append(svcs, rpc.Service{UnitInfo: rpc.UnitInfo{Unit: "ssh.service", Name: "OpenSSH", Kind: "ssh"}, Status: "failed", ReadOnly: true})
		return decodeOut(svcs, out)
	case rpc.ActionCertList:
		return decodeOut(rpc.CertListResult{Certs: h.certs}, out)
	case rpc.ActionSecurityNFT:
		return decodeOut(h.nft, out)
	case rpc.ActionClamAV:
		return decodeOut(h.clam, out)
	}
	return nil
}

type monTestEnv struct {
	db     *sql.DB
	sealer *secrets.Sealer
	ntf    *Notifier
	mon    *Monitor
	h      *scriptedMonHelper
	hook   *hook
	clock  time.Time
	diskPC int
}

func newMonTestEnv(t *testing.T, withChannel bool) *monTestEnv {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sealer := &secrets.Sealer{Path: filepath.Join(dir, "backup.key")}
	clock := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	env := &monTestEnv{
		db:     db,
		sealer: sealer,
		h:      &scriptedMonHelper{svc: map[string]string{}},
		hook:   &hook{},
		clock:  clock,
		diskPC: 10,
	}
	now := func() time.Time { return env.clock }
	env.ntf = NewNotifier(db, sealer, now)
	env.ntf.SetHTTPTransport(env.hook.rt())
	env.mon = NewMonitorWith(db, rpc.NewClientWithCaller(env.h), &state.Env{}, env.ntf, MonitorOptions{
		Now:  now,
		Disk: func() (uint64, uint64, error) { return 100, uint64(100 - env.diskPC), nil },
	})
	if withChannel {
		if _, err := env.ntf.CreateChannel(ChannelInput{
			Name:    "hook",
			Type:    channelWebhook,
			Config:  ChannelConfig{AllowInsecure: true},
			Secrets: ChannelSecrets{URL: "http://127.0.0.1:9/hook"},
		}); err != nil {
			t.Fatalf("CreateChannel: %v", err)
		}
	}
	return env
}

func (e *monTestEnv) pass(t *testing.T) {
	t.Helper()
	e.clock = e.clock.Add(time.Minute)
	e.mon.RunOnce(context.Background())
}

func (e *monTestEnv) state(t *testing.T, key string) (status, errTok string) {
	t.Helper()
	err := e.db.QueryRow(`SELECT status, last_error FROM check_state WHERE key = ?`, key).Scan(&status, &errTok)
	if err != nil {
		t.Fatalf("state %s: %v", key, err)
	}
	return
}

func (e *monTestEnv) addSite(t *testing.T, domain string, ssl bool, path string) {
	t.Helper()
	_, err := e.db.Exec(`INSERT INTO sites (domain, status, root, ssl, monitor, monitor_path, pm, max_children, created_at, updated_at) VALUES (?, 'active', 'public', ?, 1, ?, 'ondemand', 5, 0, 0)`, domain, ssl, path)
	if err != nil {
		t.Fatal(err)
	}
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func requireMonErrKind(t *testing.T, err error, kind ErrorKind, code string) *Error {
	t.Helper()
	var me *Error
	if !errors.As(err, &me) {
		t.Fatalf("expected *monitoring.Error, got %T: %v", err, err)
	}
	if me.Kind != kind || (code != "" && me.Code != code) {
		t.Fatalf("got kind=%v code=%q (%v), want kind=%v code=%q", me.Kind, me.Code, me, kind, code)
	}
	return me
}

func TestNotifyLegacyFallback(t *testing.T) {
	e := newMonTestEnv(t, false)
	sealed, err := e.sealer.Seal([]byte(`{"password":"legacy-smtp-pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.ntf.openSecrets(&Channel{secret: sealed})
	if err != nil || got.Password != "legacy-smtp-pw" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestMonitorGlobalRateLimit(t *testing.T) {
	e := newMonTestEnv(t, false)
	stub := &stubNotifier{}
	mon := NewMonitor(e.db, rpc.NewClientWithCaller(stubHelper{}), &state.Env{}, stub, func() time.Time { return e.clock })

	for i := 0; i < globalAlertLimit+5; i++ {
		mon.deliver(context.Background(), Event{Event: "opened", Key: "x", Status: "failing", Message: "m", TS: e.clock})
	}
	if n := len(stub.events); n != globalAlertLimit {
		t.Fatalf("sent %d", n)
	}
	e.clock = e.clock.Add(61 * time.Minute)
	if !mon.deliver(context.Background(), Event{Event: "opened", Key: "x", Message: "m", TS: e.clock}) {
		t.Fatal("window did not reset")
	}
}

func TestMonitorHysteresisAndRecovery(t *testing.T) {
	e := newMonTestEnv(t, true)
	e.h.svc["nginx"] = "failed"
	e.pass(t)
	if s, _ := e.state(t, "service:nginx"); s != "ok" || len(e.hook.events()) != 0 {
		t.Fatalf("one failure must not alert: %s %v", s, e.hook.events())
	}
	e.pass(t)
	if s, errTok := e.state(t, "service:nginx"); s != "failing" || errTok != "failed" {
		t.Fatalf("state %s %s", s, errTok)
	}
	eq(t, e.hook.events(), []string{"opened service:nginx"})
	e.pass(t) // still failing: no storm
	e.pass(t)
	eq(t, e.hook.events(), []string{"opened service:nginx"})
	e.h.svc["nginx"] = "active"
	e.pass(t)
	eq(t, e.hook.events(), []string{"opened service:nginx", "resolved service:nginx"})
	if m := e.hook.bodies[0]["message"]; m != "Service nginx is down" {
		t.Errorf("message %q", m)
	}
	st, err := e.mon.Status()
	if err != nil || len(st.Open) != 0 || len(st.Recent) != 1 || st.Channels != 1 {
		t.Fatalf("status %+v err=%v", st, err)
	}
}

func TestMonitorCooldownSuppressesFlapAlerts(t *testing.T) {
	e := newMonTestEnv(t, true)
	flip := func(state string, passes int) {
		e.h.svc["nginx"] = state
		for i := 0; i < passes; i++ {
			e.pass(t)
		}
	}
	flip("failed", 2)
	flip("active", 1)
	flip("failed", 2) // reopens within the cooldown hour: incident, no alert
	flip("active", 1) // and no lone recovery notice
	eq(t, e.hook.events(), []string{"opened service:nginx", "resolved service:nginx"})
	var n int
	e.db.QueryRow(`SELECT COUNT(*) FROM incidents WHERE key = 'service:nginx'`).Scan(&n)
	if n != 2 {
		t.Errorf("incidents %d", n)
	}
	e.clock = e.clock.Add(2 * time.Hour)
	flip("failed", 2)
	if len(e.hook.events()) != 3 {
		t.Errorf("after cooldown: %v", e.hook.events())
	}
}

func TestMonitorHelperUnreachable(t *testing.T) {
	e := newMonTestEnv(t, true)
	e.h.fail = map[string]error{rpc.ActionCertList: errors.New("dial unix: no such file")}
	e.pass(t)
	if s, _ := e.state(t, "service:nginx"); s != "unknown" {
		t.Fatalf("service state %s", s)
	}
	if s, _ := e.state(t, "helper"); s != "ok" || len(e.hook.events()) != 0 {
		t.Fatalf("a single failure is only unknown: %s %v", s, e.hook.events())
	}
	e.pass(t)
	eq(t, e.hook.events(), []string{"opened helper"})
	if s, errTok := e.state(t, "helper"); s != "failing" || errTok != "unreachable" {
		t.Fatalf("%s %s", s, errTok)
	}
	if s, _ := e.state(t, "service:nginx"); s != "unknown" { // no service alerts while blind
		t.Fatalf("service state %s", s)
	}
	e.h.fail = nil
	e.pass(t)
	eq(t, e.hook.events(), []string{"opened helper", "resolved helper"})
	if s, _ := e.state(t, "service:nginx"); s != "ok" {
		t.Fatalf("service state %s", s)
	}
}

func TestMonitorHelperErrorIsNotUnreachable(t *testing.T) {
	e := newMonTestEnv(t, true)
	e.h.fail = map[string]error{rpc.ActionSvcList: &rpc.Error{Code: "exec_failed", Message: "secret path /etc/x"}}
	e.pass(t)
	e.pass(t)
	if s, _ := e.state(t, "helper"); s != "ok" {
		t.Fatalf("helper %s", s)
	}
	if s, _ := e.state(t, "service:nginx"); s != "unknown" || len(e.hook.events()) != 0 {
		t.Fatalf("%s %v", s, e.hook.events())
	}
}

func TestMonitorDiskAndCerts(t *testing.T) {
	e := newMonTestEnv(t, true)
	e.diskPC = 90
	e.h.certs = []rpc.CertInfo{
		{Domain: "a.example.com", NotAfter: e.clock.Add(5 * 24 * time.Hour)},
		{Domain: "b.example.com", NotAfter: e.clock.Add(90 * 24 * time.Hour)},
	}
	e.pass(t)
	e.pass(t)
	eq(t, e.hook.events(), []string{"opened disk", "opened cert:a.example.com"})
	if s, _ := e.state(t, "cert:b.example.com"); s != "ok" {
		t.Errorf("b %s", s)
	}
	if _, err := e.mon.UpdateSettings(Settings{
		Enabled:         true,
		IntervalSeconds: 60,
		Failures:        2,
		DiskPercent:     95,
		CertDays:        3,
		CooldownMinutes: 60,
	}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	e.pass(t)
	eq(t, e.hook.events(), []string{"opened disk", "opened cert:a.example.com", "resolved disk", "resolved cert:a.example.com"})
	// a certificate that disappears drops its state without a notice
	e.h.certs = e.h.certs[:1]
	e.pass(t)
	var n int
	e.db.QueryRow(`SELECT COUNT(*) FROM check_state WHERE key = 'cert:b.example.com'`).Scan(&n)
	if n != 0 || len(e.hook.events()) != 4 {
		t.Errorf("pruned %d, events %v", n, e.hook.events())
	}
}

func TestMonitorSiteProbe(t *testing.T) {
	e := newMonTestEnv(t, true)
	e.addSite(t, "up.example.com", true, "/health?x=1")
	if _, err := e.db.Exec(`UPDATE sites SET https_port = 10443 WHERE domain = 'up.example.com'`); err != nil {
		t.Fatal(err)
	}
	e.addSite(t, "five.example.com", false, "/")
	e.addSite(t, "tls.example.com", true, "/")
	e.addSite(t, "slow.example.com", true, "/")
	e.addSite(t, "away.example.com", true, "/")
	e.addSite(t, "loop.example.com", false, "/")
	e.db.Exec(`INSERT INTO sites (domain, status, root, monitor, pm, max_children, created_at, updated_at) VALUES ('off.example.com', 'active', 'p', 0, 'ondemand', 5, 0, 0)`)
	var mu sync.Mutex
	var seen []string
	e.mon = NewMonitorWith(e.db, rpc.NewClientWithCaller(e.h), &state.Env{}, e.ntf, MonitorOptions{
		Now:  func() time.Time { return e.clock },
		Disk: func() (uint64, uint64, error) { return 100, uint64(100 - e.diskPC), nil },
		ProbeTransport: rtFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			seen = append(seen, r.Method+" "+r.URL.String())
			mu.Unlock()
			switch r.URL.Hostname() {
			case "five.example.com":
				return resp(503), nil
			case "tls.example.com":
				return nil, errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")
			case "slow.example.com":
				return nil, context.DeadlineExceeded
			case "away.example.com":
				h := resp(302)
				h.Header.Set("Location", "http://169.254.169.254/latest")
				return h, nil
			case "loop.example.com":
				h := resp(301)
				h.Header.Set("Location", "/again")
				return h, nil
			}
			return resp(404), nil // below 500 is up
		}),
	})
	e.pass(t)
	e.pass(t)
	for k, want := range map[string][2]string{
		"site:up.example.com":   {"ok", ""},
		"site:away.example.com": {"ok", ""}, // an off-host redirect is not followed
		"site:five.example.com": {"failing", "status_5xx"},
		"site:tls.example.com":  {"failing", "tls_error"},
		"site:slow.example.com": {"failing", "timeout"},
		"site:loop.example.com": {"failing", "too_many_redirects"},
	} {
		if s, errTok := e.state(t, k); s != want[0] || errTok != want[1] {
			t.Errorf("%s: %s %s", k, s, errTok)
		}
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, "GET https://up.example.com:10443/health?x=1") || strings.Contains(joined, "169.254") || strings.Contains(joined, "off.example.com") {
		t.Errorf("requests:\n%s", joined)
	}
	for _, b := range e.hook.bodies {
		if strings.Contains(b["message"], "SECRET") || strings.Contains(b["message"], "x509") {
			t.Errorf("remote text leaked: %v", b)
		}
	}
	if len(e.hook.events()) != 4 {
		t.Errorf("events %v", e.hook.events())
	}
	// turning the probe off drops the check
	e.db.Exec(`UPDATE sites SET monitor = 0 WHERE domain = 'five.example.com'`)
	e.pass(t)
	var n int
	e.db.QueryRow(`SELECT COUNT(*) FROM check_state WHERE key = 'site:five.example.com'`).Scan(&n)
	if n != 0 {
		t.Error("state kept for unmonitored site")
	}
}

func TestMonitorSchedulerRuns(t *testing.T) {
	e := newMonTestEnv(t, true)
	var passes atomic.Int32
	var clk atomic.Int64
	clk.Store(e.clock.Unix())
	mon := NewMonitorWith(e.db, rpc.NewClientWithCaller(e.h), &state.Env{}, e.ntf, MonitorOptions{
		Now:  func() time.Time { return time.Unix(clk.Load(), 0) },
		Disk: func() (uint64, uint64, error) { passes.Add(1); return 100, 90, nil },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { mon.RunScheduler(ctx, time.Millisecond); close(done) }()
	waitFor := func(n int32) {
		t.Helper()
		for i := 0; i < 2000 && passes.Load() < n; i++ {
			time.Sleep(time.Millisecond)
		}
		if passes.Load() < n {
			t.Fatalf("passes %d, want %d", passes.Load(), n)
		}
	}
	waitFor(1)
	time.Sleep(20 * time.Millisecond)
	if passes.Load() != 1 {
		t.Fatalf("ran again before the interval: %d", passes.Load())
	}
	clk.Add(61)
	waitFor(2)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func TestMonitorDisabledSkipsPasses(t *testing.T) {
	e := newMonTestEnv(t, true)
	e.db.Exec(`UPDATE monitoring_settings SET enabled = 0`)
	var passes atomic.Int32
	mon := NewMonitorWith(e.db, rpc.NewClientWithCaller(e.h), &state.Env{}, e.ntf, MonitorOptions{
		Now:  func() time.Time { return e.clock },
		Disk: func() (uint64, uint64, error) { passes.Add(1); return 100, 90, nil },
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	mon.RunScheduler(ctx, time.Millisecond)
	if passes.Load() != 0 {
		t.Fatal("ran while disabled")
	}
}

func TestMonitorWithStubAlertNotifier(t *testing.T) {
	e := newMonTestEnv(t, false)
	stub := &stubNotifier{channels: 2}
	mon := NewMonitorWith(e.db, rpc.NewClientWithCaller(e.h), &state.Env{}, stub, MonitorOptions{
		Now:  func() time.Time { return e.clock },
		Disk: func() (uint64, uint64, error) { return 100, 5, nil }, // 95% > 85%
	})

	mon.RunOnce(context.Background())
	e.clock = e.clock.Add(time.Minute)
	mon.RunOnce(context.Background())

	if len(stub.events) != 1 || stub.events[0].Event != "opened" || stub.events[0].Key != "disk" {
		t.Fatalf("unexpected stub events: %+v", stub.events)
	}
	if st, err := mon.Status(); err != nil || st.Channels != 2 {
		t.Fatalf("status channels=%d err=%v", st.Channels, err)
	}
}

func TestChannelCRUDNeverReturnsSecrets(t *testing.T) {
	e := newMonTestEnv(t, false)
	const u = "https://hooks.example.com/services/TOP-SECRET-PATH"
	ch, err := e.ntf.CreateChannel(ChannelInput{
		Name:    "webhook-chan",
		Type:    channelWebhook,
		Secrets: ChannelSecrets{URL: u, SigningSecret: "sign-me-123"},
	})
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	if !ch.SecretsSet["url"] || !ch.SecretsSet["signing_secret"] || ch.SecretsSet["bot_token"] {
		t.Errorf("secrets_set %+v", ch.SecretsSet)
	}
	// update keeps the stored secrets when left empty
	f := false
	upd, err := e.ntf.UpdateChannel(ch.ID, ChannelInput{
		Name:    "webhook-chan",
		Type:    channelWebhook,
		Enabled: &f,
	})
	if err != nil || upd.Enabled || !upd.SecretsSet["url"] {
		t.Fatalf("UpdateChannel: %+v %v", upd, err)
	}
	list, err := e.ntf.ListChannels()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListChannels: %v", err)
	}
	if raw, _ := json.Marshal(list); strings.Contains(string(raw), "TOP-SECRET") || strings.Contains(string(raw), "sign-me") {
		t.Errorf("secret in list: %s", raw)
	}
	// the database holds it sealed
	var blob []byte
	e.db.QueryRow(`SELECT secret FROM notification_channels`).Scan(&blob)
	var cfg string
	e.db.QueryRow(`SELECT config FROM notification_channels`).Scan(&cfg)
	if len(blob) == 0 || strings.Contains(string(blob)+cfg, "TOP-SECRET") {
		t.Error("secret stored in the clear")
	}
	// duplicate name
	_, err = e.ntf.CreateChannel(ChannelInput{
		Name:    "webhook-chan",
		Type:    channelWebhook,
		Secrets: ChannelSecrets{URL: u},
	})
	requireMonErrKind(t, err, KindValidation, "validation_failed")

	if err := e.ntf.DeleteChannel(ch.ID); err != nil {
		t.Errorf("delete: %v", err)
	}
	requireMonErrKind(t, e.ntf.DeleteChannel(ch.ID), KindNotFound, "not_found")
}

func TestChannelValidation(t *testing.T) {
	e := newMonTestEnv(t, false)
	good := "123456:ABCdefGHIjklMNOpqrSTUvwxYZ_0123456789"
	cases := []struct {
		name  string
		in    ChannelInput
		field string
	}{
		{"http webhook", ChannelInput{Name: "c", Type: channelWebhook, Secrets: ChannelSecrets{URL: "http://hooks.example.com/x"}}, "secrets.url"},
		{"http localhost without flag", ChannelInput{Name: "c", Type: channelWebhook, Secrets: ChannelSecrets{URL: "http://127.0.0.1/x"}}, "secrets.url"},
		{"http non-local with flag", ChannelInput{Name: "c", Type: channelWebhook, Config: ChannelConfig{AllowInsecure: true}, Secrets: ChannelSecrets{URL: "http://10.0.0.5/x"}}, "secrets.url"},
		{"ftp", ChannelInput{Name: "c", Type: channelWebhook, Secrets: ChannelSecrets{URL: "ftp://x.example.com"}}, "secrets.url"},
		{"no url", ChannelInput{Name: "c", Type: channelWebhook}, "secrets.url"},
		{"userinfo", ChannelInput{Name: "c", Type: channelWebhook, Secrets: ChannelSecrets{URL: "https://u:p@x.example.com/"}}, "secrets.url"},
		{"bad token", ChannelInput{Name: "c", Type: channelTelegram, Config: ChannelConfig{ChatID: "123"}, Secrets: ChannelSecrets{BotToken: "nope"}}, "secrets.bot_token"},
		{"bad chat", ChannelInput{Name: "c", Type: channelTelegram, Config: ChannelConfig{ChatID: "a b"}, Secrets: ChannelSecrets{BotToken: good}}, "config.chat_id"},
		{"email host", ChannelInput{Name: "c", Type: channelEmail, Config: ChannelConfig{Host: "bad host", Port: 587, Security: "starttls", From: "a@example.com", To: "b@example.com"}}, "config.host"},
		{"email no security", ChannelInput{Name: "c", Type: channelEmail, Config: ChannelConfig{Host: "mail.example.com", Port: 587, From: "a@example.com", To: "b@example.com"}}, "config.security"},
		{"email to", ChannelInput{Name: "c", Type: channelEmail, Config: ChannelConfig{Host: "mail.example.com", Port: 587, Security: "tls", From: "a@example.com", To: "x\r\nBcc: y@example.com"}}, "config.to"},
		{"email user without password", ChannelInput{Name: "c", Type: channelEmail, Config: ChannelConfig{Host: "mail.example.com", Port: 587, Security: "tls", From: "a@example.com", To: "b@example.com", Username: "u"}}, "secrets.password"},
	}
	for _, c := range cases {
		_, err := e.ntf.CreateChannel(c.in)
		me := requireMonErrKind(t, err, KindValidation, "validation_failed")
		if len(me.Fields) == 0 || me.Fields[0].Field != c.field {
			t.Errorf("%s: got fields %+v, want %s", c.name, me.Fields, c.field)
		}
	}
	if _, err := e.ntf.CreateChannel(ChannelInput{
		Name:    "local",
		Type:    channelWebhook,
		Config:  ChannelConfig{AllowInsecure: true},
		Secrets: ChannelSecrets{URL: "http://localhost:8080/x"},
	}); err != nil {
		t.Errorf("localhost with flag: %v", err)
	}
}

func TestWebhookTestSendsSignedJSON(t *testing.T) {
	e := newMonTestEnv(t, false)
	ch, err := e.ntf.CreateChannel(ChannelInput{
		Name:    "hook",
		Type:    channelWebhook,
		Config:  ChannelConfig{AllowInsecure: true},
		Secrets: ChannelSecrets{URL: "http://127.0.0.1:9/h", SigningSecret: "s3cret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.ntf.TestChannel(context.Background(), ch.ID)
	if err != nil || !res.OK || res.Error != "" {
		t.Fatalf("%+v %v", res, err)
	}
	if len(e.hook.bodies) != 1 {
		t.Fatalf("%d requests", len(e.hook.bodies))
	}
	b := e.hook.bodies[0]
	if b["event"] != "test" || b["status"] != "ok" || b["message"] == "" || b["ts"] != "2026-03-10T12:00:00Z" || b["check"] == "" {
		t.Errorf("body %v", b)
	}
	mac := hmac.New(sha256.New, []byte("s3cret"))
	raw := fmt.Sprintf(`{"check":%q,"event":"test","message":%q,"status":"ok","ts":%q}`, b["check"], b["message"], b["ts"])
	mac.Write([]byte(raw))
	if got := e.hook.hdrs[0].Get("X-Signature-256"); got != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Errorf("signature %q", got)
	}
}

func TestChannelTestErrorsAreTokensOnly(t *testing.T) {
	e := newMonTestEnv(t, false)
	e.hook.code = 500
	ch, err := e.ntf.CreateChannel(ChannelInput{
		Name:    "hook",
		Type:    channelWebhook,
		Secrets: ChannelSecrets{URL: "https://hooks.example.com/TOKEN-IN-URL"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.ntf.TestChannel(context.Background(), ch.ID)
	if err != nil || res.OK || res.Error != "http_5xx" {
		t.Fatalf("%+v %v", res, err)
	}
	e.ntf.SetHTTPTransport(rtFunc(func(r *http.Request) (*http.Response, error) { return nil, fmt.Errorf("dial %s: refused", r.URL) }))
	if res, _ = e.ntf.TestChannel(context.Background(), ch.ID); res.Error != "request_failed" {
		t.Errorf("%+v", res)
	}
	var hits int
	e.ntf.SetHTTPTransport(rtFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		x := resp(302)
		x.Header.Set("Location", "https://evil.example.org/")
		return x, nil
	}))
	if res, _ = e.ntf.TestChannel(context.Background(), ch.ID); res.Error != "http_3xx" || hits != 1 {
		t.Errorf("%+v hits %d", res, hits)
	}
}

func TestTelegramTest(t *testing.T) {
	e := newMonTestEnv(t, false)
	const tok = "123456:ABCdefGHIjklMNOpqrSTUvwxYZ_0123456789"
	var gotURL string
	var gotBody map[string]string
	h := &hook{}
	e.ntf.SetHTTPTransport(rtFunc(func(r *http.Request) (*http.Response, error) {
		gotURL = r.URL.String()
		res, _ := h.rt()(r)
		gotBody = h.bodies[len(h.bodies)-1]
		return res, nil
	}))
	ch, err := e.ntf.CreateChannel(ChannelInput{
		Name:    "tg",
		Type:    channelTelegram,
		Config:  ChannelConfig{ChatID: "-100123"},
		Secrets: ChannelSecrets{BotToken: tok},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.ntf.TestChannel(context.Background(), ch.ID)
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if gotURL != "https://api.telegram.org/bot"+tok+"/sendMessage" || gotBody["chat_id"] != "-100123" || !strings.Contains(gotBody["text"], "Test") {
		t.Errorf("%s %v", gotURL, gotBody)
	}
}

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
			e := newMonTestEnv(t, false)
			f, roots := newFakeSMTP(t, mode)
			e.ntf.SetHTTPTransport(nil)
			e.ntf.SetTLSConfig(roots)
			host, port := f.addr()
			sec := "tls"
			if mode == "starttls" {
				sec = "starttls"
			}
			ch, err := e.ntf.CreateChannel(ChannelInput{
				Name:    "smtp",
				Type:    channelEmail,
				Config:  ChannelConfig{Host: host, Port: port, Security: sec, Username: "mailer", From: "panel@example.com", To: "ops@example.com"},
				Secrets: ChannelSecrets{Password: "pw-123"},
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.ntf.TestChannel(context.Background(), ch.ID)
			if err != nil || !res.OK {
				t.Fatalf("%+v %v", res, err)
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
	e := newMonTestEnv(t, false)
	f, _ := newFakeSMTP(t, "implicit")
	host, port := f.addr()
	ch, err := e.ntf.CreateChannel(ChannelInput{
		Name:   "smtp",
		Type:   channelEmail,
		Config: ChannelConfig{Host: host, Port: port, Security: "tls", From: "a@example.com", To: "b@example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.ntf.TestChannel(context.Background(), ch.ID)
	if err != nil || res.OK || res.Error != "tls_failed" {
		t.Errorf("untrusted cert: %+v %v", res, err)
	}
	p, _ := newFakeSMTP(t, "plain")
	host, port = p.addr()
	e.ntf.SetTLSConfig(nil)
	if _, err := e.ntf.UpdateChannel(ch.ID, ChannelInput{
		Name:   "smtp",
		Type:   channelEmail,
		Config: ChannelConfig{Host: host, Port: port, Security: "starttls", From: "a@example.com", To: "b@example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	res, err = e.ntf.TestChannel(context.Background(), ch.ID)
	if err != nil || res.OK || res.Error != "tls_failed" {
		t.Errorf("no STARTTLS: %+v %v", res, err)
	}
}

func TestMonitorsNFTablesAndClamAVWhenEnabled(t *testing.T) {
	e := newMonTestEnv(t, false)
	checkByKey := func(key string) (CheckState, bool) {
		st, err := e.mon.Status()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range st.Checks {
			if c.Key == key {
				return c, true
			}
		}
		return CheckState{}, false
	}

	// Disabled / unmanaged: neither check appears.
	e.mon.RunOnce(context.Background())
	if _, ok := checkByKey("service:nftables"); ok {
		t.Fatal("unexpected nftables check when unmanaged")
	}
	if _, ok := checkByKey("service:clamav"); ok {
		t.Fatal("unexpected clamav check when not installed")
	}

	// Enabled & healthy: both appear as ok.
	e.h.nft = hostsecurity.NFTStatus{Installed: true, Managed: true, Blocked: false}
	e.h.clam = hostsecurity.ClamAVStatus{
		Installed: true,
		Feeds:     []hostsecurity.ClamAVFeed{{ID: "talos", Enabled: true, Status: "ok"}},
		Jobs:      []hostsecurity.ClamAVJob{{Kind: "scan", State: "completed"}},
	}
	e.mon.RunOnce(context.Background())
	if c, ok := checkByKey("service:nftables"); !ok || c.Status != "ok" {
		t.Fatalf("nftables check = %+v (ok=%v), want ok", c, ok)
	}
	if c, ok := checkByKey("service:clamav"); !ok || c.Status != "ok" {
		t.Fatalf("clamav check = %+v (ok=%v), want ok", c, ok)
	}

	// Failing states: blocked firewall and failed ClamAV feed (2 consecutive failures = failing).
	e.h.nft.Blocked = true
	e.h.clam.Feeds = []hostsecurity.ClamAVFeed{{ID: "interserver", Enabled: true, Status: "failed"}}
	e.mon.RunOnce(context.Background())
	e.mon.RunOnce(context.Background())
	if c, ok := checkByKey("service:nftables"); !ok || c.Status != "failing" || c.Error != "blocked" {
		t.Fatalf("blocked nftables check = %+v (ok=%v), want failing/blocked", c, ok)
	}
	if c, ok := checkByKey("service:clamav"); !ok || c.Status != "failing" || c.Error != "feed_failed" {
		t.Fatalf("failed clamav check = %+v (ok=%v), want failing/feed_failed", c, ok)
	}

	// Uninstalled / unmanaged again: checks are pruned from state.
	e.h.nft = hostsecurity.NFTStatus{}
	e.h.clam = hostsecurity.ClamAVStatus{}
	e.mon.RunOnce(context.Background())
	if _, ok := checkByKey("service:nftables"); ok {
		t.Fatal("expected nftables check to be pruned when unmanaged")
	}
	if _, ok := checkByKey("service:clamav"); ok {
		t.Fatal("expected clamav check to be pruned when uninstalled")
	}
}

func TestMonitorsPHPServiceCatalogueLifecycle(t *testing.T) {
	e := newMonTestEnv(t, false)
	checkByKey := func(key string) (CheckState, bool) {
		st, err := e.mon.Status()
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range st.Checks {
			if c.Key == key {
				return c, true
			}
		}
		return CheckState{}, false
	}

	// Initial pass with PHP 8.3 installed.
	e.h.phps = []rpc.PHPVersionInfo{{Version: "8.3", FPMService: "php8.3-fpm"}}
	e.pass(t)
	if c, ok := checkByKey("service:php8.3-fpm"); !ok || c.Status != "ok" {
		t.Fatalf("php8.3-fpm check = %+v (ok=%v), want ok", c, ok)
	}
	if _, ok := checkByKey("service:php8.4-fpm"); ok {
		t.Fatal("unexpected php8.4-fpm check before install")
	}

	// Install PHP 8.4 between passes: its check appears immediately.
	e.h.phps = []rpc.PHPVersionInfo{
		{Version: "8.3", FPMService: "php8.3-fpm"},
		{Version: "8.4", FPMService: "php8.4-fpm"},
	}
	e.pass(t)
	if c, ok := checkByKey("service:php8.4-fpm"); !ok || c.Status != "ok" {
		t.Fatalf("php8.4-fpm check = %+v (ok=%v), want ok", c, ok)
	}

	// Remove PHP 8.3 between passes: its stale check is pruned while 8.4 stays.
	e.h.phps = []rpc.PHPVersionInfo{{Version: "8.4", FPMService: "php8.4-fpm"}}
	e.pass(t)
	if _, ok := checkByKey("service:php8.3-fpm"); ok {
		t.Fatal("expected php8.3-fpm check to be pruned after removal")
	}
	if c, ok := checkByKey("service:php8.4-fpm"); !ok || c.Status != "ok" {
		t.Fatalf("php8.4-fpm check = %+v (ok=%v), want ok", c, ok)
	}
}
