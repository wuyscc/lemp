package versions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"meow/internal/core/ui"
)

// PHPView selects which releases to discover. Legacy discovery checks the
// complete installation recipe and runs only for an explicit legacy view.
type PHPView uint8

const (
	PHPSupported PHPView = iota
	PHPAdvanced
	PHPLegacy
)

type PHPLifecycle string

const (
	PHPInSupport PHPLifecycle = "supported"
	PHPEndsSoon  PHPLifecycle = "ends soon"
	PHPEndOfLife PHPLifecycle = "EOL"
)

type PHPEvidence uint8

const (
	PHPUnverified PHPEvidence = iota
	PHPRepositoryProbe
	PHPStaleRepositoryProbe
	PHPVerifiedRecipe
)

type PHPEntry struct {
	Version   string
	EOL       string
	Lifecycle PHPLifecycle
	Evidence  PHPEvidence
}

func (e PHPEntry) IsLegacy() bool { return e.Lifecycle == PHPEndOfLife }

type PHPCatalog struct {
	Entries     []PHPEntry
	Recommended string
}

func (c PHPCatalog) Options() []ui.Option {
	options := make([]ui.Option, 0, len(c.Entries))
	for _, entry := range c.Entries {
		eol := entry.EOL
		if eol == "" {
			eol = "n/a"
		}
		label := fmt.Sprintf("%s  EOL %s  (%s)", entry.Version, eol, entry.Lifecycle)
		if entry.IsLegacy() {
			label = entry.Version + "  End of upstream support"
			if entry.EOL != "" && eol != "true" {
				label += " (" + eol + ")"
			}
		}
		options = append(options, ui.Option{Value: entry.Version, Label: label})
	}
	return options
}

// DefaultPHPCatalog provides the offline supported list without probing.
func DefaultPHPCatalog(today time.Time) PHPCatalog {
	return buildPHPCatalog(Result{Rows: fallbackRows("php"), Source: sourceBuiltin}, nil, today)
}

// PHPCatalog discovers supported releases, verified legacy releases, or both.
// An advanced request shares the lifecycle lookup and the APT package index
// between the two discovery paths.
func (f *Finder) PHPCatalog(ctx context.Context, view PHPView) (PHPCatalog, error) {
	ctx, cancel := f.lookupContext(ctx)
	defer cancel()
	var res Result
	var legacy []Row
	st := &probeState{}
	fetchPHP := sync.OnceValues(func() ([]byte, error) { return f.fetchJSON(ctx, "php") })
	fetch := func(context.Context, string) ([]byte, error) { return fetchPHP() }
	if view != PHPSupported {
		var legacyErr error
		legacy, legacyErr = f.loadLegacyPHP(ctx, fetch, st)
		if err := context.Cause(ctx); err != nil {
			return PHPCatalog{}, fmt.Errorf("checking legacy PHP repositories: %w", err)
		}
		if legacyErr != nil {
			return PHPCatalog{}, legacyErr
		}
	}
	if view != PHPLegacy {
		var supportedErr error
		res, supportedErr = f.load(ctx, "php", fetch, st)
		if supportedErr != nil && (len(legacy) == 0 || ctx.Err() != nil) {
			return PHPCatalog{}, supportedErr
		}
	}
	catalog := buildPHPCatalog(res, legacy, f.now())
	if len(catalog.Entries) == 0 && view != PHPLegacy {
		return PHPCatalog{}, fmt.Errorf("every known PHP version is end-of-life")
	}
	return catalog, nil
}

var builtinPHPRows = fallbackRows("php")

func phpLifecycle(row Row, today time.Time) PHPLifecycle {
	return PHPLifecycle(Status(phpEOL(row, today), today))
}

