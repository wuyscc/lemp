package rpc

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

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
