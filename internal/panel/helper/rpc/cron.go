package rpc

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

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

// PHPBin returns the CLI binary path for a PHP version on family ("rhel" or debian/ubuntu).
func PHPBin(family, ver string) string {
	if ver == "" {
		return "php"
	}
	if family == "rhel" {
		return "/opt/remi/php" + strings.ReplaceAll(ver, ".", "") + "/root/usr/bin/php"
	}
	return "/usr/bin/php" + ver
}

// CronCommand is the command line cron runs for e in codeDir. The only
// variable parts are the validated codeDir and script.
func CronCommand(phpBin, codeDir string, e CronEntry) string {
	if phpBin == "" {
		phpBin = "php"
	}
	if e.Kind == CronArtisan {
		return phpBin + " " + path.Join(codeDir, "artisan") + " schedule:run"
	}
	return phpBin + " " + path.Join(codeDir, e.Script)
}
