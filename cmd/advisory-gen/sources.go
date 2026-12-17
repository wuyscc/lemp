package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/advisories"
)

const (
	defaultKEVURL         = "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json"
	defaultNginxURL       = "https://nginx.org/en/security_advisories.html"
	defaultOSVURL         = "https://api.osv.dev/v1/query"
	defaultEOLURLTemplate = "https://endoflife.date/api/%s.json"
	maxResponseBytes      = 64 << 20 // 64 MiB safety cap per upstream feed
	maxOSVPages           = 50
	eolBooleanDate        = "1970-01-01"
)

// UpstreamTarget maps an OSV ecosystem/package pair to a canonical Feed.Upstream component.
type UpstreamTarget struct {
	OSVEcosystem string
	OSVPackage   string
	Component    string
}

// DistroTarget maps an OSV distro ecosystem/package pair to a canonical Feed.Distro key.
type DistroTarget struct {
	OSVEcosystem string
	FeedKey      string
	Package      string
	Family       string // "debian" or "rhel"
}

// Config configures the advisory feed generator endpoints, HTTP client, and targets.
type Config struct {
	Client          *http.Client
	KEVURL          string
	NginxURL        string
	OSVURL          string
	EOLURLTemplate  string
	EOLComponents   []string
	UpstreamTargets []UpstreamTarget
	DistroTargets   []DistroTarget
	Now             func() time.Time
	MaxRetries      int
	RetryDelay      time.Duration
}

// DefaultConfig returns the production configuration for advisory feed generation.
func DefaultConfig() Config {
	return Config{
		Client:         &http.Client{Timeout: 30 * time.Second},
		KEVURL:         defaultKEVURL,
		NginxURL:       defaultNginxURL,
		OSVURL:         defaultOSVURL,
		EOLURLTemplate: defaultEOLURLTemplate,
		EOLComponents:  []string{"php", "nginx", "mariadb", "mysql", "redis"},
		UpstreamTargets: []UpstreamTarget{
			{OSVEcosystem: "Bitnami", OSVPackage: "php", Component: "php"},
			{OSVEcosystem: "Bitnami", OSVPackage: "mariadb", Component: "mariadb"},
			{OSVEcosystem: "Bitnami", OSVPackage: "mysql", Component: "mysql"},
			{OSVEcosystem: "Bitnami", OSVPackage: "redis", Component: "redis"},
			{OSVEcosystem: "Bitnami", OSVPackage: "nginx", Component: "nginx"},
		},
		DistroTargets: []DistroTarget{
			{OSVEcosystem: "Debian:11", FeedKey: "debian:11", Package: "openssl", Family: "debian"},
			{OSVEcosystem: "Debian:12", FeedKey: "debian:12", Package: "openssl", Family: "debian"},
			{OSVEcosystem: "Debian:13", FeedKey: "debian:13", Package: "openssl", Family: "debian"},
			{OSVEcosystem: "Ubuntu:22.04", FeedKey: "ubuntu:22.04", Package: "openssl", Family: "debian"},
			{OSVEcosystem: "Ubuntu:24.04", FeedKey: "ubuntu:24.04", Package: "openssl", Family: "debian"},
			{OSVEcosystem: "AlmaLinux:8", FeedKey: "almalinux:8", Package: "openssl", Family: "rhel"},
			{OSVEcosystem: "AlmaLinux:9", FeedKey: "almalinux:9", Package: "openssl", Family: "rhel"},
			{OSVEcosystem: "Rocky Linux:8", FeedKey: "rocky:8", Package: "openssl", Family: "rhel"},
			{OSVEcosystem: "Rocky Linux:9", FeedKey: "rocky:9", Package: "openssl", Family: "rhel"},
		},
		Now:        func() time.Time { return time.Now().UTC() },
		MaxRetries: 2,
		RetryDelay: time.Second,
	}
}

func (cfg Config) withDefaults() Config {
	def := DefaultConfig()
	if cfg.Client == nil {
		cfg.Client = def.Client
	}
	if cfg.KEVURL == "" {
		cfg.KEVURL = def.KEVURL
	}
	if cfg.NginxURL == "" {
		cfg.NginxURL = def.NginxURL
	}
	if cfg.OSVURL == "" {
		cfg.OSVURL = def.OSVURL
	}
	if cfg.EOLURLTemplate == "" {
		cfg.EOLURLTemplate = def.EOLURLTemplate
	}
	if cfg.EOLComponents == nil {
		cfg.EOLComponents = def.EOLComponents
	}
	if cfg.UpstreamTargets == nil {
		cfg.UpstreamTargets = def.UpstreamTargets
	}
	if cfg.DistroTargets == nil {
		cfg.DistroTargets = def.DistroTargets
	}
	if cfg.Now == nil {
		cfg.Now = def.Now
	}
	return cfg
}

