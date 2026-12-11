//lint:file-ignore ST1005 error texts are mandated verbatim by the bash oracle (init/lib/versions.sh)

// Package versions discovers installable versions of mariadb | mysql | php
// with EOL status (port of init/lib/versions.sh):
//  1. candidates + LTS flag + EOL date from endoflife.date
//  2. keep only versions whose vendor repo exists for this distro/arch
//  3. cache the verified rows (TTL, default 24h)
//  4. offline: stale cache, else the built-in list (unverified)
package versions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Row is one known version. EOL "" means no end-of-life date.
type Row struct {
	Version  string
	LTS      bool
	EOL      string
	Released string
	Verified bool
}

// Distro is what Finder needs from the distro adapter: the family (to pick
// products and suites) and the URLs to probe. HTTP stays here.
type Distro interface {
	Info() sys.OSInfo
	RepoProbeURL(product, version string) string
	PHPIndexURL() string
}

// Finder loads, caches and picks versions. HTTP, Distro, UI and Now are required.
type Finder struct {
	HTTP          HTTPDoer
	Distro        Distro
	UI            *ui.UI
	CacheDir      string        // default /var/cache/meow-lemp
	EOLURL        string        // default https://endoflife.date/api; file:// reads <dir>/<product>.json
	TTL           time.Duration // default 24h
	Now           func() time.Time
	Refresh       bool          // MEOW_REFRESH: ignore a fresh cache
	Timeout       time.Duration // per request; default 20s
	LookupTimeout time.Duration // optional limit for a complete catalog lookup
	// Sleep waits before the single retry of a transient failure; default a
	// 2s context-aware timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Result is the rows (newest first) and where they came from:
// "live" | "cache" | "stale cache" | "built-in list (offline, repo availability not checked)".
type Result struct {
	Rows   []Row
	Source string
}

const sourceBuiltin = "built-in list (offline, repo availability not checked)"

func (f *Finder) cacheDir() string {
	if f.CacheDir == "" {
		return "/var/cache/meow-lemp"
	}
	return f.CacheDir
}

func (f *Finder) eolURL() string {
	if f.EOLURL == "" {
		return "https://endoflife.date/api"
	}
	return strings.TrimRight(f.EOLURL, "/")
}

func (f *Finder) ttl() time.Duration {
	if f.TTL <= 0 {
		return 24 * time.Hour
	}
	return f.TTL
}

func (f *Finder) now() time.Time {
	if f.Now == nil {
		return time.Time{}
	}
	return f.Now()
}

func (f *Finder) cacheFile(product string) string {
	i := f.Distro.Info()
	return filepath.Join(f.cacheDir(), fmt.Sprintf("%s.%s%d.rows", product, i.ID, i.Major))
}

var (
	phpCycle     = regexp.MustCompile(`^(5\.6|[789]\.[0-9]+)$`)
	mariadbCycle = regexp.MustCompile(`^1[0-9]\.`)
)

// parse is versions_parse: unverified rows for product from endoflife.date JSON.
// Only LTS for databases (mariadb also needs a 1x. cycle); PHP 5.6 and newer.
func parse(product string, data []byte) ([]Row, error) {
	var in []struct {
		Cycle       string          `json:"cycle"`
		LTS         json.RawMessage `json:"lts"`
		EOL         json.RawMessage `json:"eol"`
		ReleaseDate string          `json:"releaseDate"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	var rows []Row
	for _, c := range in {
		lts := string(c.LTS) == "true"
		switch product {
		case "php":
			if !phpCycle.MatchString(c.Cycle) {
				continue
			}
		case "mariadb":
			if !lts || !mariadbCycle.MatchString(c.Cycle) {
				continue
			}
		default:
			if !lts {
				continue
			}
		}
		var eol string
		_ = json.Unmarshal(c.EOL, &eol) // false / null -> ""
		if string(c.EOL) == "true" {
			eol = "true"
		}
		rows = append(rows, Row{Version: c.Cycle, LTS: lts, EOL: eol, Released: c.ReleaseDate})
	}
	return rows, nil
}

// fetchJSON reads <EOLURL>/<product>.json via HTTP or file://.
func (f *Finder) fetchJSON(ctx context.Context, product string) ([]byte, error) {
	u := f.eolURL() + "/" + product + ".json"
	if p, ok := strings.CutPrefix(u, "file://"); ok {
		return os.ReadFile(p)
	}
	return f.get(ctx, u)
}

func formatRow(r Row) string {
	eol, v := r.EOL, "n"
	if eol == "" {
		eol = "false"
	}
	if r.Verified {
		v = "y"
	}
	return fmt.Sprintf("%s|%t|%s|%s|%s", r.Version, r.LTS, eol, r.Released, v)
}

func readCache(path string) []Row {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var rows []Row
	for _, line := range strings.Split(string(b), "\n") {
		p := strings.Split(line, "|")
		if len(p) < 5 || p[0] == "" {
			continue
		}
		rows = append(rows, Row{Version: p[0], LTS: p[1] == "true", EOL: noFalse(p[2]), Released: p[3], Verified: p[4] == "y"})
	}
	return rows
}

// writeCache writes atomically (temp file in the same dir, fsync, rename);
// the temp file is removed on every error path.
func writeCache(dir, path string, rows []Row) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var sb strings.Builder
	for _, r := range rows {
		sb.WriteString(formatRow(r) + "\n")
	}
	tmp, err := os.CreateTemp(dir, ".rows-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.WriteString(sb.String())
	var serr error
	if werr == nil {
		serr = tmp.Sync()
	}
	cerr := tmp.Close()
	var merr error
	if werr == nil && serr == nil && cerr == nil {
		merr = os.Chmod(name, 0o644)
	}
	for _, e := range []error{werr, serr, cerr, merr} {
		if e != nil {
			os.Remove(name)
			return e
		}
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// Load returns the rows for product (mariadb|mysql|php), newest first.
func (f *Finder) Load(ctx context.Context, product string) (Result, error) {
	ctx, cancel := f.lookupContext(ctx)
	defer cancel()
	return f.load(ctx, product, f.fetchJSON, &probeState{})
}

func (f *Finder) lookupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if f.LookupTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeoutCause(ctx, f.LookupTimeout,
		fmt.Errorf("repository discovery exceeded %s: %w", f.LookupTimeout, context.DeadlineExceeded))
}

func (f *Finder) load(ctx context.Context, product string, fetch func(context.Context, string) ([]byte, error), st *probeState) (Result, error) {
	info := f.Distro.Info()
	cache := f.cacheFile(product)
	var rows []Row
	src := ""

	fresh := false
	if !f.Refresh {
		if st, err := os.Stat(cache); err == nil && st.Size() > 0 && f.now().Sub(st.ModTime()) < f.ttl() {
			fresh = true
		}
	}
	if fresh {
		rows, src = readCache(cache), "cache"
	} else if data, err := fetch(ctx, product); err == nil && len(data) > 0 {
		cands, perr := parse(product, data)
		if perr != nil {
			return Result{}, fmt.Errorf("parsing %s version list: %w", product, perr)
		}
		for _, c := range cands {
			if ctx.Err() != nil {
				break
			}
			if product == "php" && cmpVersion(c.Version, "7.4") < 0 {
				continue // these releases use the verified legacy catalog
			}
			if f.repoOK(ctx, st, product, c.Version) {
				c.Verified = true
				rows = append(rows, c)
			}
		}
		if err := context.Cause(ctx); err != nil {
			return Result{}, fmt.Errorf("checking %s repositories: %w", product, err)
		}
		if len(rows) == 0 && st.transient {
			return Result{}, fmt.Errorf("Could not reach the official %s repository (network error). Try again later.", product)
		}
		if len(rows) == 0 {
			return Result{}, fmt.Errorf("The official %s repository has no packages for %s %s on %s. Choose another engine/version.",
				product, info.ID, info.Version, info.Arch)
		}
		src = "live"
		if st.transient {
			if f.UI != nil {
				f.UI.Warn("Some repository checks failed on network errors; the %s list may be incomplete (not cached). Try: meow versions --refresh", product)
			}
		} else if err := writeCache(f.cacheDir(), cache, rows); err != nil && f.UI != nil {
			f.UI.Warn("Cannot write version cache %s: %v", cache, err)
		}
	}
	if len(rows) == 0 {
		if err := context.Cause(ctx); err != nil {
			return Result{}, fmt.Errorf("loading %s versions: %w", product, err)
		}
		if rows = readCache(cache); len(rows) > 0 {
			src = "stale cache"
		} else if rows = fallbackRows(product); len(rows) > 0 {
			src = sourceBuiltin
		}
	}
	if len(rows) == 0 {
		return Result{}, fmt.Errorf("No %s versions available for %s %s.", product, info.ID, info.Version)
	}
	sort.SliceStable(rows, func(i, j int) bool { return cmpVersion(rows[i].Version, rows[j].Version) > 0 })
	return Result{Rows: rows, Source: src}, nil
}

// cmpVersion compares dotted versions by numeric components.
func cmpVersion(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Status is "supported" | "ends soon" (EOL within 6 months) | "EOL".
func Status(eol string, today time.Time) string {
	if eol == "true" {
		return "EOL"
	}
	if eol == "" || eol == "false" {
		return "supported"
	}
	t := today.Format("2006-01-02")
	soon := today.AddDate(0, 6, 0).Format("2006-01-02")
	switch {
	case eol < t:
		return "EOL"
	case eol < soon:
		return "ends soon"
	}
	return "supported"
}

// ErrNoChoices is returned by PickExcluding when all known versions are
// excluded or end-of-life.
var ErrNoChoices = errors.New("no remaining versions available")

// Pick asks which version of product to install. Databases offer only LTS,
// non-EOL rows; a preset outside that list is an error. PHP offers any
// non-EOL row; an EOL preset needs allowEOL.
func (f *Finder) Pick(ctx context.Context, p *ui.Prompter, name, product, question string, allowEOL bool) (string, error) {
	return f.PickExcluding(ctx, p, name, product, question, allowEOL, nil)
}

// PickExcluding behaves like Pick but omits any version in exclude from the menu.
func (f *Finder) PickExcluding(ctx context.Context, p *ui.Prompter, name, product, question string, allowEOL bool, exclude []string) (string, error) {
	if p.Getenv != nil {
		preset := p.Getenv("MEOW_" + name)
		if slices.Contains(exclude, preset) && preset != "" {
			return "", fmt.Errorf("%s %s has already been selected", product, preset)
		}
		if product == "php" && allowEOL && preset != "" {
			if err := f.ValidatePHPInstall(ctx, preset, allowEOL); err != nil {
				return "", err
			}
			return p.Choose(name, question, "", nil)
		}
	}
	res, err := f.Load(ctx, product)
	if err != nil {
		return "", err
	}
	today := f.now()
	opts, def, err := versionOptions(res.Rows, product, today, exclude)
	if err != nil {
		return "", err
	}
	ver, err := p.Choose(name, question, def, opts)
	if err != nil {
		return "", err
	}
	if product != "php" {
		offered := make([]string, 0, len(opts))
		for _, option := range opts {
			if option.Value == ver {
				return ver, nil
			}
			offered = append(offered, option.Value)
		}
		return "", fmt.Errorf("%s %s is not an offered LTS release (choose from: %s). Only LTS databases are supported.",
			product, ver, strings.Join(offered, " ")+" ")
	}

	if err := f.validatePHPInstall(ctx, res, ver, allowEOL); err != nil {
		return "", err
	}
	return ver, nil
}

func phpEOLPresetError(version, eol string) error {
	return fmt.Errorf("php %s reached end-of-life (%s). Set MEOW_ALLOW_EOL=1 to install it anyway.", version, eol)
}

func versionOptions(rows []Row, product string, today time.Time, exclude []string) ([]ui.Option, string, error) {
	excluded := make(map[string]bool, len(exclude))
	for _, v := range exclude {
		excluded[v] = true
	}
	if product == "php" {
		eligible := slices.DeleteFunc(slices.Clone(rows), func(row Row) bool { return excluded[row.Version] })
		catalog := buildPHPCatalog(Result{Rows: eligible}, nil, today)
		if len(catalog.Entries) > 0 {
			return catalog.Options(), catalog.Recommended, nil
		}
		if len(exclude) > 0 {
			return nil, "", ErrNoChoices
		}
		return nil, "", fmt.Errorf("Every known %s version is end-of-life.", product)
	}
	cutoff := today.AddDate(0, -6, 0).Format("2006-01-02")
	var opts []ui.Option
	def := ""
	for _, r := range rows {
		if excluded[r.Version] {
			continue
		}
		status := Status(r.EOL, today)
		if status == "EOL" || !r.LTS {
			continue
		}
		if def == "" && (r.Released == "" || r.Released <= cutoff) {
			def = r.Version // newest that is >= 6 months old
		}
		tag := ""
		if r.LTS {
			tag = "  LTS"
		}
		eol := r.EOL
		if eol == "" {
			eol = "n/a"
		}
		opts = append(opts, ui.Option{Value: r.Version, Label: fmt.Sprintf("%s%s  EOL %s  (%s)", r.Version, tag, eol, status)})
	}
	if len(opts) == 0 {
		if len(excluded) > 0 {
			return nil, "", ErrNoChoices
		}
		return nil, "", fmt.Errorf("Every known %s version is end-of-life.", product)
	}
	if def == "" {
		def = opts[0].Value
	}
	return opts, def, nil
}

// Show prints the `meow versions` table for every product.
func (f *Finder) Show(ctx context.Context, w io.Writer) error {
	b, dim, _, rst := f.UI.Styles()
	today := f.now()
	for _, p := range []string{"mariadb", "mysql", "php"} {
		res, err := f.Load(ctx, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "\n%s%s %s(source: %s)%s%s\n", b, p, dim, res.Source, rst, rst)
		fmt.Fprintf(w, "  %-8s %-5s %-12s %-12s %s\n", "VERSION", "LTS", "EOL", "STATUS", "RELEASED")
		for _, r := range res.Rows {
			lts, eol := "-", r.EOL
			if r.LTS {
				lts = "yes"
			}
			if eol == "" {
				eol = "-"
			}
			fmt.Fprintf(w, "  %-8s %-5s %-12s %-12s %s\n", r.Version, lts, eol, Status(r.EOL, today), r.Released)
		}
	}
	return nil
}
