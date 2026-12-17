// Package advisories provides the core CVE advisory feed schema, pure-Go
// version comparators, local feed cache with ETag sync, and component matcher.
package advisories

import "time"

const (
	// SchemaVersion is the supported advisory feed schema version.
	SchemaVersion = 1

	// DefaultFeedURL is the default location of the published advisory feed.
	DefaultFeedURL = "https://raw.githubusercontent.com/wuyscc/lemp/advisories/advisories.json"

	// FreshFor is the duration a cached advisory feed is considered fresh.
	FreshFor = 24 * time.Hour
)

// Feed represents the published CVE and EOL advisory dataset.
type Feed struct {
	SchemaVersion int                                    `json:"schema_version"`
	GeneratedAt   time.Time                              `json:"generated_at"`
	Upstream      map[string][]Advisory                  `json:"upstream,omitempty"`
	Distro        map[string]map[string][]DistroAdvisory `json:"distro,omitempty"`
	EOL           map[string]map[string]string           `json:"eol,omitempty"`
}

// Range describes a half-open affected upstream version interval [Introduced, Fixed).
type Range struct {
	Introduced string `json:"introduced,omitempty"`
	Fixed      string `json:"fixed,omitempty"`
}

// Advisory describes an upstream CVE affecting a component's version ranges.
type Advisory struct {
	ID        string  `json:"id"`
	Severity  string  `json:"severity"`
	CVSS      float64 `json:"cvss,omitempty"`
	KEV       bool    `json:"kev,omitempty"`
	Summary   string  `json:"summary,omitempty"`
	URL       string  `json:"url,omitempty"`
	Published string  `json:"published,omitempty"`
	Ranges    []Range `json:"ranges,omitempty"`
}

// DistroAdvisory describes a distribution-tracked CVE with a distro-native fixed version.
type DistroAdvisory struct {
	ID        string  `json:"id"`
	Severity  string  `json:"severity"`
	CVSS      float64 `json:"cvss,omitempty"`
	KEV       bool    `json:"kev,omitempty"`
	Summary   string  `json:"summary,omitempty"`
	URL       string  `json:"url,omitempty"`
	Published string  `json:"published,omitempty"`
	Fixed     string  `json:"fixed,omitempty"`
}

// InstalledComponent describes an installed software component and package on the host.
type InstalledComponent struct {
	Component string `json:"component"`
	Package   string `json:"package"`
	Version   string `json:"version"`
	Branch    string `json:"branch,omitempty"`
}

// Candidate describes an available package upgrade candidate.
type Candidate struct {
	Package string `json:"package"`
	Version string `json:"version"`
}

// Status indicates the remediation state of a matched finding.
type Status string

const (
	// StatusFixAvailable indicates an upgrade candidate >= the fixed version is available.
	StatusFixAvailable Status = "fix_available"
	// StatusNoFixYet indicates no upgrade candidate satisfies the fix yet.
	StatusNoFixYet Status = "no_fix_yet"
	// StatusEOLBranch indicates the component branch is end-of-life with no upstream fix.
	StatusEOLBranch Status = "eol_branch"
)

// Finding describes a single CVE match against an installed component.
type Finding struct {
	Component string  `json:"component"`
	Package   string  `json:"package"`
	Installed string  `json:"installed"`
	Candidate string  `json:"candidate,omitempty"`
	ID        string  `json:"id"`
	Severity  string  `json:"severity"`
	CVSS      float64 `json:"cvss,omitempty"`
	KEV       bool    `json:"kev,omitempty"`
	Summary   string  `json:"summary,omitempty"`
	URL       string  `json:"url,omitempty"`
	Fixed     string  `json:"fixed,omitempty"`
	Status    Status  `json:"status"`
}

// EOLNotice reports an installed component branch that has passed its end-of-life date.
type EOLNotice struct {
	Component string `json:"component"`
	Package   string `json:"package"`
	Branch    string `json:"branch"`
	Installed string `json:"installed"`
	EOLDate   string `json:"eol_date"`
}

// Summary aggregates counts across findings and EOL notices in a Report.
type Summary struct {
	Critical     int `json:"critical"`
	High         int `json:"high"`
	Medium       int `json:"medium"`
	Low          int `json:"low"`
	KEV          int `json:"kev"`
	EOL          int `json:"eol"`
	FixAvailable int `json:"fix_available"`
}

// Report is the output of evaluating installed components against an advisory Feed.
type Report struct {
	FeedGeneratedAt time.Time   `json:"feed_generated_at"`
	CheckedAt       time.Time   `json:"checked_at"`
	Stale           bool        `json:"stale"`
	Error           string      `json:"error,omitempty"`
	Summary         Summary     `json:"summary"`
	Findings        []Finding   `json:"findings"`
	EOL             []EOLNotice `json:"eol"`
}
