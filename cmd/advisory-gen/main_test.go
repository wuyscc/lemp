package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"meow/internal/core/advisories"
	"meow/internal/core/sys"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newMockClient(h http.Handler) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			res := rec.Result()
			res.Request = req
			return res, nil
		}),
	}
}

func TestParseCVSSv3BaseScore(t *testing.T) {
	tests := []struct {
		vector string
		want   float64
		ok     bool
	}{
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 9.8, true},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H", 10.0, true},
		{"CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N", 7.5, true},
		{"CVSS:3.1/AV:L/AC:H/PR:L/UI:R/S:U/C:L/I:N/A:N", 2.2, true},
		{"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N", 0.0, true},
		{"CVSS:2.0/AV:N/AC:L/Au:N/C:P/I:P/A:P", 0, false},
	}
	for _, tc := range tests {
		got, ok := parseCVSSv3BaseScore(tc.vector)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseCVSSv3BaseScore(%q) = (%v, %v), want (%v, %v)", tc.vector, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseNginxHTMLAndRangeSplitting(t *testing.T) {
	const sampleHTML = `<!DOCTYPE html>
<html><body><ul>
<li><p>
Errors in MP4 module<br/>
Severity: medium<br/>
<a href="/pipermail/nginx-announce/2024/000123.html">Advisory</a><br/>
<a href="https://cve.mitre.org/cgi-bin/cvename.cgi?name=CVE-2024-7347">CVE-2024-7347</a><br/>
Not vulnerable: 1.27.1+, 1.26.2+<br/>
Vulnerable: 1.5.13-1.27.0
</p></li>
<li><p>
HTTP/2 rapid reset and stream handling<br/>
Severity: major<br/>
<a href="https://mailman.nginx.org/pipermail/nginx-announce/2023/000100.html">Advisory</a><br/>
<a href="https://cve.org/CVERecord?id=CVE-2023-44487">CVE-2023-44487</a>,
<a href="https://cve.org/CVERecord?id=CVE-2023-44488">CVE-2023-44488</a><br/>
Not vulnerable: none<br/>
Vulnerable: 1.25.0-1.25.3
</p></li>
<li><p>
Directory traversal in nginx/Windows<br/>
Severity: high<br/>
<a href="https://cve.org/CVERecord?id=CVE-2024-9999">CVE-2024-9999</a><br/>
Not vulnerable: 1.27.1+<br/>
Vulnerable: 1.0.0-1.27.0
</p></li>
</ul></body></html>`

	got, err := parseNginxHTML([]byte(sampleHTML), "https://nginx.org/en/security_advisories.html")
	if err != nil {
		t.Fatalf("parseNginxHTML() error = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len(got) = %d, want 3 (nginx/Windows skipped, 2 CVEs in second entry); got=%+v", len(got), got)
	}

	mp4 := got[0]
	if mp4.ID != "CVE-2024-7347" || mp4.Severity != "MEDIUM" || mp4.Summary != "Errors in MP4 module" {
		t.Fatalf("unexpected first advisory: %+v", mp4)
	}
	if mp4.URL != "https://nginx.org/pipermail/nginx-announce/2024/000123.html" {
		t.Fatalf("unexpected resolved URL: %q", mp4.URL)
	}
	wantRanges := []advisories.Range{
		{Introduced: "1.5.13", Fixed: "1.26.2"},
		{Introduced: "1.27.0", Fixed: "1.27.1"},
	}
	if !reflect.DeepEqual(mp4.Ranges, wantRanges) {
		t.Fatalf("mp4.Ranges = %+v, want %+v", mp4.Ranges, wantRanges)
	}

	// Verify 1.26.2 is NOT falsely flagged while 1.26.1 and 1.27.0 ARE flagged.
	feed := advisories.Feed{
		SchemaVersion: advisories.SchemaVersion,
		Upstream:      map[string][]advisories.Advisory{"nginx": {mp4}},
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		ver      string
		wantFind int
	}{
		{"1.26.1-1~bookworm", 1},
		{"1.26.2-1~bookworm", 0},
		{"1.27.0", 1},
		{"1.27.1", 0},
	} {
		rep := advisories.Evaluate(feed, sys.OSInfo{ID: "debian", Version: "12", Family: "debian"}, []advisories.InstalledComponent{
			{Component: "nginx", Package: "nginx", Version: tc.ver},
		}, nil, now)
		if len(rep.Findings) != tc.wantFind {
			t.Errorf("Evaluate(nginx=%s) findings = %d, want %d", tc.ver, len(rep.Findings), tc.wantFind)
		}
	}

	if got[1].ID != "CVE-2023-44487" || got[2].ID != "CVE-2023-44488" || got[1].Severity != "HIGH" {
		t.Fatalf("unexpected multi-CVE advisories: %+v", got[1:])
	}
	if !reflect.DeepEqual(got[1].Ranges, []advisories.Range{{Introduced: "1.25.0", Fixed: ""}}) {
		t.Fatalf("unfixed nginx ranges = %+v", got[1].Ranges)
	}
}