// Generate fetches all configured advisory sources, enriches KEV status,
// deduplicates and sorts entries deterministically, and returns the Feed.
func Generate(ctx context.Context, cfg Config) (advisories.Feed, error) {
	cfg = cfg.withDefaults()

	kevSet, err := fetchKEV(ctx, cfg)
	if err != nil {
		return advisories.Feed{}, fmt.Errorf("fetching CISA KEV: %w", err)
	}

	nginxAdvs, err := fetchNginxAdvisories(ctx, cfg)
	if err != nil {
		return advisories.Feed{}, fmt.Errorf("fetching Nginx advisories: %w", err)
	}

	feed := advisories.Feed{
		SchemaVersion: advisories.SchemaVersion,
		GeneratedAt:   cfg.Now().UTC().Truncate(time.Second),
		Upstream:      make(map[string][]advisories.Advisory),
		Distro:        make(map[string]map[string][]advisories.DistroAdvisory),
		EOL:           make(map[string]map[string]string),
	}

	if len(nginxAdvs) > 0 {
		feed.Upstream["nginx"] = append(feed.Upstream["nginx"], nginxAdvs...)
	}

	for _, target := range cfg.UpstreamTargets {
		vulns, err := queryOSV(ctx, cfg, target.OSVEcosystem, target.OSVPackage)
		if err != nil {
			return advisories.Feed{}, fmt.Errorf("querying OSV upstream %s/%s: %w", target.OSVEcosystem, target.OSVPackage, err)
		}
		converted := convertOSVUpstream(vulns, target, kevSet)
		if len(converted) > 0 {
			feed.Upstream[target.Component] = append(feed.Upstream[target.Component], converted...)
		}
	}

	for _, target := range cfg.DistroTargets {
		vulns, err := queryOSV(ctx, cfg, target.OSVEcosystem, target.Package)
		if err != nil {
			return advisories.Feed{}, fmt.Errorf("querying OSV distro %s/%s: %w", target.OSVEcosystem, target.Package, err)
		}
		converted := convertOSVDistro(vulns, target, kevSet)
		if len(converted) > 0 {
			if feed.Distro[target.FeedKey] == nil {
				feed.Distro[target.FeedKey] = make(map[string][]advisories.DistroAdvisory)
			}
			feed.Distro[target.FeedKey][target.Package] = append(feed.Distro[target.FeedKey][target.Package], converted...)
		}
	}

	for _, comp := range cfg.EOLComponents {
		cycles, err := fetchEOL(ctx, cfg, comp)
		if err != nil {
			return advisories.Feed{}, fmt.Errorf("fetching EOL for %s: %w", comp, err)
		}
		if len(cycles) > 0 {
			feed.EOL[comp] = cycles
		}
	}

	normalizeFeed(&feed, cfg.DistroTargets, kevSet)
	return feed, nil
}

func normalizeFeed(feed *advisories.Feed, distroTargets []DistroTarget, kevSet map[string]bool) {
	for comp, list := range feed.Upstream {
		merged := make(map[string]advisories.Advisory, len(list))
		for _, adv := range list {
			adv.Severity = normalizeSeverity(adv.Severity)
			if kevSet[strings.ToUpper(adv.ID)] {
				adv.KEV = true
			}
			adv.Ranges = normalizeRanges(adv.Ranges)
			if existing, ok := merged[adv.ID]; ok {
				merged[adv.ID] = mergeUpstreamAdvisory(existing, adv)
			} else {
				merged[adv.ID] = adv
			}
		}
		out := make([]advisories.Advisory, 0, len(merged))
		for _, adv := range merged {
			out = append(out, adv)
		}
		slices.SortFunc(out, func(a, b advisories.Advisory) int {
			return cmp.Compare(a.ID, b.ID)
		})
		if len(out) == 0 {
			delete(feed.Upstream, comp)
		} else {
			feed.Upstream[comp] = out
		}
	}

	familyByKey := make(map[string]string, len(distroTargets))
	for _, t := range distroTargets {
		familyByKey[t.FeedKey] = t.Family
	}

	for eco, pkgMap := range feed.Distro {
		vercmp := distroComparatorForFamily(familyByKey[eco], eco)
		for pkg, list := range pkgMap {
			merged := make(map[string]advisories.DistroAdvisory, len(list))
			for _, adv := range list {
				adv.Severity = normalizeSeverity(adv.Severity)
				if kevSet[strings.ToUpper(adv.ID)] {
					adv.KEV = true
				}
				if existing, ok := merged[adv.ID]; ok {
					merged[adv.ID] = mergeDistroAdvisory(existing, adv, vercmp)
				} else {
					merged[adv.ID] = adv
				}
			}
			out := make([]advisories.DistroAdvisory, 0, len(merged))
			for _, adv := range merged {
				out = append(out, adv)
			}
			slices.SortFunc(out, func(a, b advisories.DistroAdvisory) int {
				return cmp.Compare(a.ID, b.ID)
			})
			if len(out) == 0 {
				delete(pkgMap, pkg)
			} else {
				pkgMap[pkg] = out
			}
		}
		if len(pkgMap) == 0 {
			delete(feed.Distro, eco)
		}
	}
}

