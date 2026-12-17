package advisories

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"meow/internal/core/sys"
)

// Evaluate matches installed components and available upgrade candidates
// against feed, returning a sorted Report with findings, EOL notices, and summary counts.
func Evaluate(feed Feed, info sys.OSInfo, installed []InstalledComponent, candidates map[string]string, now time.Time) Report {
	report := Report{
		FeedGeneratedAt: feed.GeneratedAt,
		CheckedAt:       now,
		Findings:        []Finding{},
		EOL:             []EOLNotice{},
	}

	today := now.Format("2006-01-02")
	eco := DistroEcosystem(info)
	distroCmp := distroComparator(info)

	type eolKey struct {
		component string
		branch    string
	}
	seenEOL := make(map[eolKey]struct{})

	type findingKey struct {
		component string
		scope     string
		id        string
	}
	findingIdx := make(map[findingKey]int)

	addFinding := func(scope string, f Finding) {
		key := findingKey{component: f.Component, scope: scope, id: f.ID}
		if idx, exists := findingIdx[key]; exists {
			// Prefer a finding with a concrete fix available if one package has a candidate.
			if report.Findings[idx].Status != StatusFixAvailable && f.Status == StatusFixAvailable {
				report.Findings[idx] = f
			}
			return
		}
		findingIdx[key] = len(report.Findings)
		report.Findings = append(report.Findings, f)
	}

	for _, inst := range installed {
		comp := strings.ToLower(strings.TrimSpace(inst.Component))
		if comp == "" && isOpenSSLPackage(inst.Package) {
			comp = "openssl"
		}
		if comp == "" {
			continue
		}

		cand := ""
		if candidates != nil && inst.Package != "" {
			cand = strings.TrimSpace(candidates[inst.Package])
		}

		branch := resolveBranch(feed, comp, inst)
		isEOL := false
		if branch != "" {
			if eolDate, ok := feed.EOL[comp][branch]; ok && eolDate != "" && eolDate < today {
				isEOL = true
				ek := eolKey{component: comp, branch: branch}
				if _, seen := seenEOL[ek]; !seen {
					seenEOL[ek] = struct{}{}
					report.EOL = append(report.EOL, EOLNotice{
						Component: comp,
						Package:   inst.Package,
						Branch:    branch,
						Installed: inst.Version,
						EOLDate:   eolDate,
					})
				}
			}
		}

		if comp == "openssl" {
			if distroCmp == nil || eco == "" {
				continue
			}
			advs := lookupDistroAdvisories(feed.Distro[eco], inst.Package)
			for _, adv := range advs {
				if !distroAffected(inst.Version, adv.Fixed, distroCmp) {
					continue
				}
				status := resolveFindingStatus(cand, adv.Fixed, isEOL, distroCmp)
				addFinding("", Finding{
					Component: comp,
					Package:   inst.Package,
					Installed: inst.Version,
					Candidate: cand,
					ID:        adv.ID,
					Severity:  normalizeSeverity(adv.Severity),
					CVSS:      adv.CVSS,
					KEV:       adv.KEV,
					Summary:   adv.Summary,
					URL:       adv.URL,
					Fixed:     adv.Fixed,
					Status:    status,
				})
			}
			continue
		}

		instNorm := NormalizeUpstream(inst.Version)
		if instNorm == "" {
			continue
		}
		candNorm := NormalizeUpstream(cand)

		for _, adv := range feed.Upstream[comp] {
			matched, fixed := matchUpstreamRanges(instNorm, adv.Ranges)
			if !matched {
				continue
			}
			status := resolveFindingStatus(candNorm, fixed, isEOL, CompareUpstream)
			addFinding(instNorm, Finding{
				Component: comp,
				Package:   inst.Package,
				Installed: inst.Version,
				Candidate: cand,
				ID:        adv.ID,
				Severity:  normalizeSeverity(adv.Severity),
				CVSS:      adv.CVSS,
				KEV:       adv.KEV,
				Summary:   adv.Summary,
				URL:       adv.URL,
				Fixed:     fixed,
				Status:    status,
			})
		}
	}

	sortFindings(report.Findings)
	sortEOL(report.EOL)
	report.Summary = summarize(report.Findings, report.EOL)
	return report
}

func resolveBranch(feed Feed, comp string, inst InstalledComponent) string {
	if b := strings.TrimSpace(inst.Branch); b != "" {
		return b
	}
	norm := NormalizeUpstream(inst.Version)
	if norm == "" {
		return ""
	}
	parts := strings.Split(norm, ".")
	if len(parts) >= 2 {
		candidate := parts[0] + "." + parts[1]
		if _, ok := feed.EOL[comp][candidate]; ok {
			return candidate
		}
	}
	return ""
}

