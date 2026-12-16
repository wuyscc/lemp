package hostsecurity

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
)

func TestProbeMonitorEvidence(t *testing.T) {
	now := time.Now().UTC()
	for _, c := range []struct {
		name, mode                               string
		status                                   int
		proxy, corroborated, distinct, wantBlock bool
	}{
		{name: "report", mode: "report", status: 404, distinct: true},
		{name: "uncorroborated single rule", mode: "active", status: 404},
		{name: "distinct probes", mode: "active", status: 404, distinct: true, wantBlock: true},
		{name: "reputation corroboration", mode: "active", status: 404, corroborated: true, wantBlock: true},
		{name: "possible exposure", mode: "active", status: 200, distinct: true, corroborated: true},
		{name: "proxy", mode: "active", status: 404, proxy: true, distinct: true, corroborated: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := probeMonitorState{ProbeMonitorStatus: ProbeMonitorStatus{Config: ProbeMonitorConfig{Mode: c.mode}, Proxy: c.proxy}, Hits: map[string][]probeHit{}}
			var feeds []probeFeed
			if c.corroborated {
				feeds = []probeFeed{{ProbeFeedStatus: ProbeFeedStatus{Name: "Test reputation", Updated: &now}, Prefixes: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}}}
			}
			e := probeEvent{At: now, Site: "example.com", Address: "198.51.100.7", Method: "GET", Path: "/.env", Status: c.status}
			s.observe(e, now, feeds)
			if len(s.Blocks) != 0 {
				t.Fatal("blocked after one observation")
			}
			s.observe(e, now, feeds)
			if c.distinct {
				e.Path = "/.git/HEAD"
			}
			s.observe(e, now, feeds)
			if blocked := len(s.Blocks) > 0; blocked != c.wantBlock {
				t.Fatalf("blocked %t, want %t", blocked, c.wantBlock)
			}
			if len(s.Findings) == 0 || s.Findings[0].PossibleExposure != (c.status == 200) {
				t.Fatal("missing finding or incorrect exposure status")
			}
			if c.wantBlock {
				s.prune(now.Add(probeBlockTime))
				if len(s.Blocks) != 0 {
					t.Fatal("expired block retained")
				}
			}
		})
	}
}