func TestParseEOL(t *testing.T) {
	raw := []byte(`[
		{"cycle": "8.3", "eol": "2027-12-31"},
		{"cycle": "8.1", "eol": "2025-12-31"},
		{"cycle": "7.4", "eol": true},
		{"cycle": "8.4", "eol": false},
		{"cycle": 12, "eol": "2024-01-01"}
	]`)
	got, err := parseEOL(raw)
	if err != nil {
		t.Fatalf("parseEOL() error = %v", err)
	}
	want := map[string]string{
		"8.3": "2027-12-31",
		"8.1": "2025-12-31",
		"7.4": "1970-01-01",
		"12":  "2024-01-01",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseEOL() = %+v, want %+v", got, want)
	}
}

func TestGenerateAndRunDeterministicWithMockTransport(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/kev.json":
			_, _ = io.WriteString(w, `{
				"vulnerabilities": [
					{"cveID": "cve-2024-5535"},
					{"cveID": "CVE-2024-7347"}
				]
			}`)
		case r.Method == http.MethodGet && r.URL.Path == "/nginx.html":
			_, _ = io.WriteString(w, `<ul>
<li><p>Errors in MP4 module<br/>Severity: medium<br/>
<a href="https://mailman.nginx.org/pipermail/nginx-announce/2024/000123.html">Advisory</a><br/>
CVE-2024-7347<br/>
Not vulnerable: 1.27.1+, 1.26.2+<br/>
Vulnerable: 1.5.13-1.27.0</p></li>
</ul>`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/query":
			body, _ := io.ReadAll(r.Body)
			var req osvQueryRequest
			if err := json.Unmarshal(body, &req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			switch req.Package.Ecosystem + "/" + req.Package.Name {
			case "Bitnami/php":
				if req.PageToken == "" {
					_, _ = io.WriteString(w, `{
						"vulns": [{
							"id": "BIT-php-2024-0001",
							"aliases": ["CVE-2024-4577"],
							"summary": "PHP CGI argument injection",
							"published": "2024-06-07T00:00:00Z",
							"severity": [{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}],
							"references": [{"type": "ADVISORY", "url": "https://www.php.net/ChangeLog-8.php"}],
							"affected": [{
								"package": {"ecosystem": "Bitnami", "name": "php"},
								"ranges": [{
									"type": "SEMVER",
									"events": [{"introduced": "8.3.0"}, {"fixed": "8.3.8"}]
								}]
							}]
						}],
						"next_page_token": "page2"
					}`)
					return
				}
				_, _ = io.WriteString(w, `{
					"vulns": [{
						"id": "OSV-GIT-ONLY",
						"summary": "Should ignore GIT-only range",
						"affected": [{
							"package": {"ecosystem": "Bitnami", "name": "php"},
							"ranges": [{
								"type": "GIT",
								"events": [{"introduced": "deadbeef"}, {"fixed": "cafebabe"}]
							}]
						}]
					}]
				}`)
			case "Debian:12/openssl":
				_, _ = io.WriteString(w, `{
					"vulns": [
						{
							"id": "DSA-5789-1",
							"aliases": ["CVE-2024-5535"],
							"summary": "OpenSSL SSL_select_next_proto buffer overread",
							"published": "2024-06-27T00:00:00Z",
							"severity": [{"type": "CVSS_V3", "score": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N"}],
							"references": [{"type": "ADVISORY", "url": "https://security-tracker.debian.org/tracker/CVE-2024-5535"}],
							"affected": [{
								"package": {"ecosystem": "Debian:12", "name": "openssl"},
								"ranges": [{
									"type": "ECOSYSTEM",
									"events": [{"introduced": "0"}, {"fixed": "3.0.14-1~deb12u1"}]
								}]
							}]
						},
						{
							"id": "DEBIAN-CVE-2024-0000",
							"aliases": ["CVE-2024-0000"],
							"summary": "Unimportant issue skipped",
							"affected": [{
								"package": {"ecosystem": "Debian:12", "name": "openssl"},
								"ecosystem_specific": {"urgency": "unimportant"},
								"ranges": [{"type": "ECOSYSTEM", "events": [{"introduced": "0"}]}]
							}]
						}
					]
				}`)
			case "Rocky Linux:9/openssl":
				_, _ = io.WriteString(w, `{
					"vulns": [{
						"id": "RLSA-2024:5001",
						"aliases": ["CVE-2024-5535"],
						"summary": "openssl security update",
						"published": "2024-07-01T00:00:00Z",
						"database_specific": {"severity": "HIGH"},
						"affected": [{
							"package": {"ecosystem": "Rocky Linux:9", "name": "openssl"},
							"ranges": [{
								"type": "ECOSYSTEM",
								"events": [{"introduced": "0"}, {"fixed": "0:3.0.7-28.el9_4"}]
							}]
						}]
					}]
				}`)
			default:
				_, _ = io.WriteString(w, `{}`)
			}
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/eol/"):
			switch strings.TrimPrefix(r.URL.Path, "/eol/") {
			case "php.json":
				_, _ = io.WriteString(w, `[{"cycle": "8.1", "eol": "2025-12-31"}, {"cycle": "8.3", "eol": "2027-12-31"}]`)
			case "nginx.json":
				_, _ = io.WriteString(w, `[{"cycle": "1.26", "eol": false}, {"cycle": "1.24", "eol": "2024-05-29"}]`)
			default:
				_, _ = io.WriteString(w, `[]`)
			}
		default:
			http.NotFound(w, r)
		}
	})

	fixedNow := time.Date(2026, 12, 17, 4, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.Client = newMockClient(handler)
	cfg.KEVURL = "https://mock.test/kev.json"
	cfg.NginxURL = "https://mock.test/nginx.html"
	cfg.OSVURL = "https://mock.test/v1/query"
	cfg.EOLURLTemplate = "https://mock.test/eol/%s.json"
	cfg.Now = func() time.Time { return fixedNow }
	cfg.MaxRetries = 0
	cfg.RetryDelay = 0

	outA := filepath.Join(t.TempDir(), "nested", "advisories.json")
	outB := filepath.Join(t.TempDir(), "advisories-b.json")

	var stderr bytes.Buffer
	if err := run(context.Background(), []string{"-out", outA}, cfg, &stderr); err != nil {
		t.Fatalf("run(outA) error = %v (stderr=%s)", err, stderr.String())
	}
	if err := run(context.Background(), []string{"-out", outB}, cfg, &stderr); err != nil {
		t.Fatalf("run(outB) error = %v (stderr=%s)", err, stderr.String())
	}

	rawA, err := os.ReadFile(outA)
	if err != nil {
		t.Fatalf("ReadFile(outA): %v", err)
	}
	rawB, err := os.ReadFile(outB)
	if err != nil {
		t.Fatalf("ReadFile(outB): %v", err)
	}
	if !bytes.Equal(rawA, rawB) {
		t.Fatalf("expected deterministic byte-identical JSON across runs")
	}

	var feed advisories.Feed
	if err := json.Unmarshal(rawA, &feed); err != nil {
		t.Fatalf("Unmarshal generated feed: %v", err)
	}
	if feed.SchemaVersion != advisories.SchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", feed.SchemaVersion, advisories.SchemaVersion)
	}
	if !feed.GeneratedAt.Equal(fixedNow) {
		t.Fatalf("GeneratedAt = %v, want %v", feed.GeneratedAt, fixedNow)
	}

	// Verify KEV enrichment on both Nginx and OSV alias-matched advisories.
	nginxAdvs := feed.Upstream["nginx"]
	if len(nginxAdvs) != 1 || nginxAdvs[0].ID != "CVE-2024-7347" || !nginxAdvs[0].KEV {
		t.Fatalf("unexpected nginx advisories: %+v", nginxAdvs)
	}

	phpAdvs := feed.Upstream["php"]
	if len(phpAdvs) != 1 || phpAdvs[0].ID != "CVE-2024-4577" || phpAdvs[0].CVSS != 9.8 || phpAdvs[0].Severity != "CRITICAL" {
		t.Fatalf("unexpected php advisories: %+v", phpAdvs)
	}

	debOpenSSL := feed.Distro["debian:12"]["openssl"]
	if len(debOpenSSL) != 1 || debOpenSSL[0].ID != "CVE-2024-5535" || !debOpenSSL[0].KEV || debOpenSSL[0].Fixed != "3.0.14-1~deb12u1" {
		t.Fatalf("unexpected debian:12 openssl advisories: %+v", debOpenSSL)
	}

	rockyOpenSSL := feed.Distro["rocky:9"]["openssl"]
	if len(rockyOpenSSL) != 1 || rockyOpenSSL[0].ID != "CVE-2024-5535" || !rockyOpenSSL[0].KEV || rockyOpenSSL[0].Fixed != "0:3.0.7-28.el9_4" {
		t.Fatalf("unexpected rocky:9 openssl advisories: %+v", rockyOpenSSL)
	}

	if feed.EOL["php"]["8.1"] != "2025-12-31" {
		t.Fatalf("unexpected php EOL: %+v", feed.EOL["php"])
	}
	if _, exists := feed.EOL["nginx"]["1.26"]; exists {
		t.Fatalf("expected active nginx 1.26 cycle to be omitted from EOL map")
	}

	// Verify compatibility with advisories.Evaluate end-to-end.
	report := advisories.Evaluate(
		feed,
		sys.OSInfo{ID: "rocky", Version: "9.4", Family: "rhel", Major: 9},
		[]advisories.InstalledComponent{
			{Component: "php", Package: "php8.3-fpm", Version: "8.3.6", Branch: "8.3"},
			{Component: "openssl", Package: "openssl-libs", Version: "3.0.7-27.el9_4"},
		},
		map[string]string{"openssl-libs": "3.0.7-28.el9_4"},
		fixedNow,
	)
	if len(report.Findings) != 2 {
		t.Fatalf("Evaluate findings = %d, want 2; %+v", len(report.Findings), report.Findings)
	}
}