func matchUpstreamRanges(instNorm string, ranges []Range) (matched bool, fixed string) {
	for _, r := range ranges {
		intro := r.Introduced
		if intro == "" {
			intro = "0"
		}
		if CompareUpstream(instNorm, intro) < 0 {
			continue
		}
		if r.Fixed == "" || CompareUpstream(instNorm, r.Fixed) < 0 {
			if !matched {
				matched = true
				fixed = r.Fixed
			} else if r.Fixed != "" && (fixed == "" || CompareUpstream(r.Fixed, fixed) < 0) {
				fixed = r.Fixed
			}
		}
	}
	return matched, fixed
}

func resolveFindingStatus(cand, fixed string, isEOL bool, vercmp func(a, b string) int) Status {
	if cand != "" && fixed != "" && vercmp(cand, fixed) >= 0 {
		return StatusFixAvailable
	}
	if fixed == "" && isEOL {
		return StatusEOLBranch
	}
	return StatusNoFixYet
}

func distroComparator(info sys.OSInfo) func(a, b string) int {
	family := strings.ToLower(strings.TrimSpace(info.Family))
	if family == "" {
		switch strings.ToLower(strings.TrimSpace(info.ID)) {
		case "debian", "ubuntu":
			family = "debian"
		case "rhel", "almalinux", "rocky", "centos":
			family = "rhel"
		}
	}
	switch family {
	case "debian":
		return CompareDebian
	case "rhel":
		return CompareRPM
	default:
		return nil
	}
}

func isOpenSSLPackage(pkg string) bool {
	switch strings.ToLower(strings.TrimSpace(pkg)) {
	case "openssl", "libssl3", "libssl3t64", "openssl-libs", "libssl1.1":
		return true
	default:
		return false
	}
}

func normalizeDistroPackage(pkg string) string {
	p := strings.ToLower(strings.TrimSpace(pkg))
	if isOpenSSLPackage(p) {
		return "openssl"
	}
	return p
}

func lookupDistroAdvisories(pkgMap map[string][]DistroAdvisory, pkg string) []DistroAdvisory {
	if len(pkgMap) == 0 {
		return nil
	}
	norm := normalizeDistroPackage(pkg)
	raw := strings.ToLower(strings.TrimSpace(pkg))
	if norm == raw || raw == "" {
		return pkgMap[norm]
	}
	direct := pkgMap[raw]
	canonical := pkgMap[norm]
	if len(direct) == 0 {
		return canonical
	}
	if len(canonical) == 0 {
		return direct
	}
	out := make([]DistroAdvisory, 0, len(direct)+len(canonical))
	out = append(out, direct...)
	out = append(out, canonical...)
	return out
}

func distroAffected(installed, fixed string, vercmp func(a, b string) int) bool {
	if strings.TrimSpace(installed) == "" {
		return false
	}
	if fixed == "" {
		return true
	}
	return vercmp(installed, fixed) < 0
}

func normalizeSeverity(sev string) string {
	switch strings.ToUpper(strings.TrimSpace(sev)) {
	case "CRITICAL":
		return "CRITICAL"
	case "HIGH":
		return "HIGH"
	case "MEDIUM":
		return "MEDIUM"
	case "LOW":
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

func sortFindings(findings []Finding) {
	slices.SortStableFunc(findings, func(a, b Finding) int {
		if a.KEV != b.KEV {
			if a.KEV {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(severityRank(b.Severity), severityRank(a.Severity)); c != 0 {
			return c
		}
		if c := cmp.Compare(b.CVSS, a.CVSS); c != 0 {
			return c
		}
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Component, b.Component); c != 0 {
			return c
		}
		return cmp.Compare(a.Package, b.Package)
	})
}

func sortEOL(notices []EOLNotice) {
	slices.SortStableFunc(notices, func(a, b EOLNotice) int {
		if c := cmp.Compare(a.Component, b.Component); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Branch, b.Branch); c != 0 {
			return c
		}
		return cmp.Compare(a.Package, b.Package)
	})
}

func summarize(findings []Finding, eol []EOLNotice) Summary {
	s := Summary{
		EOL: len(eol),
	}
	for _, f := range findings {
		switch f.Severity {
		case "CRITICAL":
			s.Critical++
		case "HIGH":
			s.High++
		case "MEDIUM":
			s.Medium++
		case "LOW":
			s.Low++
		}
		if f.KEV {
			s.KEV++
		}
		if f.Status == StatusFixAvailable {
			s.FixAvailable++
		}
	}
	return s
}
