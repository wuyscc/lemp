package rpc

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"meow/internal/core/stack/php"
	"meow/internal/core/stack/site"
)

// Allowlist validators shared by the helper (authoritative) and the panel
// (early 422s). Everything they accept is safe to interpolate into nginx and
// PHP-FPM config: no whitespace, quotes, ';', '{', '}', '$', '#' or '\'.

// MaxDomainLen keeps <sock_dir>/lemp-<domain>-php<XY>.sock under the 107-byte
// unix socket path limit (108 incl. NUL). Worst default layout is Remi with a
// two-digit minor: /var/opt/remi/php810/run/php-fpm (32) + "/lemp-" (6) +
// domain + "-php810.sock" (12) = 50 + domain. New() rechecks overridden sock_dirs.
const MaxDomainLen = 57

const segPat = site.RelDocRootSegPattern

const (
	rootPattern = site.RelDocRootPattern
	urlPathPattern  = `^/[A-Za-z0-9._~/-]{0,254}$`
	urlPattern      = `^https?://` + site.DomainPattern + `(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/%?=&+-]{0,1000})?$`
	authUserPattern = `^[A-Za-z0-9._-]{1,32}$`
)

var (
	urlPathRe  = regexp.MustCompile(urlPathPattern)
	urlRe      = regexp.MustCompile(urlPattern)
	authUserRe = regexp.MustCompile(authUserPattern)
)

// ValidDomain: lowercase FQDN with at least two labels, at most MaxDomainLen.
func ValidDomain(d string) bool { return len(d) <= MaxDomainLen && site.ValidDomain(d) }

// ValidRelDocRoot: doc root relative to the site dir; "" or up to 8 plain
// segments, none starting with '.' (so no "." / ".." / hidden dirs).
func ValidRelDocRoot(r string) bool { return site.ValidRelDocRoot(r) }

// Deprecated: Use ValidRelDocRoot.
func ValidRoot(r string) bool { return site.ValidRelDocRoot(r) }

// ValidRedirectFrom: absolute URL path without "//", "." or ".." segments.
func ValidRedirectFrom(p string) bool {
	return urlPathRe.MatchString(p) && !strings.Contains(p, "//") &&
		!strings.Contains(p+"/", "/./") && !strings.Contains(p+"/", "/../")
}

// ValidRedirectTo: an absolute path (as ValidRedirectFrom) or an http(s) URL
// with a lowercase host and a strict path/query charset.
func ValidRedirectTo(t string) bool { return ValidRedirectFrom(t) || urlRe.MatchString(t) }

func ValidAuthUser(u string) bool { return authUserRe.MatchString(u) }

const MaxRedirects = 50

// Pool tuning bounds.
var PMs = []string{"static", "dynamic", "ondemand"}

const (
	MinChildren = 1
	MaxChildren = 200
)

// IniLimit bounds one php.ini key; Unit is appended when rendering ("M" = MB).
type IniLimit struct {
	Min  int    `json:"min"`
	Max  int    `json:"max"`
	Unit string `json:"unit,omitempty"`
}

// IniLimits is the allowlist of php.ini keys the panel may set, per version
// (php.write_ini) or per site pool (php.write_pool).
var IniLimits = map[string]IniLimit{
	"memory_limit":        {32, 4096, "M"},
	"upload_max_filesize": {1, 2048, "M"},
	"post_max_size":       {1, 2048, "M"},
	"max_execution_time":  {1, 3600, ""},
	"max_input_vars":      {100, 100000, ""},
}

// CheckIni returns the first offending key and a message, or "" if ok.
func CheckIni(m map[string]int) (key, msg string) {
	for k, v := range m {
		l, ok := IniLimits[k]
		if !ok {
			return k, "is not an allowed setting"
		}
		if v < l.Min || v > l.Max {
			return k, fmt.Sprintf("must be between %d and %d", l.Min, l.Max)
		}
		if !php.Valid(k, strconv.Itoa(v)+l.Unit) {
			return k, "is not a valid PHP setting value"
		}
	}
	return "", ""
}

// DBConflictCode reports whether a helper code indicates a database/user
// already-exists conflict, which the REST layer answers with 409.
func DBConflictCode(code string) bool { return code == CodeDBExists }

// tuneName and defaultVhostName are meow-managed infrastructure files; the
// panel renders or owns them elsewhere and must not edit/delete them directly.
const (
	tuneName         = "00-lemp.conf"
	defaultVhostName = "00-default.conf"
)

// nginxNameRe is the allowlist of editable files, relative to conf.d: a plain
// *.conf name, optionally inside snippets/. No other directory, no dot-files.
var nginxNameRe = regexp.MustCompile(`^(snippets/)?[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.conf$`)

// ValidNginxName reports whether name may be read or written by nginx.file.*.
func ValidNginxName(name string) bool {
	return nginxNameRe.MatchString(name) && name != tuneName && name != defaultVhostName
}

// ValidFilePath: "" (the site root) or a relative path of at most
// MaxPathDepth non-empty segments, none "." or "..", each at most MaxNameLen
// bytes of valid UTF-8 without control characters (NUL included) or '\'.
// No leading or trailing '/'. Symlink escapes are stopped later by os.Root.
func ValidFilePath(p string) bool {
	if p == "" {
		return true
	}
	if len(p) > MaxPathLen || !utf8.ValidString(p) {
		return false
	}
	segs := strings.Split(p, "/")
	if len(segs) > MaxPathDepth {
		return false
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || len(s) > MaxNameLen ||
			strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\\' }) >= 0 {
			return false
		}
	}
	return true
}

const (
	MinPassphrase = 12
	MaxPassphrase = 128
)

var BackupIDRe = regexp.MustCompile(`^(` + site.DomainPattern + `)_([0-9]{8}T[0-9]{6}Z)_[0-9a-f]{8}$`)

var phpExtRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ValidPHPExt reports whether ext is a safe PHP extension name.
func ValidPHPExt(ext string) bool { return phpExtRe.MatchString(ext) }

// ValidBackupID: <domain>_<UTC timestamp>_<8 hex>, as generated by the helper.
func ValidBackupID(id string) bool {
	return len(id) <= MaxDomainLen+32 && BackupIDRe.MatchString(id)
}

// ValidBackupPassphrase: 12-128 bytes of valid UTF-8 without control characters.
func ValidBackupPassphrase(p string) bool {
	if len(p) < MinPassphrase || len(p) > MaxPassphrase {
		return false
	}
	for _, r := range p {
		if r == unicode.ReplacementChar || unicode.IsControl(r) {
			return false
		}
	}
	return true
}
