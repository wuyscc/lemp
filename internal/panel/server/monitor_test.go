package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"meow/internal/panel/helper"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func resp(code int) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("remote text SECRET")), Header: http.Header{}}
}

// hook is a webhook receiver behind a fake transport.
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

// monEnv is a siteEnv whose monitor sends through hook and reads state from fakes.
type monEnv struct {
	*siteEnv
	hook   *hook
	svc    map[string]string // unit -> systemd state
	certs  []helper.CertInfo
	diskPC int
}

func newMonEnv(t *testing.T) *monEnv {
	t.Helper()
	me := &monEnv{siteEnv: newSiteEnv(t), hook: &hook{}, svc: map[string]string{}, diskPC: 10}
	me.ntf.client = newNotifyClient(me.hook.rt())
	me.mon.disk = func() (uint64, uint64, error) { return 100, uint64(100 - me.diskPC), nil }
	me.h.on = func(action string, args any) (any, bool) {
		switch action {
		case helper.ActionSvcControl:
			st := me.svc[args.(helper.SvcControlArgs).Unit]
			if st == "" {
				st = "active"
			}
			return helper.SvcControlResult{State: st}, true
		case helper.ActionCertList:
			return helper.CertListResult{Certs: me.certs}, true
		}
		return nil, false
	}
	code, out := me.req(t, "POST", "/api/v1/monitoring/channels", map[string]any{"name": "hook", "type": "webhook",
		"config": map[string]any{"allow_insecure": true}, "secrets": map[string]any{"url": "http://127.0.0.1:9/hook"}})
	if code != 201 {
		t.Fatalf("channel: %d %v", code, out)
	}
	return me
}

func (me *monEnv) pass(t *testing.T) {
	t.Helper()
	me.clock = me.clock.Add(time.Minute)
	me.mon.RunOnce(context.Background())
}