func TestProbeProxyTransitionRestoresLiveRulesWhenStateWriteFails(t *testing.T) {
	f := newHostFixture(t)
	m := f.manager
	layout := nginx.At(m.Root)
	if err := os.MkdirAll(layout.VhostDir(), 0755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s, err := m.probes().loadProbeMonitor()
	if err != nil {
		t.Fatal(err)
	}
	s.setConfig(ProbeMonitorConfig{Mode: "active"}, now)
	s.block(netip.MustParseAddr("198.51.100.17"), now)
	if err := m.probes().saveProbeMonitor(s); err != nil {
		t.Fatal(err)
	}
	if err := m.RunProbeMonitor(t.Context()); err != nil {
		t.Fatal(err)
	}

	state := m.ops().path(probeStatePath)
	var reloads int
	m.Runner = sys.RunnerFunc(func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.String() == "systemctl reload nginx" {
			reloads++
			switch reloads {
			case 1:
				// Force the atomic state rename to fail after Nginx has
				// applied the no-block configuration.
				if err := os.Rename(state, state+".fixture"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(state, 0700); err != nil {
					t.Fatal(err)
				}
			case 2:
				if err := os.Remove(state); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(state+".fixture", state); err != nil {
					t.Fatal(err)
				}
			}
		}
		return f.Run(ctx, cmd)
	})
	proxy := Probes{Mode: "proxy", Trusted: []string{"192.0.2.19"}}
	if err := m.SetProbes(t.Context(), proxy); err == nil {
		t.Fatal("expected the state write to fail")
	}
	if reloads != 2 {
		t.Fatalf("expected both apply and rollback reloads, got %d", reloads)
	}
	status, err := m.ProbeMonitor(t.Context(), ProbeMonitorQuery{})
	if err != nil || status.Proxy || status.Config.Mode != "active" || len(status.Blocks) != 1 {
		t.Fatalf("restored status = %+v, err = %v", status, err)
	}
	rules, err := os.ReadFile(filepath.Join(layout.VhostDir(), probeSnippet))
	if err != nil || !strings.Contains(string(rules), "198.51.100.17 1;") {
		t.Fatalf("Nginx block was not restored: %v", err)
	}
	if err := m.SetProbes(t.Context(), proxy); err != nil {
		t.Fatal(err)
	}
	status, err = m.ProbeMonitor(t.Context(), ProbeMonitorQuery{})
	if err != nil || !status.Proxy || status.Config.Mode != "report" || len(status.Blocks) != 0 {
		t.Fatalf("proxy status = %+v, err = %v", status, err)
	}
}

func TestProbeManualBlockSurvivesFailedApply(t *testing.T) {
	f := newHostFixture(t)
	m := f.manager
	layout := nginx.At(m.Root)
	if err := os.MkdirAll(layout.VhostDir(), 0755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s, err := m.probes().loadProbeMonitor()
	if err != nil {
		t.Fatal(err)
	}
	s.setConfig(ProbeMonitorConfig{Mode: "active"}, now)
	s.Findings = []ProbeFinding{{ID: "fixture", Address: "198.51.100.17", LastSeen: now}}
	if err := m.probes().saveProbeMonitor(s); err != nil {
		t.Fatal(err)
	}
	if err := m.RunProbeMonitor(t.Context()); err != nil {
		t.Fatal(err)
	}
	reject := errors.New("fixture config validation failure")
	m.Runner = sys.RunnerFunc(func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.String() == "nginx -t" {
			return sys.Result{}, reject
		}
		return f.Run(ctx, cmd)
	})
	if _, err := m.HandleProbeFinding(t.Context(), ProbeFindingAction{ID: "fixture", Action: "block"}); !errors.Is(err, reject) {
		t.Fatalf("block returned %v", err)
	}
	status, err := m.ProbeMonitor(t.Context(), ProbeMonitorQuery{})
	if err != nil || status.Error == "" || len(status.Blocks) != 1 {
		t.Fatalf("pending block status = %+v, err = %v", status, err)
	}
	m.Runner = f
	if err := m.RunProbeMonitor(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, err = m.ProbeMonitor(t.Context(), ProbeMonitorQuery{})
	if err != nil || status.Error != "" || len(status.Blocks) != 1 {
		t.Fatalf("applied block status = %+v, err = %v", status, err)
	}
	rules, err := os.ReadFile(filepath.Join(layout.VhostDir(), probeSnippet))
	if err != nil || !strings.Contains(string(rules), "198.51.100.17 1;") {
		t.Fatalf("Nginx block was not applied: %v", err)
	}
}

func TestProbeEnableRevertsTimerWhenNginxRejectsConfiguration(t *testing.T) {
	f := newHostFixture(t)
	m := f.manager
	if err := os.MkdirAll(nginx.At(m.Root).VhostDir(), 0755); err != nil {
		t.Fatal(err)
	}
	reject := errors.New("fixture config validation failure")
	m.Runner = sys.RunnerFunc(func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.String() == "nginx -t" {
			return sys.Result{}, reject
		}
		return f.Run(ctx, cmd)
	})
	if _, err := m.ConfigureProbeMonitor(t.Context(), ProbeMonitorConfig{Mode: "report"}); !errors.Is(err, reject) {
		t.Fatalf("enable returned %v", err)
	}
	enable := slices.Index(f.calls, "systemctl enable --now "+probeTimer)
	disable := slices.Index(f.calls, "systemctl disable --now "+probeTimer)
	if enable < 0 || disable <= enable {
		t.Fatalf("timer was not reverted: %v", f.calls)
	}
	status, err := m.ProbeMonitor(t.Context(), ProbeMonitorQuery{})
	if err != nil || status.Config.Mode != "off" {
		t.Fatalf("status = %+v, err = %v", status, err)
	}
}

func TestProbeLogResumesAfterRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.log")
	event := probeEvent{At: time.Now().UTC(), Site: "example.com", Address: "198.51.100.7", Method: "GET", Path: "/.env", Status: 404}
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n', '{'), 0600); err != nil {
		t.Fatal(err)
	}
	var events int
	observe := func(probeEvent) { events++ }
	cursor, err := readProbeLog(path, probeCursor{}, observe)
	if err != nil || events != 1 || cursor.Offset != int64(len(line)+1) {
		t.Fatalf("first batch: %d, %+v, %v", events, cursor, err)
	}
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	cursor, err = readProbeLog(path, cursor, observe)
	if err != nil || events != 2 {
		t.Fatalf("rotated batch: %d, %v", events, err)
	}
	_, err = readProbeLog(path, cursor, observe)
	if err != nil || events != 2 {
		t.Fatalf("duplicate events: %d, %v", events, err)
	}
}