func TestRunFailsCleanlyOnSourceError(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
	})
	cfg := DefaultConfig()
	cfg.Client = newMockClient(handler)
	cfg.KEVURL = "https://mock.test/kev.json"
	cfg.MaxRetries = 0
	cfg.RetryDelay = 0

	outPath := filepath.Join(t.TempDir(), "advisories.json")
	var stderr bytes.Buffer
	if err := run(context.Background(), []string{"-out", outPath}, cfg, &stderr); err == nil {
		t.Fatal("expected run() to fail on 503 response")
	}
	if _, err := os.Stat(outPath); !os.IsNotExist(err) {
		t.Fatalf("expected no output file on failure, stat err=%v", err)
	}
}

func TestMergeUpstreamAdvisoryKeepsPrimaryRanges(t *testing.T) {
	primary := advisories.Advisory{
		ID:       "CVE-2025-1234",
		Severity: "MEDIUM",
		Ranges:   []advisories.Range{{Introduced: "1.25.0", Fixed: "1.26.2"}},
	}
	secondary := advisories.Advisory{
		ID:        "CVE-2025-1234",
		Severity:  "HIGH",
		CVSS:      7.5,
		KEV:       true,
		Published: "2025-02-01",
		Ranges:    []advisories.Range{{Introduced: "0", Fixed: "1.27.0"}},
	}

	merged := mergeUpstreamAdvisory(primary, secondary)
	if len(merged.Ranges) != 1 || merged.Ranges[0] != (advisories.Range{Introduced: "1.25.0", Fixed: "1.26.2"}) {
		t.Fatalf("merged.Ranges = %+v, want only primary range", merged.Ranges)
	}
	if merged.Severity != "HIGH" || merged.CVSS != 7.5 || !merged.KEV || merged.Published != "2025-02-01" {
		t.Fatalf("metadata not merged: %+v", merged)
	}

	// When primary has no ranges, fall back to secondary ranges.
	noRangesPrimary := advisories.Advisory{ID: "CVE-2025-1234", Severity: "MEDIUM"}
	fallback := mergeUpstreamAdvisory(noRangesPrimary, secondary)
	if len(fallback.Ranges) != 1 || fallback.Ranges[0] != (advisories.Range{Introduced: "0", Fixed: "1.27.0"}) {
		t.Fatalf("fallback.Ranges = %+v, want secondary range", fallback.Ranges)
	}
}