func (me *monEnv) state(t *testing.T, key string) (status, errTok string) {
	t.Helper()
	err := me.mon.db.QueryRow(`SELECT status, last_error FROM check_state WHERE key = ?`, key).Scan(&status, &errTok)
	if err != nil {
		t.Fatalf("state %s: %v", key, err)
	}
	return
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMonitorHysteresisAndRecovery(t *testing.T) {
	me := newMonEnv(t)
	me.svc["nginx"] = "failed"
	me.pass(t)
	if s, _ := me.state(t, "service:nginx"); s != "ok" || len(me.hook.events()) != 0 {
		t.Fatalf("one failure must not alert: %s %v", s, me.hook.events())
	}
	me.pass(t)
	if s, e := me.state(t, "service:nginx"); s != "failing" || e != "failed" {
		t.Fatalf("state %s %s", s, e)
	}
	eq(t, me.hook.events(), []string{"opened service:nginx"})
	me.pass(t) // still failing: no storm
	me.pass(t)
	eq(t, me.hook.events(), []string{"opened service:nginx"})
	me.svc["nginx"] = "active"
	me.pass(t)
	eq(t, me.hook.events(), []string{"opened service:nginx", "resolved service:nginx"})
	if m := me.hook.bodies[0]["message"]; m != "Service nginx is down" {
		t.Errorf("message %q", m)
	}
	code, out := me.req(t, "GET", "/api/v1/monitoring/status", nil)
	d := out["data"].(map[string]any)
	if code != 200 || len(d["open_incidents"].([]any)) != 0 || len(d["recent_incidents"].([]any)) != 1 {
		t.Fatalf("status %d %v", code, d)
	}
}

func TestMonitorCooldownSuppressesFlapAlerts(t *testing.T) {
	me := newMonEnv(t)
	flip := func(state string, passes int) {
		me.svc["nginx"] = state
		for i := 0; i < passes; i++ {
			me.pass(t)
		}
	}
	flip("failed", 2)
	flip("active", 1)
	flip("failed", 2) // reopens within the cooldown hour: incident, no alert
	flip("active", 1) // and no lone recovery notice
	eq(t, me.hook.events(), []string{"opened service:nginx", "resolved service:nginx"})
	var n int
	me.mon.db.QueryRow(`SELECT COUNT(*) FROM incidents WHERE key = 'service:nginx'`).Scan(&n)
	if n != 2 {
		t.Errorf("incidents %d", n)
	}
	me.clock = me.clock.Add(2 * time.Hour)
	flip("failed", 2)
	if len(me.hook.events()) != 3 {
		t.Errorf("after cooldown: %v", me.hook.events())
	}
}

func TestMonitorGlobalRateLimit(t *testing.T) {
	me := newMonEnv(t)
	for i := 0; i < globalAlertLimit+5; i++ {
		me.mon.deliver(context.Background(), Event{Event: "opened", Key: "x", Status: "failing", Message: "m", TS: me.clock})
	}
	if n := len(me.hook.events()); n != globalAlertLimit {
		t.Fatalf("sent %d", n)
	}
	me.clock = me.clock.Add(61 * time.Minute)
	if !me.mon.deliver(context.Background(), Event{Event: "opened", Key: "x", Message: "m", TS: me.clock}) {
		t.Fatal("window did not reset")
	}
}

func TestMonitorHelperUnreachable(t *testing.T) {
	me := newMonEnv(t)
	me.h.fail = map[string]error{helper.ActionCertList: errors.New("dial unix: no such file")}
	me.pass(t)
	if s, _ := me.state(t, "service:nginx"); s != "unknown" {
		t.Fatalf("service state %s", s)
	}
	if s, _ := me.state(t, "helper"); s != "ok" || len(me.hook.events()) != 0 {
		t.Fatalf("a single failure is only unknown: %s %v", s, me.hook.events())
	}
	me.pass(t)
	eq(t, me.hook.events(), []string{"opened helper"})
	if s, e := me.state(t, "helper"); s != "failing" || e != "unreachable" {
		t.Fatalf("%s %s", s, e)
	}
	if s, _ := me.state(t, "service:nginx"); s != "unknown" { // no service alerts while blind
		t.Fatalf("service state %s", s)
	}
	me.h.fail = nil
	me.pass(t)
	eq(t, me.hook.events(), []string{"opened helper", "resolved helper"})
	if s, _ := me.state(t, "service:nginx"); s != "ok" {
		t.Fatalf("service state %s", s)
	}
}

func TestMonitorHelperErrorIsNotUnreachable(t *testing.T) {
	me := newMonEnv(t)
	me.h.fail = map[string]error{helper.ActionSvcControl: &helper.Error{Code: "exec_failed", Message: "secret path /etc/x"}}
	me.pass(t)
	me.pass(t)
	if s, _ := me.state(t, "helper"); s != "ok" {
		t.Fatalf("helper %s", s)
	}
	if s, _ := me.state(t, "service:nginx"); s != "unknown" || len(me.hook.events()) != 0 {
		t.Fatalf("%s %v", s, me.hook.events())
	}
}

func TestMonitorDiskAndCerts(t *testing.T) {
	me := newMonEnv(t)
	me.diskPC = 90
	me.certs = []helper.CertInfo{{Domain: "a.example.com", NotAfter: me.clock.Add(5 * 24 * time.Hour)}, {Domain: "b.example.com", NotAfter: me.clock.Add(90 * 24 * time.Hour)}}
	me.pass(t)
	me.pass(t)
	eq(t, me.hook.events(), []string{"opened disk", "opened cert:a.example.com"})
	if s, _ := me.state(t, "cert:b.example.com"); s != "ok" {
		t.Errorf("b %s", s)
	}
	// threshold change via the API takes effect
	if code, out := me.req(t, "PUT", "/api/v1/monitoring/settings", map[string]any{"enabled": true, "interval_seconds": 60, "failures": 2, "disk_percent": 95, "cert_days": 3, "cooldown_minutes": 60}); code != 200 {
		t.Fatalf("settings %d %v", code, out)
	}
	me.pass(t)
	eq(t, me.hook.events(), []string{"opened disk", "opened cert:a.example.com", "resolved disk", "resolved cert:a.example.com"})
	// a certificate that disappears drops its state without a notice
	me.certs = me.certs[:1]
	me.pass(t)
	var n int
	me.mon.db.QueryRow(`SELECT COUNT(*) FROM check_state WHERE key = 'cert:b.example.com'`).Scan(&n)
	if n != 0 || len(me.hook.events()) != 4 {
		t.Errorf("pruned %d, events %v", n, me.hook.events())
	}
}

func TestMonitorSettingsValidation(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/monitoring/settings", nil)
	d := out["data"].(map[string]any)
	if code != 200 || d["disk_percent"] != 85.0 || d["cert_days"] != 14.0 || d["failures"] != 2.0 || d["interval_seconds"] != 60.0 {
		t.Fatalf("defaults %d %v", code, d)
	}
	for _, bad := range []map[string]any{
		{"enabled": true, "interval_seconds": 5, "failures": 2, "disk_percent": 85, "cert_days": 14, "cooldown_minutes": 60},
		{"enabled": true, "interval_seconds": 60, "failures": 0, "disk_percent": 85, "cert_days": 14, "cooldown_minutes": 60},
		{"enabled": true, "interval_seconds": 60, "failures": 2, "disk_percent": 100, "cert_days": 14, "cooldown_minutes": 60},
	} {
		if code, _ := se.req(t, "PUT", "/api/v1/monitoring/settings", bad); code != 422 {
			t.Errorf("%v: %d", bad, code)
		}
	}
}

// probe tests

func (me *monEnv) addSite(t *testing.T, domain string, ssl bool, path string) {
	t.Helper()
	_, err := me.mon.db.Exec(`INSERT INTO sites (domain, status, root, ssl, monitor, monitor_path, pm, max_children, created_at, updated_at) VALUES (?, 'active', 'public', ?, 1, ?, 'ondemand', 5, 0, 0)`, domain, ssl, path)
	if err != nil {
		t.Fatal(err)
	}
}

func TestMonitorSiteProbe(t *testing.T) {
	me := newMonEnv(t)
	me.addSite(t, "up.example.com", true, "/health?x=1")
	me.addSite(t, "five.example.com", false, "/")
	me.addSite(t, "tls.example.com", true, "/")
	me.addSite(t, "slow.example.com", true, "/")
	me.addSite(t, "away.example.com", true, "/")
	me.addSite(t, "loop.example.com", false, "/")
	me.mon.db.Exec(`INSERT INTO sites (domain, status, root, monitor, pm, max_children, created_at, updated_at) VALUES ('off.example.com', 'active', 'p', 0, 'ondemand', 5, 0, 0)`)
	var mu sync.Mutex
	var seen []string
	me.mon.probe = newProbeClient(rtFunc(func(r *http.Request) (*http.Response, error) {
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
	}))
	me.pass(t)
	me.pass(t)
	for k, want := range map[string][2]string{
		"site:up.example.com":   {"ok", ""},
		"site:away.example.com": {"ok", ""}, // an off-host redirect is not followed
		"site:five.example.com": {"failing", "status_5xx"},
		"site:tls.example.com":  {"failing", "tls_error"},
		"site:slow.example.com": {"failing", "timeout"},
		"site:loop.example.com": {"failing", "too_many_redirects"},
	} {
		if s, e := me.state(t, k); s != want[0] || e != want[1] {
			t.Errorf("%s: %s %s", k, s, e)
		}
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, "GET https://up.example.com/health?x=1") || strings.Contains(joined, "169.254") || strings.Contains(joined, "off.example.com") {
		t.Errorf("requests:\n%s", joined)
	}
	for _, b := range me.hook.bodies {
		if strings.Contains(b["message"], "SECRET") || strings.Contains(b["message"], "x509") {
			t.Errorf("remote text leaked: %v", b)
		}
	}
	if len(me.hook.events()) != 4 {
		t.Errorf("events %v", me.hook.events())
	}
	// turning the probe off drops the check
	me.mon.db.Exec(`UPDATE sites SET monitor = 0 WHERE domain = 'five.example.com'`)
	me.pass(t)
	var n int
	me.mon.db.QueryRow(`SELECT COUNT(*) FROM check_state WHERE key = 'site:five.example.com'`).Scan(&n)
	if n != 0 {
		t.Error("state kept for unmonitored site")
	}
}

func TestSiteMonitorFields(t *testing.T) {
	se := newSiteEnv(t)
	body := site("m.example.com")
	body["monitor"], body["monitor_path"] = true, "/status?ok=1"
	code, out := se.req(t, "POST", "/api/v1/sites", body)
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	d := out["data"].(map[string]any)
	if d["monitor"] != true || d["monitor_path"] != "/status?ok=1" {
		t.Fatalf("%v", d)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(jsonNum(d["id"]), ""), ".0")
	body["monitor_path"] = ""
	if code, out = se.req(t, "PUT", "/api/v1/sites/"+id, body); code != 200 || out["data"].(map[string]any)["monitor_path"] != "/" {
		t.Fatalf("%d %v", code, out)
	}
	for _, p := range []string{"status", "//x y", "/a b", "/\n", "/" + strings.Repeat("a", 200)} {
		body["monitor_path"] = p
		if code, _ = se.req(t, "PUT", "/api/v1/sites/"+id, body); code != 422 {
			t.Errorf("%q accepted: %d", p, code)
		}
	}
	body["monitor"], body["monitor_path"] = false, "/"
	_, out = se.req(t, "PUT", "/api/v1/sites/"+id, body)
	if out["data"].(map[string]any)["monitor"] != false {
		t.Errorf("%v", out)
	}
}

func jsonNum(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestMonitorSchedulerRuns(t *testing.T) {
	me := newMonEnv(t)
	var passes atomic.Int32
	me.mon.disk = func() (uint64, uint64, error) { passes.Add(1); return 100, 90, nil }
	var clk atomic.Int64
	clk.Store(me.clock.Unix())
	me.mon.now = func() time.Time { return time.Unix(clk.Load(), 0) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { me.mon.RunScheduler(ctx, time.Millisecond); close(done) }()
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
	me := newMonEnv(t)
	me.mon.db.Exec(`UPDATE monitoring_settings SET enabled = 0`)
	var passes atomic.Int32
	me.mon.disk = func() (uint64, uint64, error) { passes.Add(1); return 100, 90, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	me.mon.RunScheduler(ctx, time.Millisecond)
	if passes.Load() != 0 {
		t.Fatal("ran while disabled")
	}
}

type stubNotifier struct {
	mu     sync.Mutex
	events []Event
}

func (s *stubNotifier) Notify(_ context.Context, ev Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return true
}

func TestMonitorWithStubAlertNotifier(t *testing.T) {
	me := newMonEnv(t)
	stub := &stubNotifier{}
	mon := NewMonitor(me.mon.db, me.h, me.env, stub, func() time.Time { return me.clock })
	mon.disk = func() (uint64, uint64, error) { return 100, 5, nil } // 95% > 85%

	mon.RunOnce(context.Background())
	me.clock = me.clock.Add(time.Minute)
	mon.RunOnce(context.Background())

	if len(stub.events) != 1 || stub.events[0].Event != "opened" || stub.events[0].Key != "disk" {
		t.Fatalf("unexpected stub events: %+v", stub.events)
	}
}