func TestProbeFeedValidation(t *testing.T) {
	now := time.Now()
	const data = `{"cidr":"198.51.100.0/24","sblid":"test"}
{"type":"metadata","timestamp":1790000000,"copyright":"Spamhaus"}`
	prefixes, updated, err := parseProbeFeed(data, probeDropIPv4, now)
	if err != nil || len(prefixes) != 1 || updated.Unix() != 1790000000 {
		t.Fatalf("DROP feed: %v, %v, %v", prefixes, updated, err)
	}
	for _, bad := range []string{"0.0.0.0/0", "198.51.100.1;", "<html>"} {
		if _, _, err := parseProbeFeed(bad, probeDShield, now); err == nil {
			t.Fatalf("accepted malformed feed")
		}
	}
}

func TestProbeAdditionalReputationFeeds(t *testing.T) {
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	feeds := make([]probeFeed, len(probePublishers))
	const oldCache = `[{"name":"Spamhaus DROP IPv4","prefixes":["198.51.100.0/24"],"updated":"2026-12-16T00:00:00Z"}]`
	if err := restoreProbeFeedCache([]byte(oldCache), feeds); err != nil {
		t.Fatal(err)
	}
	for i, feed := range probePublishers {
		var data string
		switch feed.format {
		case probeFireHOL:
			data = "# This File Date  : Wed Dec 16 00:00:00 UTC 2026\n0.0.0.0/8\n10.0.0.0/8\n198.51.100.0/24"
		case probeAddressList:
			data = "2001:db8::1\n198.51.100.17\n198.51.100.17"
		default:
			continue
		}
		if !feeds[i].Checked.IsZero() {
			t.Fatalf("new feed %s inherited the old cache", feed.name)
		}
		prefixes, updated, err := parseProbeFeed(data, feed.format, now)
		if err != nil {
			t.Fatalf("%s: %v", feed.name, err)
		}
		if feed.format == probeFireHOL && (len(prefixes) != 1 || !updated.Equal(now.Add(-3*time.Hour))) {
			t.Fatalf("FireHOL parsed %v, updated %v", prefixes, updated)
		}
		feeds[i] = probeFeed{ProbeFeedStatus: ProbeFeedStatus{Name: feed.name, Updated: &updated}, Prefixes: prefixes}
	}
	ipv4 := netip.MustParseAddr("198.51.100.17")
	if got := strings.Join(probeSources(ipv4, feeds, now), ", "); got != "Spamhaus DROP IPv4, FireHOL Level 1, blocklist.de" {
		t.Fatalf("IPv4 matches: %s", got)
	}
	if got := strings.Join(probeSources(netip.MustParseAddr("2001:db8::1"), feeds, now), ", "); got != "blocklist.de" {
		t.Fatalf("IPv6 matches: %s", got)
	}
	if got := strings.Join(probeSources(ipv4, feeds, now.Add(7*time.Hour)), ", "); got != "Spamhaus DROP IPv4, FireHOL Level 1" {
		t.Fatalf("matches after blocklist.de expires: %s", got)
	}
}