func distroComparatorForFamily(family, eco string) func(a, b string) int {
	if family == "" {
		if strings.HasPrefix(eco, "debian:") || strings.HasPrefix(eco, "ubuntu:") {
			family = "debian"
		} else {
			family = "rhel"
		}
	}
	if family == "debian" {
		return advisories.CompareDebian
	}
	return advisories.CompareRPM
}

func mergeUpstreamAdvisory(a, b advisories.Advisory) advisories.Advisory {
	out := a
	if severityRank(b.Severity) > severityRank(a.Severity) {
		out.Severity = b.Severity
	}
	if b.CVSS > out.CVSS {
		out.CVSS = b.CVSS
	}
	out.KEV = a.KEV || b.KEV
	if out.Summary == "" {
		out.Summary = b.Summary
	}
	if out.URL == "" {
		out.URL = b.URL
	}
	if out.Published == "" {
		out.Published = b.Published
	}
	if len(a.Ranges) > 0 {
		out.Ranges = normalizeRanges(slices.Clone(a.Ranges))
	} else {
		out.Ranges = normalizeRanges(slices.Clone(b.Ranges))
	}
	return out
}

func mergeDistroAdvisory(a, b advisories.DistroAdvisory, vercmp func(a, b string) int) advisories.DistroAdvisory {
	out := a
	if severityRank(b.Severity) > severityRank(a.Severity) {
		out.Severity = b.Severity
	}
	if b.CVSS > out.CVSS {
		out.CVSS = b.CVSS
	}
	out.KEV = a.KEV || b.KEV
	if out.Summary == "" {
		out.Summary = b.Summary
	}
	if out.URL == "" {
		out.URL = b.URL
	}
	if out.Published == "" {
		out.Published = b.Published
	}
	if out.Fixed == "" {
		out.Fixed = b.Fixed
	} else if b.Fixed != "" && vercmp(b.Fixed, out.Fixed) > 0 {
		out.Fixed = b.Fixed
	}
	return out
}

func normalizeRanges(in []advisories.Range) []advisories.Range {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[advisories.Range]struct{}, len(in))
	out := make([]advisories.Range, 0, len(in))
	for _, r := range in {
		if _, ok := seen[r]; ok {
			continue
		}
		seen[r] = struct{}{}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b advisories.Range) int {
		if c := advisories.CompareUpstream(a.Introduced, b.Introduced); c != 0 {
			return c
		}
		if c := advisories.CompareUpstream(a.Fixed, b.Fixed); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Introduced, b.Introduced); c != 0 {
			return c
		}
		return cmp.Compare(a.Fixed, b.Fixed)
	})
	return out
}

// --- HTTP helpers ---

func doRequest(ctx context.Context, cfg Config, method, rawURL string, body []byte) ([]byte, error) {
	var lastErr error
	attempts := max(cfg.MaxRetries, 0) + 1

	for attempt := range attempts {
		if attempt > 0 && cfg.RetryDelay > 0 {
			timer := time.NewTimer(cfg.RetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}

		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "meow-lemp-advisory-gen/1.0")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json")
		}

		resp, err := cfg.Client.Do(req)
		if err != nil {
			lastErr = err
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			continue
		}

		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = fmt.Errorf("reading %s: %w", rawURL, readErr)
			continue
		}
		if len(raw) > maxResponseBytes {
			return nil, fmt.Errorf("response from %s exceeded %d bytes", rawURL, maxResponseBytes)
		}
		if resp.StatusCode == http.StatusOK {
			return raw, nil
		}

		lastErr = fmt.Errorf("%s %s returned %s", method, rawURL, resp.Status)
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
			return nil, lastErr
		}
	}

	return nil, lastErr
}

// --- CISA KEV ---

func fetchKEV(ctx context.Context, cfg Config) (map[string]bool, error) {
	raw, err := doRequest(ctx, cfg, http.MethodGet, cfg.KEVURL, nil)
	if err != nil {
		return nil, err
	}
	return parseKEV(raw)
}

