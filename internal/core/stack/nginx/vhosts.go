package nginx

import "strings"

// VhostHeaderPrefix is the line-1 marker of every meow-managed vhost file.
const VhostHeaderPrefix = "# meow-lemp:"

// VhostHeader holds the parsed "# meow-lemp:" header fields of a vhost file.
type VhostHeader struct {
	Meow bool
	Type string
	PHP  string // "" when "-" or absent
}

// ParseVhostHeader parses line 1 of conf. Meow is true when line 1 starts
// with VhostHeaderPrefix.
func ParseVhostHeader(conf string) VhostHeader {
	var h VhostHeader
	if conf == "" {
		return h
	}
	line1, _, _ := strings.Cut(conf, "\n")
	rest, ok := strings.CutPrefix(line1, VhostHeaderPrefix)
	if !ok {
		return h
	}
	h.Meow = true
	for _, w := range strings.Fields(rest) {
		switch k, val, _ := strings.Cut(w, "="); k {
		case "type":
			h.Type = val
		case "php":
			if val != "-" {
				h.PHP = val
			}
		}
	}
	return h
}

// HasInclude reports whether conf contains an "include <inc>;" directive.
func HasInclude(conf, inc string) bool {
	target := inc + ";"
	for _, line := range strings.Split(conf, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "include" && fields[1] == target {
			return true
		}
	}
	return false
}

// InsertInclude returns conf with "    include <inc>;" inserted immediately
// after the first line whose first token is "server_name", while dropping any
// lines whose first token is in dropDirectives. It returns conf unchanged if
// HasInclude(conf, inc) is already true.
func InsertInclude(conf, inc string, dropDirectives ...string) string {
	if HasInclude(conf, inc) {
		return conf
	}
	drop := make(map[string]bool, len(dropDirectives))
	for _, dir := range dropDirectives {
		drop[dir] = true
	}
	hasNL := strings.HasSuffix(conf, "\n")
	lines := strings.Split(strings.TrimSuffix(conf, "\n"), "\n")
	out := make([]string, 0, len(lines)+1)
	done := false
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) > 0 && drop[fields[0]] {
			continue
		}
		out = append(out, line)
		if !done && len(fields) > 0 && fields[0] == "server_name" {
			out = append(out, "    include "+inc+";")
			done = true
		}
	}
	res := strings.Join(out, "\n")
	if hasNL {
		res += "\n"
	}
	return res
}

// RemoveInclude returns conf with any "include <inc>;" lines matching any of
// incs removed.
func RemoveInclude(conf string, incs ...string) string {
	targets := make(map[string]bool, len(incs))
	for _, inc := range incs {
		targets[inc+";"] = true
	}
	hasNL := strings.HasSuffix(conf, "\n")
	lines := strings.Split(strings.TrimSuffix(conf, "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "include" && targets[fields[1]] {
			continue
		}
		out = append(out, line)
	}
	res := strings.Join(out, "\n")
	if hasNL {
		res += "\n"
	}
	return res
}