func TestSanitizeAdvisoryURLs(t *testing.T) {
	if got := sanitizeHTTPURL("javascript:alert(1)"); got != "" {
		t.Errorf("sanitizeHTTPURL(javascript:) = %q, want empty", got)
	}
	if got := sanitizeHTTPURL("data:text/html,<script>"); got != "" {
		t.Errorf("sanitizeHTTPURL(data:) = %q, want empty", got)
	}
	if got := sanitizeHTTPURL("https://nginx.org/en/security_advisories.html"); got == "" {
		t.Errorf("sanitizeHTTPURL(https:) = empty, want preserved")
	}

	block := `<a href="javascript:alert(1)">advisory</a> <a href="/en/advisory.txt">details</a>`
	if got := extractNginxAdvisoryURL(block, "https://nginx.org/en/security_advisories.html"); got != "https://nginx.org/en/advisory.txt" {
		t.Errorf("extractNginxAdvisoryURL = %q, want https://nginx.org/en/advisory.txt", got)
	}

	vuln := osvVuln{
		ID: "CVE-2025-9999",
		References: []osvRef{
			{Type: "ADVISORY", URL: "javascript:alert(1)"},
			{Type: "WEB", URL: "https://example.com/advisory"},
		},
	}
	if got := extractOSVURL(vuln); got != "https://example.com/advisory" {
		t.Errorf("extractOSVURL = %q, want https://example.com/advisory", got)
	}
}