func parseKEV(raw []byte) (map[string]bool, error) {
	var payload struct {
		Vulnerabilities []struct {
			CVEID string `json:"cveID"`
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("decoding KEV JSON: %w", err)
	}
	out := make(map[string]bool, len(payload.Vulnerabilities))
	for _, v := range payload.Vulnerabilities {
		id := strings.ToUpper(strings.TrimSpace(v.CVEID))
		if id != "" {
			out[id] = true
		}
	}
	return out, nil
}

// --- Nginx security advisories ---

var (
	reLiStart   = regexp.MustCompile(`(?is)<li\b[^>]*>`)
	reLiEnd     = regexp.MustCompile(`(?is)</li>`)
	reAnchor    = regexp.MustCompile(`(?is)<a\b[^>]*\bhref\s*=\s*["']([^"']+)["'][^>]*>(.*?)</a>`)
	reLineBreak = regexp.MustCompile(`(?is)<\s*(?:br\s*/?|/p|p)\b[^>]*>`)
	reHTMLTag   = regexp.MustCompile(`(?s)<[^>]*>`)
	reCVE       = regexp.MustCompile(`\bCVE-\d{4}-\d{4,}\b`)
	reSeverity  = regexp.MustCompile(`(?i)^severity:\s*([a-z]+)`)
	reSpaces    = regexp.MustCompile(`\s+`)
	reParens    = regexp.MustCompile(`\([^)]*\)`)
)

func fetchNginxAdvisories(ctx context.Context, cfg Config) ([]advisories.Advisory, error) {
	raw, err := doRequest(ctx, cfg, http.MethodGet, cfg.NginxURL, nil)
	if err != nil {
		return nil, err
	}
	return parseNginxHTML(raw, cfg.NginxURL)
}

func parseNginxHTML(raw []byte, pageURL string) ([]advisories.Advisory, error) {
	content := string(raw)
	starts := reLiStart.FindAllStringIndex(content, -1)
	if len(starts) == 0 {
		return nil, errors.New("no advisory list items found in nginx HTML")
	}

	var out []advisories.Advisory
	for i, loc := range starts {
		end := len(content)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		block := content[loc[1]:end]
		if closeLoc := reLiEnd.FindStringIndex(block); closeLoc != nil {
			block = block[:closeLoc[0]]
		}

		// Skip outer list wrappers that contain nested <li> blocks.
		if reLiStart.MatchString(block) {
			continue
		}

		cves := uniqueStrings(reCVE.FindAllString(strings.ToUpper(block), -1))
		if len(cves) == 0 {
			continue
		}

		advURL := extractNginxAdvisoryURL(block, pageURL)
		lines := htmlBlockToLines(block)

		var (
			summaryParts []string
			severity     = "UNKNOWN"
			vulnSpec     string
			notVulnSpec  string
			sawMeta      bool
		)

		for _, line := range lines {
			lower := strings.ToLower(line)
			switch {
			case reSeverity.MatchString(line):
				sawMeta = true
				m := reSeverity.FindStringSubmatch(line)
				if len(m) == 2 {
					severity = normalizeNginxSeverity(m[1])
				}
			case strings.HasPrefix(lower, "not vulnerable:"):
				sawMeta = true
				notVulnSpec = strings.TrimSpace(line[len("not vulnerable:"):])
			case strings.HasPrefix(lower, "vulnerable:"):
				sawMeta = true
				vulnSpec = strings.TrimSpace(line[len("vulnerable:"):])
			case strings.EqualFold(line, "advisory"):
				sawMeta = true
			case reCVE.MatchString(strings.ToUpper(line)) && isCVEOnlyLine(line):
				sawMeta = true
			default:
				if !sawMeta {
					summaryParts = append(summaryParts, line)
				}
			}
		}

		if vulnSpec == "" && notVulnSpec == "" {
			continue
		}

		summary := collapseSpaces(strings.Join(summaryParts, " "))
		if strings.Contains(strings.ToLower(summary), "nginx/windows") {
			continue
		}

		ranges := parseNginxRanges(vulnSpec, notVulnSpec)
		if len(ranges) == 0 {
			continue
		}

		for _, cve := range cves {
			out = append(out, advisories.Advisory{
				ID:       cve,
				Severity: severity,
				Summary:  summary,
				URL:      advURL,
				Ranges:   slices.Clone(ranges),
			})
		}
	}

	return out, nil
}

func htmlBlockToLines(block string) []string {
	s := reLineBreak.ReplaceAllString(block, "\n")
	s = reHTMLTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	rawLines := strings.Split(s, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		cleaned := collapseSpaces(line)
		if cleaned != "" {
			lines = append(lines, cleaned)
		}
	}
	return lines
}

func isCVEOnlyLine(line string) bool {
	stripped := reCVE.ReplaceAllString(strings.ToUpper(line), "")
	stripped = strings.Trim(stripped, " ,;:/-")
	return stripped == ""
}

func sanitizeHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return raw
	default:
		return ""
	}
}

func extractNginxAdvisoryURL(block, pageURL string) string {
	base, _ := url.Parse(pageURL)
	matches := reAnchor.FindAllStringSubmatch(block, -1)

	var fallback string
	for _, m := range matches {
		href := strings.TrimSpace(html.UnescapeString(m[1]))
		if href == "" {
			continue
		}
		if base != nil {
			if ref, err := url.Parse(href); err == nil {
				href = base.ResolveReference(ref).String()
			}
		}
		href = sanitizeHTTPURL(href)
		if href == "" {
			continue
		}
		label := strings.ToLower(collapseSpaces(reHTMLTag.ReplaceAllString(m[2], "")))
		lowerHref := strings.ToLower(href)
		if strings.Contains(lowerHref, "mailman.nginx.org") || strings.Contains(lowerHref, "nginx.org") || label == "advisory" {
			return href
		}
		if fallback == "" {
			fallback = href
		}
	}
	if fallback != "" {
		return fallback
	}
	return sanitizeHTTPURL(pageURL)
}

func normalizeNginxSeverity(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "critical":
		return "CRITICAL"
	case "high", "major":
		return "HIGH"
	case "medium":
		return "MEDIUM"
	case "low", "minor":
		return "LOW"
	default:
		return "UNKNOWN"
	}
}

