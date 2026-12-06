package helper

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"meow/internal/core/stack/nginx/snippets"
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

// maxSockPath is the longest usable unix socket path (sun_path minus NUL).
const maxSockPath = 107

const segPat = `[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}`

const (
	rootPattern     = `^` + segPat + `(?:/` + segPat + `){0,7}$`
	urlPathPattern  = `^/[A-Za-z0-9._~/-]{0,254}$`
	urlPattern      = `^https?://` + site.DomainPattern + `(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/%?=&+-]{0,1000})?$`
	authUserPattern = `^[A-Za-z0-9._-]{1,32}$`
)

var (
	rootRe     = regexp.MustCompile(rootPattern)
	urlPathRe  = regexp.MustCompile(urlPathPattern)
	urlRe      = regexp.MustCompile(urlPattern)
	authUserRe = regexp.MustCompile(authUserPattern)
	bcryptRe   = regexp.MustCompile(`^\$2[aby]\$(?:0[4-9]|[12][0-9]|3[01])\$[./A-Za-z0-9]{53}$`)
)

// ValidDomain: lowercase FQDN with at least two labels, at most MaxDomainLen.
func ValidDomain(d string) bool { return len(d) <= MaxDomainLen && site.ValidDomain(d) }

// ValidRoot: doc root relative to the site dir; "" or up to 8 plain segments,
// none starting with '.' (so no "." / ".." / hidden dirs).
func ValidRoot(r string) bool { return r == "" || rootRe.MatchString(r) }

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

func validPM(pm string) bool {
	for _, p := range PMs {
		if p == pm {
			return true
		}
	}
	return false
}

func (s *Server) checkVhost(a VhostArgs) error {
	switch {
	case !ValidDomain(a.Domain):
		return errf(CodeInvalidArgs, "invalid domain")
	case a.PHP != "" && s.php[a.PHP] == nil:
		return errf(CodeInvalidArgs, "php version not installed")
	case !ValidRoot(a.Root):
		return errf(CodeInvalidArgs, "invalid root")
	case len(a.Redirects) > MaxRedirects:
		return errf(CodeInvalidArgs, "too many redirects")
	case a.BasicAuth != nil && (!ValidAuthUser(a.BasicAuth.User) || !bcryptRe.MatchString(a.BasicAuth.Hash)):
		return errf(CodeInvalidArgs, "invalid basic auth user or hash")
	}
	seenSnip := map[string]bool{}
	for _, n := range a.Snippets {
		if _, ok := snippets.Lookup(n); !ok || seenSnip[n] {
			return errf(CodeInvalidArgs, "unknown or duplicate snippet "+n)
		}
		seenSnip[n] = true
	}
	seen := map[string]bool{}
	for _, r := range a.Redirects {
		if !ValidRedirectFrom(r.From) || !ValidRedirectTo(r.To) || (r.Code != 301 && r.Code != 302) || seen[r.From] {
			return errf(CodeInvalidArgs, "invalid or duplicate redirect")
		}
		seen[r.From] = true
	}
	return nil
}

func (s *Server) checkPool(a PoolArgs) error {
	switch {
	case !ValidDomain(a.Domain):
		return errf(CodeInvalidArgs, "invalid domain")
	case s.php[a.PHP] == nil:
		return errf(CodeInvalidArgs, "php version not installed")
	case !validPM(a.PM):
		return errf(CodeInvalidArgs, "pm must be static|dynamic|ondemand")
	case a.MaxChildren < MinChildren || a.MaxChildren > MaxChildren:
		return errf(CodeInvalidArgs, "max_children out of range")
	}
	if k, m := CheckIni(a.Ini); k != "" {
		return errf(CodeInvalidArgs, "ini "+k+" "+m)
	}
	return nil
}
