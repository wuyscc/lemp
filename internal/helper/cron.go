package helper

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// CronDir is where per-site cron files go; never taken from input. Its files
// must be root-owned and not group/world writable, which put guarantees.
const CronDir = "/etc/cron.d"

const (
	// A .php path of up to 8 plain segments (no leading dot, so no "." or
	// ".."); every character is shell-safe, so it needs no quoting.
	cronScriptPattern = `^(?:` + segPat + `/){0,7}[A-Za-z0-9_-][A-Za-z0-9._-]{0,59}\.php$`
	cronFieldPattern  = `^[0-9*,/-]+$`
)

var (
	cronScriptRe = regexp.MustCompile(cronScriptPattern)
	cronFieldRe  = regexp.MustCompile(cronFieldPattern)
)

// CronSpecials lists the special schedule keywords accepted by ValidCronSchedule.
var CronSpecials = []string{"@hourly", "@daily", "@weekly", "@monthly", "@yearly"}

var cronSpecials = map[string]bool{"@hourly": true, "@daily": true, "@weekly": true, "@monthly": true, "@yearly": true}

// minute, hour, day of month, month, day of week (0 and 7 are Sunday).
var cronRanges = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}

// ValidCronSchedule: @hourly|@daily|@weekly|@monthly|@yearly, or five
// single-space separated numeric fields, each a comma list of N, A-B, *, or
// those with /STEP.
func ValidCronSchedule(s string) bool {
	if cronSpecials[s] {
		return true
	}
	f := strings.Split(s, " ")
	if len(f) != 5 {
		return false
	}
	for i, x := range f {
		if !validCronField(x, cronRanges[i][0], cronRanges[i][1]) {
			return false
		}
	}
	return true
}

func cronNum(s string, lo, hi int) (int, bool) {
	if s == "" || len(s) > 2 || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, _ := strconv.Atoi(s)
	return n, n >= lo && n <= hi
}

func validCronField(f string, lo, hi int) bool {
	if !cronFieldRe.MatchString(f) {
		return false
	}
	for _, part := range strings.Split(f, ",") {
		base, step, hasStep := strings.Cut(part, "/")
		if hasStep {
			if _, ok := cronNum(step, 1, hi); !ok {
				return false
			}
		}
		if base == "*" {
			continue
		}
		a, b, isRange := strings.Cut(base, "-")
		x, ok := cronNum(a, lo, hi)
		if !ok {
			return false
		}
		if isRange {
			if y, ok := cronNum(b, lo, hi); !ok || y < x {
				return false
			}
		} else if hasStep {
			return false // "5/10" is not portable
		}
	}
	return true
}

// ValidCronScript: see cronScriptRe.
func ValidCronScript(p string) bool { return cronScriptRe.MatchString(p) }

// CronCommand is the command line cron runs for e in site domain. The only
// variable parts are the validated domain and script.
func CronCommand(sitesRoot, domain string, e CronEntry) string {
	site := path.Join(sitesRoot, domain)
	if e.Kind == CronArtisan {
		return "php " + site + "/artisan schedule:run"
	}
	return "php " + path.Join(site, e.Script)
}

func cronFile(domain string) string { return "lemp-" + strings.ReplaceAll(domain, ".", "_") }

func (s *Server) checkCron(a CronWriteArgs) error {
	if !ValidDomain(a.Domain) {
		return errf(CodeInvalidArgs, "invalid domain")
	}
	if s.cfg.CronDir == "" || s.cfg.WebUser == "" || s.cfg.SitesRoot == "" {
		return errf(CodeInvalidArgs, "cron not configured")
	}
	if len(a.Entries) > MaxCronEntries {
		return errf(CodeInvalidArgs, "too many cron entries")
	}
	for _, e := range a.Entries {
		if !ValidCronSchedule(e.Schedule) {
			return errf(CodeInvalidArgs, "invalid schedule")
		}
		switch e.Kind {
		case CronPHP:
			if !ValidCronScript(e.Script) {
				return errf(CodeInvalidArgs, "invalid script path")
			}
		case CronArtisan:
			if e.Script != "" {
				return errf(CodeInvalidArgs, "artisan takes no script")
			}
		default:
			return errf(CodeInvalidArgs, "kind must be php|artisan")
		}
	}
	return nil
}

func (s *Server) renderCron(a CronWriteArgs) (string, error) {
	type line struct {
		Enabled           bool
		Schedule, Command string
	}
	lines := make([]line, 0, len(a.Entries))
	for _, e := range a.Entries {
		lines = append(lines, line{e.Enabled, e.Schedule, CronCommand(s.cfg.SitesRoot, a.Domain, e)})
	}
	return render("cron.tmpl", struct {
		Domain, User string
		Entries      []line
	}{a.Domain, s.cfg.WebUser, lines})
}

// cronWrite replaces /etc/cron.d/lemp-<domain>, or removes it when there are
// no entries. cron reads the directory itself; nothing is reloaded.
func (s *Server) cronWrite(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[CronWriteArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.checkCron(a); err != nil {
		return nil, err
	}
	if len(a.Entries) == 0 {
		_, _, err = s.remove(s.cfg.CronDir, cronFile(a.Domain))()
		return struct{}{}, err
	}
	conf, err := s.renderCron(a)
	if err != nil {
		return nil, err
	}
	_, _, err = s.put(s.cfg.CronDir, cronFile(a.Domain), conf, 0o644, -1)()
	return struct{}{}, err
}