type versionSpan struct {
	start string
	end   string // empty means unbounded
}

func parseNginxRanges(vulnSpec, notVulnSpec string) []advisories.Range {
	type safeSpan struct {
		start string
		end   string // empty means unbounded
	}

	var (
		fixCandidates []string
		safeSpans     []safeSpan
	)

	cleanedNotVuln := reParens.ReplaceAllString(notVulnSpec, "")
	for tok := range strings.SplitSeq(cleanedNotVuln, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" || strings.EqualFold(tok, "none") {
			continue
		}
		if strings.HasSuffix(tok, "+") {
			v := advisories.NormalizeUpstream(strings.TrimSuffix(tok, "+"))
			if v == "" {
				continue
			}
			fixCandidates = append(fixCandidates, v)
			safeSpans = append(safeSpans, safeSpan{
				start: v,
				end:   nextMinorVersion(v),
			})
			continue
		}
		if lo, hi, ok := strings.Cut(tok, "-"); ok {
			start := advisories.NormalizeUpstream(lo)
			end := advisories.NormalizeUpstream(hi)
			if start != "" && end != "" {
				fixCandidates = append(fixCandidates, start)
				safeSpans = append(safeSpans, safeSpan{
					start: start,
					end:   bumpLastSegment(end),
				})
			}
			continue
		}
		if v := advisories.NormalizeUpstream(tok); v != "" {
			fixCandidates = append(fixCandidates, v)
			safeSpans = append(safeSpans, safeSpan{
				start: v,
				end:   nextMinorVersion(v),
			})
		}
	}

	slices.SortFunc(fixCandidates, advisories.CompareUpstream)

	cleanedVuln := reParens.ReplaceAllString(vulnSpec, "")
	var spans []versionSpan
	for tok := range strings.SplitSeq(cleanedVuln, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.EqualFold(tok, "all") {
			fixed := ""
			if len(fixCandidates) > 0 {
				fixed = fixCandidates[len(fixCandidates)-1]
			}
			spans = append(spans, versionSpan{start: "0", end: fixed})
			continue
		}

		var loRaw, hiRaw string
		if lo, hi, ok := strings.Cut(tok, "-"); ok {
			loRaw, hiRaw = lo, hi
		} else {
			loRaw, hiRaw = tok, tok
		}
		intro := advisories.NormalizeUpstream(loRaw)
		lastVuln := advisories.NormalizeUpstream(hiRaw)
		if intro == "" || lastVuln == "" {
			continue
		}
		fixed := pickFixForUpperBound(lastVuln, fixCandidates)
		spans = append(spans, versionSpan{start: intro, end: fixed})
	}

	for _, safe := range safeSpans {
		var next []versionSpan
		for _, sp := range spans {
			next = append(next, subtractSafeSpan(sp, safe.start, safe.end)...)
		}
		spans = next
	}

	ranges := make([]advisories.Range, 0, len(spans))
	for _, sp := range spans {
		if sp.end != "" && advisories.CompareUpstream(sp.start, sp.end) >= 0 {
			continue
		}
		ranges = append(ranges, advisories.Range{
			Introduced: sp.start,
			Fixed:      sp.end,
		})
	}
	return normalizeRanges(ranges)
}

func pickFixForUpperBound(lastVuln string, fixCandidates []string) string {
	branch := majorMinor(lastVuln)
	for _, f := range fixCandidates {
		if majorMinor(f) == branch && advisories.CompareUpstream(f, lastVuln) > 0 {
			return f
		}
	}
	for _, f := range fixCandidates {
		if advisories.CompareUpstream(f, lastVuln) > 0 {
			return f
		}
	}
	return ""
}

func subtractSafeSpan(sp versionSpan, safeStart, safeEnd string) []versionSpan {
	if sp.end != "" && advisories.CompareUpstream(safeStart, sp.end) >= 0 {
		return []versionSpan{sp}
	}
	if safeEnd != "" && advisories.CompareUpstream(safeEnd, sp.start) <= 0 {
		return []versionSpan{sp}
	}

	var out []versionSpan
	if advisories.CompareUpstream(sp.start, safeStart) < 0 {
		out = append(out, versionSpan{start: sp.start, end: safeStart})
	}
	if safeEnd != "" && (sp.end == "" || advisories.CompareUpstream(safeEnd, sp.end) < 0) {
		out = append(out, versionSpan{start: safeEnd, end: sp.end})
	}
	return out
}

func majorMinor(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return v
	}
	return parts[0] + "." + parts[1]
}

func nextMinorVersion(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return ""
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return ""
	}
	return parts[0] + "." + strconv.Itoa(minor+1) + ".0"
}

func bumpLastSegment(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) == 0 {
		return ""
	}
	last, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return ""
	}
	parts[len(parts)-1] = strconv.Itoa(last + 1)
	return strings.Join(parts, ".")
}

// --- OSV.dev ---

type osvQueryRequest struct {
	Package   osvPackage `json:"package"`
	PageToken string     `json:"page_token,omitempty"`
}