func phpEOL(row Row, today time.Time) string {
	if Status(row.EOL, today) == "EOL" {
		return row.EOL
	}
	// Every 5.x and 7.x cycle has reached EOL, even if the feed omits it.
	if strings.HasPrefix(row.Version, "5.") || strings.HasPrefix(row.Version, "7.") {
		return "true"
	}
	for _, fallback := range builtinPHPRows {
		if fallback.Version == row.Version && Status(fallback.EOL, today) == "EOL" {
			return fallback.EOL
		}
	}
	return row.EOL
}

func phpEntry(row Row, today time.Time, evidence PHPEvidence) PHPEntry {
	eol := phpEOL(row, today)
	return PHPEntry{Version: row.Version, EOL: eol, Lifecycle: PHPLifecycle(Status(eol, today)), Evidence: evidence}
}

func buildPHPCatalog(res Result, legacy []Row, today time.Time) PHPCatalog {
	var out PHPCatalog
	legacyVersions := make(map[string]bool, len(legacy))
	for _, row := range legacy {
		legacyVersions[row.Version] = true
	}
	cutoff := today.AddDate(0, -6, 0).Format(time.DateOnly)
	for _, row := range res.Rows {
		entry := phpEntry(row, today, ordinaryPHPEvidence(row, res.Source))
		if !phpCycle.MatchString(row.Version) || entry.IsLegacy() || legacyVersions[row.Version] {
			continue
		}
		out.Entries = append(out.Entries, entry)
		if out.Recommended == "" && (row.Released == "" || row.Released <= cutoff) {
			out.Recommended = row.Version
		}
	}
	if out.Recommended == "" && len(out.Entries) != 0 {
		out.Recommended = out.Entries[0].Version
	}
	for _, row := range legacy {
		out.Entries = append(out.Entries, phpEntry(row, today, PHPVerifiedRecipe))
	}
	return out
}

func ordinaryPHPEvidence(row Row, source string) PHPEvidence {
	if !row.Verified {
		return PHPUnverified
	}
	if source == "stale cache" {
		return PHPStaleRepositoryProbe
	}
	return PHPRepositoryProbe
}

// ValidatePHPInstall requires an explicit opt-in and a verified package
// recipe for end-of-life targets, including direct helper and CLI requests.
func (f *Finder) ValidatePHPInstall(ctx context.Context, version string, allowEOL bool) error {
	if !phpCycle.MatchString(version) {
		return fmt.Errorf("PHP %q is outside the supported discovery range", version)
	}
	if f.knownPHPEOL(version) {
		if !allowEOL {
			return fmt.Errorf("PHP %s reached end-of-life; explicit legacy opt-in is required", version)
		}
		return f.validatePHPInstall(ctx, Result{}, version, true)
	}
	res, err := f.Load(ctx, "php")
	if err != nil && !allowEOL {
		return err
	}
	return f.validatePHPInstall(ctx, res, version, allowEOL)
}

func (f *Finder) knownPHPEOL(version string) bool {
	return phpLifecycle(Row{Version: version}, f.now()) == PHPEndOfLife
}

func (f *Finder) validatePHPInstall(ctx context.Context, res Result, version string, allowEOL bool) error {
	for _, row := range res.Rows {
		if row.Version != version {
			continue
		}
		if phpLifecycle(row, f.now()) != PHPEndOfLife {
			return nil
		}
		if !allowEOL {
			return phpEOLPresetError(version, phpEOL(row, f.now()))
		}
		break
	}
	if !allowEOL && f.knownPHPEOL(version) {
		return fmt.Errorf("PHP %s reached end-of-life; explicit legacy opt-in is required", version)
	}
	if allowEOL {
		catalog, err := f.PHPCatalog(ctx, PHPLegacy)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(catalog.Entries, func(entry PHPEntry) bool {
			return entry.Version == version && entry.Evidence == PHPVerifiedRecipe
		}) {
			return nil
		}
	}
	info := f.Distro.Info()
	return fmt.Errorf("PHP %s is not an available verified legacy release for %s %s, or is absent from the supported catalog", version, info.ID, info.Version)
}
