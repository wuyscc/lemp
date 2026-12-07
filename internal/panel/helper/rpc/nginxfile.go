package rpc

import "regexp"

// tuneName is meow's global tuning file; the panel renders it elsewhere.
const tuneName = "00-lemp.conf"

// nginxNameRe is the allowlist of editable files, relative to conf.d: a plain
// *.conf name, optionally inside snippets/. No other directory, no dot-files.
var nginxNameRe = regexp.MustCompile(`^(snippets/)?[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.conf$`)

// ValidNginxName reports whether name may be read or written by nginx.file.*.
func ValidNginxName(name string) bool {
	return nginxNameRe.MatchString(name) && name != tuneName
}