type osvPackage struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
}

type osvQueryResponse struct {
	Vulns         []osvVuln `json:"vulns"`
	NextPageToken string    `json:"next_page_token"`
}

type osvVuln struct {
	ID         string        `json:"id"`
	Aliases    []string      `json:"aliases"`
	Upstream   []string      `json:"upstream"`
	Summary    string        `json:"summary"`
	Details    string        `json:"details"`
	Published  string        `json:"published"`
	Severity   []osvSeverity `json:"severity"`
	References []osvRef      `json:"references"`
	Affected   []osvAffected `json:"affected"`

	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
}

type osvSeverity struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

type osvRef struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type osvAffected struct {
	Package           osvPackage  `json:"package"`
	Ranges            []osvRange  `json:"ranges"`
	EcosystemSpecific struct {
		Severity string `json:"severity"`
		Urgency  string `json:"urgency"`
		Status   string `json:"status"`
	} `json:"ecosystem_specific"`
}

type osvRange struct {
	Type   string     `json:"type"`
	Events []osvEvent `json:"events"`
}

type osvEvent struct {
	Introduced   string `json:"introduced"`
	Fixed        string `json:"fixed"`
	LastAffected string `json:"last_affected"`
}

func queryOSV(ctx context.Context, cfg Config, ecosystem, pkg string) ([]osvVuln, error) {
	var (
		all       []osvVuln
		pageToken string
	)
	for range maxOSVPages {
		reqBody, err := json.Marshal(osvQueryRequest{
			Package: osvPackage{
				Ecosystem: ecosystem,
				Name:      pkg,
			},
			PageToken: pageToken,
		})
		if err != nil {
			return nil, err
		}
		raw, err := doRequest(ctx, cfg, http.MethodPost, cfg.OSVURL, reqBody)
		if err != nil {
			return nil, err
		}
		var page osvQueryResponse
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("decoding OSV response: %w", err)
		}
		all = append(all, page.Vulns...)
		if page.NextPageToken == "" {
			return all, nil
		}
		pageToken = page.NextPageToken
	}
	return nil, fmt.Errorf("OSV pagination exceeded %d pages for %s/%s", maxOSVPages, ecosystem, pkg)
}

func convertOSVUpstream(vulns []osvVuln, target UpstreamTarget, kevSet map[string]bool) []advisories.Advisory {
	var out []advisories.Advisory
	for _, v := range vulns {
		var ranges []advisories.Range
		var affSev string
		for _, aff := range v.Affected {
			if !strings.EqualFold(aff.Package.Ecosystem, target.OSVEcosystem) ||
				!strings.EqualFold(aff.Package.Name, target.OSVPackage) {
				continue
			}
			if affSev == "" {
				affSev = fallbackAffectedSeverity(aff)
			}
			for _, r := range aff.Ranges {
				if r.Type != "SEMVER" && r.Type != "ECOSYSTEM" {
					continue
				}
				ranges = append(ranges, parseOSVUpstreamEvents(r.Events)...)
			}
		}
		ranges = normalizeRanges(ranges)
		if len(ranges) == 0 {
			continue
		}

		ids, isKEV := extractOSVIDsAndKEV(v, kevSet)
		cvss, sev := extractOSVSeverity(v, affSev)
		summary := extractOSVSummary(v)
		refURL := extractOSVURL(v)
		published := formatOSVDate(v.Published)

		for _, id := range ids {
			out = append(out, advisories.Advisory{
				ID:        id,
				Severity:  sev,
				CVSS:      cvss,
				KEV:       isKEV,
				Summary:   summary,
				URL:       refURL,
				Published: published,
				Ranges:    slices.Clone(ranges),
			})
		}
	}
	return out
}

func parseOSVUpstreamEvents(events []osvEvent) []advisories.Range {
	var (
		out      []advisories.Range
		inRange  bool
		intro    string
		unusable bool
	)
	for _, ev := range events {
		switch {
		case ev.Introduced != "":
			if inRange && !unusable {
				out = append(out, advisories.Range{Introduced: intro})
			}
			inRange = true
			unusable = false
			if ev.Introduced == "0" {
				intro = "0"
			} else {
				norm := advisories.NormalizeUpstream(ev.Introduced)
				if norm == "" {
					unusable = true
				} else {
					intro = norm
				}
			}
		case ev.Fixed != "":
			if !inRange {
				continue
			}
			if !unusable {
				fixed := advisories.NormalizeUpstream(ev.Fixed)
				if fixed != "" {
					out = append(out, advisories.Range{Introduced: intro, Fixed: fixed})
				}
			}
			inRange = false
			unusable = false
		case ev.LastAffected != "":
			// Without a concrete Fixed version, closing on LastAffected cannot be
			// represented faithfully as half-open [Introduced, Fixed), so skip it
			// rather than emitting an unbounded range across newer branches.
			inRange = false
			unusable = false
		}
	}
	if inRange && !unusable {
		out = append(out, advisories.Range{Introduced: intro})
	}
	return out
}

