package advisories

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"meow/internal/core/sys"
)

func TestNormalizeUpstream(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"1.26.2-1~bookworm", "1.26.2"},
		{"8.3.14-1+ubuntu24.04.1+deb.sury.org+1", "8.3.14"},
		{"7.0.15+dfsg-1", "7.0.15"},
		{"1.26.2.el9", "1.26.2"},
		{"1.26.2-1.el9", "1.26.2"},
		{"1:10.11.9-0+deb12u1", "10.11.9"},
		{"5:7.2.5-1~deb12u1", "7.2.5"},
		{"8.0.39-0ubuntu0.24.04.2", "8.0.39"},
		{"v1.27.1", "1.27.1"},
		{"8.4.0rc1", "8.4.0"},
		{"8.3", "8.3"},
		{"  ", ""},
	}
	for _, tc := range tests {
		if got := NormalizeUpstream(tc.raw); got != tc.want {
			t.Errorf("NormalizeUpstream(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestCompareUpstream(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"8.3", "8.3.0", 0},
		{"8.3.0", "8.3", 0},
		{"8.3.1", "8.3.10", -1},
		{"1.26.10", "1.26.2", 1},
		{"1:10.11.9-0+deb12u1", "10.11.9", 0},
		{"", "0", 0},
		{"", "0.0.1", -1},
		{"8.3.14-1+ubuntu24.04.1+deb.sury.org+1", "8.3.15", -1},
	}
	for _, tc := range tests {
		if got := CompareUpstream(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareUpstream(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCompareDebian(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.0~rc1", "1.0", -1},
		{"1.0~~", "1.0~", -1},
		{"1.0~", "1.0", -1},
		{"1.0", "1.0+deb12u1", -1},
		{"1.0+deb12u1", "1.0.1", -1},
		{"1.0a", "1.0+", -1},
		{"1:0.1", "2.0", 1},
		{"1:1.0-1", "1:1.0-1", 0},
		{"3.0.11-1~deb12u2", "3.0.11-1", -1},
		{"3.0.13-0ubuntu3.4", "3.0.13-0ubuntu3.5", -1},
		{"3.0.13-0ubuntu3.10", "3.0.13-0ubuntu3.4", 1},
		{"1.2.3-1", "1.2.3-1+deb12u1", -1},
	}
	for _, tc := range tests {
		if got := CompareDebian(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareDebian(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCompareRPM(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.0~rc1-1.el9", "1.0-1.el9", -1},
		{"1.0-1.el9", "1.0^20240101-1.el9", -1},
		{"1.0^20240101-1.el9", "1.0.1-1.el9", -1},
		{"1:1.0-1.el9", "2.0-1.el9", 1},
		{"1.0.2-1", "1.0.a-1", 1},
		{"3.0.7-27.el9", "3.0.7-27.el9_4", -1},
		{"3.0.7-27.el9_4", "3.0.7-28.el9_4", -1},
		{"3.0.7-28.el9_4", "3.0.7-28.el9_4", 0},
	}
	for _, tc := range tests {
		if got := CompareRPM(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareRPM(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestDistroEcosystem(t *testing.T) {
	tests := []struct {
		info sys.OSInfo
		want string
	}{
		{sys.OSInfo{ID: "debian", Version: "12"}, "debian:12"},
		{sys.OSInfo{ID: "debian", Version: "12.8"}, "debian:12"},
		{sys.OSInfo{ID: "ubuntu", Version: "24.04"}, "ubuntu:24.04"},
		{sys.OSInfo{ID: "ubuntu", Version: "24.04.1"}, "ubuntu:24.04"},
		{sys.OSInfo{ID: "almalinux", Version: "9.4"}, "almalinux:9"},
		{sys.OSInfo{ID: "rocky", Version: "9.3"}, "rocky:9"},
		{sys.OSInfo{ID: "rhel", Version: "9.0"}, "rhel:9"},
		{sys.OSInfo{ID: "Debian", Major: 12}, "debian:12"},
	}
	for _, tc := range tests {
		if got := DistroEcosystem(tc.info); got != tc.want {
			t.Errorf("DistroEcosystem(%+v) = %q, want %q", tc.info, got, tc.want)
		}
	}
}

type handlerTransport struct {
	handler http.Handler
}

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, r)
	res := rec.Result()
	res.Request = r
	return res, nil
}

type errTransport struct {
	err error
}

func (t errTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, t.err
}

func TestStoreLoadAndSync(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()

	feedV1 := Feed{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Upstream: map[string][]Advisory{
			"nginx": {{ID: "CVE-2026-0001", Severity: "HIGH", CVSS: 7.5}},
		},
	}
	feedV2 := Feed{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Upstream: map[string][]Advisory{
			"nginx": {{ID: "CVE-2026-0002", Severity: "CRITICAL", CVSS: 9.8}},
		},
	}

	var mode atomic.Int32 // 0=serve v1, 1=serve 304 if etag matches else v2, 2=500 error, 3=bad schema
	var hits atomic.Int32

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch mode.Load() {
		case 0:
			w.Header().Set("ETag", `"v1"`)
			_ = json.NewEncoder(w).Encode(feedV1)
		case 1:
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v2"`)
			_ = json.NewEncoder(w).Encode(feedV2)
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
		case 3:
			_, _ = w.Write([]byte(`{"schema_version":99}`))
		case 4:
			w.Header().Set("ETag", `"v2"`)
			_ = json.NewEncoder(w).Encode(feedV2)
		}
	})

	client := &http.Client{Transport: handlerTransport{handler: handler}}
	store := Store{
		Root:    root,
		FeedURL: "https://advisories.example.test/advisories.json",
		Client:  client,
	}

	// Missing cache: Load returns empty feed, zero time, stale=true, nil error.
	f, mod, stale, err := store.Load()
	if err != nil {
		t.Fatalf("Load() on missing cache error = %v, want nil", err)
	}
	if !mod.IsZero() || !stale || len(f.Upstream) != 0 {
		t.Fatalf("Load() on missing cache = (%+v, %v, %v), want empty/zero/stale", f, mod, stale)
	}

	// Initial Sync fetches 200 OK and caches feed + .etag.
	f, mod, stale, err = store.Sync(ctx, false)
	if err != nil {
		t.Fatalf("initial Sync() error = %v", err)
	}
	if stale || mod.IsZero() || len(f.Upstream["nginx"]) != 1 || f.Upstream["nginx"][0].ID != "CVE-2026-0001" {
		t.Fatalf("initial Sync() unexpected result: feed=%+v mod=%v stale=%v", f, mod, stale)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	info, err := os.Stat(store.cachePath())
	if err != nil {
		t.Fatalf("stat cache: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cache permissions = %o, want 0600", info.Mode().Perm())
	}

	// Sync within FreshFor without force makes no HTTP request.
	f, _, stale, err = store.Sync(ctx, false)
	if err != nil || stale || f.Upstream["nginx"][0].ID != "CVE-2026-0001" {
		t.Fatalf("fresh Sync() = (%+v, stale=%v, err=%v)", f, stale, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected no HTTP call when cache is fresh; hits = %d", hits.Load())
	}

	// Force Sync sends If-None-Match and handles 304 Not Modified, touching mtime.
	oldTime := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(store.cachePath(), oldTime, oldTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	mode.Store(1)
	f, mod, stale, err = store.Sync(ctx, false)
	if err != nil || stale || f.Upstream["nginx"][0].ID != "CVE-2026-0001" {
		t.Fatalf("304 Sync() = (%+v, stale=%v, err=%v)", f, stale, err)
	}
	if time.Since(mod) > time.Minute {
		t.Fatalf("expected 304 to touch cache mtime; mod=%v", mod)
	}
	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2", hits.Load())
	}

	// HTTP 500 error falls back to previous cached feed with stale=true and error.
	mode.Store(2)
	f, mod, stale, err = store.Sync(ctx, true)
	if err == nil || !stale || mod.IsZero() || f.Upstream["nginx"][0].ID != "CVE-2026-0001" {
		t.Fatalf("500 fallback Sync() = (id=%v, mod=%v, stale=%v, err=%v)", f.Upstream["nginx"], mod, stale, err)
	}

	// Unsupported schema version falls back to previous cached feed with stale=true and error.
	mode.Store(3)
	f, _, stale, err = store.Sync(ctx, true)
	if err == nil || !stale || f.Upstream["nginx"][0].ID != "CVE-2026-0001" {
		t.Fatalf("bad schema fallback Sync() = (stale=%v, err=%v)", stale, err)
	}

	// Force Sync when server returns 200 with a new ETag updates both cache and .etag.
	mode.Store(4)
	f, _, stale, err = store.Sync(ctx, true)
	if err != nil || stale || f.Upstream["nginx"][0].ID != "CVE-2026-0002" {
		t.Fatalf("200 update Sync() = (%+v, stale=%v, err=%v)", f, stale, err)
	}
	etagBytes, err := os.ReadFile(store.etagPath())
	if err != nil || string(etagBytes) != `"v2"` {
		t.Fatalf("etag after update = %q, err=%v, want %q", string(etagBytes), err, `"v2"`)
	}

	// Transport error falls back to previous cached feed (now v2) with stale=true and error.
	failingStore := Store{
		Root:    root,
		FeedURL: "https://advisories.example.test/advisories.json",
		Client:  &http.Client{Transport: errTransport{err: errors.New("network unreachable")}},
	}
	f, mod, stale, err = failingStore.Sync(ctx, true)
	if err == nil || !stale || mod.IsZero() || f.Upstream["nginx"][0].ID != "CVE-2026-0002" {
		t.Fatalf("transport error fallback Sync() = (%+v, mod=%v, stale=%v, err=%v)", f, mod, stale, err)
	}

	// Fresh store with HTTP error and no prior cache returns empty feed, stale=true, error.
	emptyStore := Store{Root: t.TempDir(), FeedURL: "https://advisories.example.test/advisories.json", Client: client}
	mode.Store(2)
	f, mod, stale, err = emptyStore.Sync(ctx, false)
	if err == nil || !stale || !mod.IsZero() || len(f.Upstream) != 0 {
		t.Fatalf("Sync() on 500 with no cache = (%+v, %v, %v, %v)", f, mod, stale, err)
	}
}

func TestEvaluateUpstreamOpenSSLDedupAndEOL(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	feed := Feed{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now.Add(-time.Hour),
		Upstream: map[string][]Advisory{
			"nginx": {
				{
					ID:       "CVE-2026-1001",
					Severity: "HIGH",
					CVSS:     7.5,
					KEV:      false,
					Summary:  "Nginx HTTP/2 issue",
					Ranges:   []Range{{Introduced: "1.25.0", Fixed: "1.26.3"}},
				},
				{
					ID:       "CVE-2026-1002",
					Severity: "LOW",
					CVSS:     3.1,
					Ranges:   []Range{{Introduced: "", Fixed: "1.26.0"}}, // 1.26.2 is already >= 1.26.0
				},
			},
			"php": {
				{
					ID:       "CVE-2026-2001",
					Severity: "CRITICAL",
					CVSS:     9.8,
					KEV:      true,
					Summary:  "PHP 8.1 unfixed RCE",
					Ranges:   []Range{{Introduced: "8.1.0", Fixed: ""}},
				},
			},
			"mariadb": {
				{
					ID:       "CVE-2026-3001",
					Severity: "MEDIUM",
					CVSS:     5.3,
					Ranges:   []Range{{Introduced: "10.11.0", Fixed: "10.11.10"}},
				},
			},
		},
		Distro: map[string]map[string][]DistroAdvisory{
			"debian:12": {
				"openssl": {
					{
						ID:       "CVE-2026-4001",
						Severity: "CRITICAL",
						CVSS:     9.1,
						KEV:      true,
						Summary:  "OpenSSL backport available",
						Fixed:    "3.0.15-1~deb12u1",
					},
					{
						ID:       "CVE-2026-4002",
						Severity: "MEDIUM",
						CVSS:     5.0,
						Summary:  "Already patched in installed deb12u2",
						Fixed:    "3.0.14-1~deb12u1",
					},
				},
			},
		},
		EOL: map[string]map[string]string{
			"php": {
				"8.1": "2025-12-31", // past EOL
				"8.3": "2027-12-31", // not EOL
			},
		},
	}

	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Major: 12}
	installed := []InstalledComponent{
		{Component: "nginx", Package: "nginx", Version: "1.26.2-1~bookworm", Branch: "1.26"},
		{Component: "php", Package: "php8.1-fpm", Version: "8.1.29-1+deb12u1", Branch: "8.1"},
		{Component: "mariadb", Package: "mariadb-server", Version: "1:10.11.9-0+deb12u1", Branch: "10.11"},
		{Component: "openssl", Package: "openssl", Version: "3.0.14-1~deb12u2"},
		{Component: "openssl", Package: "libssl3", Version: "3.0.14-1~deb12u2"},
	}
	candidates := map[string]string{
		"nginx":   "1.26.3-1~bookworm",
		"openssl": "3.0.15-1~deb12u1",
		"libssl3": "3.0.15-1~deb12u1",
	}

	report := Evaluate(feed, info, installed, candidates, now)

	// Expect 4 findings: CVE-2026-2001 (KEV, CRITICAL), CVE-2026-4001 (KEV, CRITICAL, deduped),
	// CVE-2026-1001 (HIGH), CVE-2026-3001 (MEDIUM).
	if len(report.Findings) != 4 {
		t.Fatalf("len(Findings) = %d, want 4; got %+v", len(report.Findings), report.Findings)
	}

	// Verify sort order: KEV true first, then severity, then CVSS desc, then ID asc.
	wantOrder := []string{"CVE-2026-2001", "CVE-2026-4001", "CVE-2026-1001", "CVE-2026-3001"}
	for i, wantID := range wantOrder {
		if report.Findings[i].ID != wantID {
			t.Errorf("Findings[%d].ID = %s, want %s", i, report.Findings[i].ID, wantID)
		}
	}

	if report.Findings[0].Status != StatusEOLBranch {
		t.Errorf("PHP 8.1 unfixed EOL finding status = %q, want %q", report.Findings[0].Status, StatusEOLBranch)
	}
	if report.Findings[1].Status != StatusFixAvailable {
		t.Errorf("OpenSSL finding status = %q, want %q", report.Findings[1].Status, StatusFixAvailable)
	}
	if report.Findings[2].Status != StatusFixAvailable {
		t.Errorf("Nginx finding status = %q, want %q", report.Findings[2].Status, StatusFixAvailable)
	}
	if report.Findings[3].Status != StatusNoFixYet {
		t.Errorf("MariaDB finding status = %q, want %q", report.Findings[3].Status, StatusNoFixYet)
	}

	if len(report.EOL) != 1 || report.EOL[0].Component != "php" || report.EOL[0].Branch != "8.1" {
		t.Fatalf("unexpected EOL notices: %+v", report.EOL)
	}

	wantSummary := Summary{
		Critical:     2,
		High:         1,
		Medium:       1,
		Low:          0,
		KEV:          2,
		EOL:          1,
		FixAvailable: 2,
	}
	if report.Summary != wantSummary {
		t.Fatalf("Summary = %+v, want %+v", report.Summary, wantSummary)
	}
}

func TestEvaluateRHELOpenSSLAndEOLInference(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	feed := Feed{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now,
		Distro: map[string]map[string][]DistroAdvisory{
			"almalinux:9": {
				"openssl": {
					{
						ID:       "CVE-2026-5001",
						Severity: "HIGH",
						CVSS:     7.8,
						Fixed:    "3.0.7-28.el9_4",
					},
					{
						ID:       "CVE-2026-5002",
						Severity: "LOW",
						CVSS:     2.1,
						Fixed:    "3.0.7-27.el9", // already fixed in 3.0.7-27.el9_4
					},
				},
			},
		},
		EOL: map[string]map[string]string{
			"php": {"8.1": "2025-12-31"},
		},
	}

	info := sys.OSInfo{ID: "almalinux", Version: "9.4", Family: "rhel", Major: 9}
	installed := []InstalledComponent{
		{Component: "openssl", Package: "openssl", Version: "3.0.7-27.el9_4"},
		{Component: "openssl", Package: "openssl-libs", Version: "3.0.7-27.el9_4"},
		{Component: "php", Package: "php-fpm", Version: "8.1.30-1.el9.remi"}, // Branch omitted -> inferred "8.1"
		{Component: "php", Package: "php-cli", Version: "8.1.30-1.el9.remi"}, // Duplicate branch EOL check
	}
	candidates := map[string]string{
		"openssl-libs": "3.0.7-28.el9_4",
	}

	report := Evaluate(feed, info, installed, candidates, now)

	if len(report.Findings) != 1 {
		t.Fatalf("len(Findings) = %d, want 1; got %+v", len(report.Findings), report.Findings)
	}
	if report.Findings[0].ID != "CVE-2026-5001" || report.Findings[0].Status != StatusFixAvailable {
		t.Fatalf("unexpected finding: %+v", report.Findings[0])
	}
	if len(report.EOL) != 1 || report.EOL[0].Branch != "8.1" {
		t.Fatalf("expected 1 deduplicated EOL notice for php 8.1, got %+v", report.EOL)
	}
}

func TestEvaluateUbuntuLibssl3t64AndTieBreakSorting(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	feed := Feed{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now,
		Distro: map[string]map[string][]DistroAdvisory{
			"ubuntu:24.04": {
				"openssl": {
					{
						ID:       "CVE-2026-6002",
						Severity: "HIGH",
						CVSS:     7.5,
						Fixed:    "", // unfixed
					},
					{
						ID:       "CVE-2026-6001",
						Severity: "HIGH",
						CVSS:     7.5,
						Fixed:    "3.0.13-0ubuntu3.5",
					},
					{
						ID:       "CVE-2026-6003",
						Severity: "HIGH",
						CVSS:     8.2,
						Fixed:    "3.0.13-0ubuntu3.5",
					},
				},
			},
		},
	}

	info := sys.OSInfo{ID: "ubuntu", Version: "24.04.1", Family: "debian", Major: 24}
	installed := []InstalledComponent{
		{Component: "openssl", Package: "libssl3t64", Version: "3.0.13-0ubuntu3.4"},
	}

	report := Evaluate(feed, info, installed, nil, now)
	if len(report.Findings) != 3 {
		t.Fatalf("len(Findings) = %d, want 3", len(report.Findings))
	}
	wantOrder := []string{"CVE-2026-6003", "CVE-2026-6001", "CVE-2026-6002"}
	for i, id := range wantOrder {
		if report.Findings[i].ID != id {
			t.Errorf("Findings[%d].ID = %s, want %s", i, report.Findings[i].ID, id)
		}
		if report.Findings[i].Status != StatusNoFixYet {
			t.Errorf("Findings[%d].Status = %s, want %s", i, report.Findings[i].Status, StatusNoFixYet)
		}
	}
}

func TestEvaluateUpstreamPrefersSmallestFixedRange(t *testing.T) {
	now := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)
	feed := Feed{
		SchemaVersion: SchemaVersion,
		GeneratedAt:   now,
		Upstream: map[string][]Advisory{
			"nginx": {
				{
					ID:       "CVE-2025-5555",
					Severity: "HIGH",
					Ranges: []Range{
						{Introduced: "1.25.0", Fixed: "1.27.1"},
						{Introduced: "1.26.0", Fixed: "1.26.2"},
					},
				},
			},
		},
	}

	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Major: 12}
	installed := []InstalledComponent{
		{Component: "nginx", Package: "nginx", Version: "1.26.1-1"},
	}
	candidates := map[string]string{
		"nginx": "1.26.2-1",
	}

	report := Evaluate(feed, info, installed, candidates, now)
	if len(report.Findings) != 1 {
		t.Fatalf("len(Findings) = %d, want 1", len(report.Findings))
	}
	f := report.Findings[0]
	if f.Fixed != "1.26.2" {
		t.Errorf("Fixed = %q, want %q", f.Fixed, "1.26.2")
	}
	if f.Status != StatusFixAvailable {
		t.Errorf("Status = %q, want %q", f.Status, StatusFixAvailable)
	}
}