func convertOSVDistro(vulns []osvVuln, target DistroTarget, kevSet map[string]bool) []advisories.DistroAdvisory {
	vercmp := distroComparatorForFamily(target.Family, target.FeedKey)
	var out []advisories.DistroAdvisory

	for _, v := range vulns {
		var (
			hasRange bool
			hasFix   bool
			bestFix  string
			affSev   string
		)
		for _, aff := range v.Affected {
			if !strings.EqualFold(aff.Package.Ecosystem, target.OSVEcosystem) ||
				!strings.EqualFold(aff.Package.Name, target.Package) {
				continue
			}
			if strings.EqualFold(aff.EcosystemSpecific.Status, "not-affected") ||
				strings.EqualFold(aff.EcosystemSpecific.Urgency, "unimportant") {
				continue
			}
			if affSev == "" {
				affSev = fallbackAffectedSeverity(aff)
			}
			for _, r := range aff.Ranges {
				if r.Type != "ECOSYSTEM" && r.Type != "SEMVER" {
					continue
				}
				sawIntro := false
				for _, ev := range r.Events {
					if ev.Introduced != "" {
						sawIntro = true
						hasRange = true
					}
					if ev.Fixed != "" && sawIntro {
						if !hasFix || vercmp(ev.Fixed, bestFix) > 0 {
							bestFix = ev.Fixed
							hasFix = true
						}
					}
				}
			}
		}
		if !hasRange {
			continue
		}

		ids, isKEV := extractOSVIDsAndKEV(v, kevSet)
		cvss, sev := extractOSVSeverity(v, affSev)
		summary := extractOSVSummary(v)
		refURL := extractOSVURL(v)
		published := formatOSVDate(v.Published)

		for _, id := range ids {
			out = append(out, advisories.DistroAdvisory{
				ID:        id,
				Severity:  sev,
				CVSS:      cvss,
				KEV:       isKEV,
				Summary:   summary,
				URL:       refURL,
				Published: published,
				Fixed:     bestFix,
			})
		}
	}
	return out
}

func extractOSVIDsAndKEV(v osvVuln, kevSet map[string]bool) ([]string, bool) {
	var cves []string
	seen := make(map[string]struct{})
	isKEV := false

	check := func(raw string) {
		up := strings.ToUpper(strings.TrimSpace(raw))
		if up == "" {
			return
		}
		if kevSet[up] {
			isKEV = true
		}
		for _, match := range reCVE.FindAllString(up, -1) {
			if kevSet[match] {
				isKEV = true
			}
			if _, ok := seen[match]; !ok {
				seen[match] = struct{}{}
				cves = append(cves, match)
			}
		}
	}

	check(v.ID)
	for _, a := range v.Aliases {
		check(a)
	}
	for _, u := range v.Upstream {
		check(u)
	}

	if len(cves) > 0 {
		slices.Sort(cves)
		return cves, isKEV
	}
	return []string{strings.TrimSpace(v.ID)}, isKEV
}

func extractOSVSeverity(v osvVuln, affFallback string) (float64, string) {
	var bestCVSS float64
	for _, s := range v.Severity {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(s.Score)), "CVSS:3.") {
			if score, ok := parseCVSSv3BaseScore(s.Score); ok {
				if score > bestCVSS {
					bestCVSS = score
				}
			}
		}
	}
	if bestCVSS > 0 {
		return bestCVSS, severityFromCVSS(bestCVSS)
	}

	if sev := normalizeSeverity(v.DatabaseSpecific.Severity); sev != "UNKNOWN" {
		return 0, sev
	}
	if sev := normalizeSeverity(affFallback); sev != "UNKNOWN" {
		return 0, sev
	}
	return 0, "UNKNOWN"
}

func fallbackAffectedSeverity(aff osvAffected) string {
	if s := normalizeSeverity(aff.EcosystemSpecific.Severity); s != "UNKNOWN" {
		return s
	}
	return normalizeSeverity(aff.EcosystemSpecific.Urgency)
}

func extractOSVSummary(v osvVuln) string {
	if s := collapseSpaces(v.Summary); s != "" {
		return s
	}
	details := collapseSpaces(v.Details)
	if details == "" {
		return ""
	}
	const maxLen = 160
	if len(details) <= maxLen {
		return details
	}
	cut := details[:maxLen]
	if idx := strings.LastIndexByte(cut, ' '); idx > maxLen/2 {
		cut = cut[:idx]
	}
	return strings.TrimSpace(cut) + "..."
}

func extractOSVURL(v osvVuln) string {
	priority := []string{"ADVISORY", "WEB", "FIX", "REPORT"}
	for _, want := range priority {
		for _, r := range v.References {
			if strings.EqualFold(r.Type, want) {
				if u := sanitizeHTTPURL(r.URL); u != "" {
					return u
				}
			}
		}
	}
	for _, r := range v.References {
		if u := sanitizeHTTPURL(r.URL); u != "" {
			return u
		}
	}
	if v.ID != "" {
		return "https://osv.dev/vulnerability/" + url.PathEscape(v.ID)
	}
	return ""
}

func formatOSVDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 10 {
		prefix := raw[:10]
		if _, err := time.Parse("2006-01-02", prefix); err == nil {
			return prefix
		}
	}
	return ""
}

// --- CVSS v3.0 / v3.1 Base Score ---

func parseCVSSv3BaseScore(vector string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(vector), "/")
	if len(parts) < 9 || (!strings.HasPrefix(parts[0], "CVSS:3.0") && !strings.HasPrefix(parts[0], "CVSS:3.1")) {
		return 0, false
	}

	metrics := make(map[string]string, 8)
	for _, p := range parts[1:] {
		k, val, ok := strings.Cut(p, ":")
		if ok {
			metrics[k] = val
		}
	}

	av, ok1 := map[string]float64{"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.20}[metrics["AV"]]
	ac, ok2 := map[string]float64{"L": 0.77, "H": 0.44}[metrics["AC"]]
	ui, ok3 := map[string]float64{"N": 0.85, "R": 0.62}[metrics["UI"]]
	scope := metrics["S"]
	c, ok4 := map[string]float64{"H": 0.56, "L": 0.22, "N": 0.0}[metrics["C"]]
	i, ok5 := map[string]float64{"H": 0.56, "L": 0.22, "N": 0.0}[metrics["I"]]
	a, ok6 := map[string]float64{"H": 0.56, "L": 0.22, "N": 0.0}[metrics["A"]]
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || (scope != "U" && scope != "C") {
		return 0, false
	}

	var pr float64
	switch metrics["PR"] {
	case "N":
		pr = 0.85
	case "L":
		if scope == "C" {
			pr = 0.68
		} else {
			pr = 0.62
		}
	case "H":
		if scope == "C" {
			pr = 0.50
		} else {
			pr = 0.27
		}
	default:
		return 0, false
	}

	iss := 1.0 - (1.0-c)*(1.0-i)*(1.0-a)
	var impact float64
	if scope == "U" {
		impact = 6.42 * iss
	} else {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	}
	if impact <= 0 {
		return 0, true
	}

	exploitability := 8.22 * av * ac * pr * ui
	var raw float64
	if scope == "U" {
		raw = min(impact+exploitability, 10.0)
	} else {
		raw = min(1.08*(impact+exploitability), 10.0)
	}
	return cvssRoundup(raw), true
}

func cvssRoundup(input float64) float64 {
	intInput := int(math.Round(input * 100000))
	if intInput%10000 == 0 {
		return float64(intInput) / 100000.0
	}
	return float64(intInput/10000+1) / 10.0
}

func severityFromCVSS(score float64) string {
	switch {
	case score >= 9.0:
		return "CRITICAL"
	case score >= 7.0:
		return "HIGH"
	case score >= 4.0:
		return "MEDIUM"
	case score > 0:
		return "LOW"
	default:
		return "UNKNOWN"
	}
}

// --- endoflife.date ---

func fetchEOL(ctx context.Context, cfg Config, component string) (map[string]string, error) {
	rawURL := fmt.Sprintf(cfg.EOLURLTemplate, url.PathEscape(component))
	raw, err := doRequest(ctx, cfg, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return parseEOL(raw)
}

func parseEOL(raw []byte) (map[string]string, error) {
	var cycles []struct {
		Cycle json.RawMessage `json:"cycle"`
		EOL   json.RawMessage `json:"eol"`
	}
	if err := json.Unmarshal(raw, &cycles); err != nil {
		return nil, fmt.Errorf("decoding endoflife.date JSON: %w", err)
	}

	out := make(map[string]string)
	for _, c := range cycles {
		cycle := decodeJSONStringOrNumber(c.Cycle)
		if cycle == "" {
			continue
		}
		if eolDate, ok := decodeEOLField(c.EOL); ok {
			out[cycle] = eolDate
		}
	}
	return out, nil
}

func decodeJSONStringOrNumber(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return strings.TrimSpace(n.String())
	}
	return ""
}

func decodeEOLField(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return eolBooleanDate, true
		}
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		switch strings.ToLower(s) {
		case "", "false":
			return "", false
		case "true":
			return eolBooleanDate, true
		default:
			if _, err := time.Parse("2006-01-02", s); err == nil {
				return s, true
			}
		}
	}
	return "", false
}

// --- Shared utilities ---

func normalizeSeverity(sev string) string {
	switch strings.ToUpper(strings.TrimSpace(sev)) {
	case "CRITICAL":
		return "CRITICAL"
	case "HIGH", "IMPORTANT":
		return "HIGH"
	case "MEDIUM", "MODERATE":
		return "MEDIUM"
	case "LOW", "MINOR":
		return "LOW"
	default:
		return "UNKNOWN"
	}
}

func severityRank(sev string) int {
	switch normalizeSeverity(sev) {
	case "CRITICAL":
		return 4
	case "HIGH":
		return 3
	case "MEDIUM":
		return 2
	case "LOW":
		return 1
	default:
		return 0
	}
}

func collapseSpaces(s string) string {
	return strings.TrimSpace(reSpaces.ReplaceAllString(s, " "))
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
