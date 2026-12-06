package snippets

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// Kind is the type of a snippet variable; it decides how a value is validated.
type Kind string

const (
	KindInt      Kind = "int"      // decimal integer within Min..Max
	KindBool     Kind = "bool"     // "true" or "false"
	KindEnum     Kind = "enum"     // one of Options
	KindSize     Kind = "size"     // nginx size: digits with an optional k or m
	KindDuration Kind = "duration" // nginx time: digits and one of s m h d w M y
	KindPath     Kind = "path"     // URL path prefix /a/b/ (trailing slash, plain segments)
	KindUpstream Kind = "upstream" // http(s)://host[:port] with no path
	KindOrigin   Kind = "origin"   // "*" or http(s)://host[:port]
)

// Var is one typed variable of a snippet. Values are strings on the wire;
// Default is used when a value is not given.
type Var struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Help    string   `json:"help,omitempty"`
	Kind    Kind     `json:"kind"`
	Default string   `json:"default"`
	Options []string `json:"options,omitempty"` // KindEnum
	Min     int      `json:"min,omitempty"`     // KindInt
	Max     int      `json:"max,omitempty"`     // KindInt
	// Required: no usable default; the caller must give a value.
	Required bool `json:"required,omitempty"`
}

// MaxValueLen bounds any variable value.
const MaxValueLen = 200

var (
	sizeRe     = regexp.MustCompile(`^[1-9][0-9]{0,5}[km]?$`)
	durationRe = regexp.MustCompile(`^[1-9][0-9]{0,4}(s|m|h|d|w|M|y)$`)
	pathRe     = regexp.MustCompile(`^/([A-Za-z0-9._-]+/)+$`)
	labelRe    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

// safeValue is the check every value passes before its kind is looked at:
// printable ASCII without whitespace, quotes, backslash, `$`, backtick, `#`,
// `;`, `{` and `}`: nothing that could end a directive, open or close a block,
// start a comment or an nginx variable.
func safeValue(v string) error {
	if len(v) > MaxValueLen {
		return fmt.Errorf("is longer than %d characters", MaxValueLen)
	}
	for _, r := range v {
		if r <= ' ' || r >= 0x7f || strings.ContainsRune(`;{}"'\$`+"`#", r) {
			return fmt.Errorf("contains a character that is not allowed (%q)", r)
		}
	}
	return nil
}

// hostOK reports whether h is a DNS name, an IPv4 address or a bracketed IPv6 address.
func hostOK(h string) bool {
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		ip := net.ParseIP(h[1 : len(h)-1])
		return ip != nil && ip.To4() == nil
	}
	if len(h) > 253 {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !labelRe.MatchString(l) {
			return false
		}
	}
	return true
}

// originOK validates scheme://host[:port] (no path, query, userinfo).
func originOK(o string) bool {
	rest, ok := strings.CutPrefix(o, "https://")
	if !ok {
		if rest, ok = strings.CutPrefix(o, "http://"); !ok {
			return false
		}
	}
	host, port := rest, ""
	if strings.HasPrefix(rest, "[") {
		i := strings.Index(rest, "]")
		if i < 0 {
			return false
		}
		host = rest[:i+1]
		switch tail := rest[i+1:]; {
		case tail == "":
		case strings.HasPrefix(tail, ":"):
			port = tail[1:]
		default:
			return false
		}
	} else if h, p, found := strings.Cut(rest, ":"); found {
		host, port = h, p
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
	}
	return hostOK(host)
}

// Validate checks one value of v.
func (v Var) Validate(val string) error {
	if v.Kind != KindEnum {
		if err := safeValue(val); err != nil {
			return err
		}
	}
	switch v.Kind {
	case KindInt:
		n, err := strconv.Atoi(val)
		if err != nil || strconv.Itoa(n) != val || n < v.Min || n > v.Max {
			return fmt.Errorf("must be a whole number from %d to %d", v.Min, v.Max)
		}
	case KindBool:
		if val != "true" && val != "false" {
			return fmt.Errorf("must be true or false")
		}
	case KindEnum:
		for _, o := range v.Options {
			if val == o {
				return nil
			}
		}
		return fmt.Errorf("must be one of %s", strings.Join(v.Options, ", "))
	case KindSize:
		if !sizeRe.MatchString(val) {
			return fmt.Errorf("must be a size like 512, 64k or 10m")
		}
	case KindDuration:
		if !durationRe.MatchString(val) {
			return fmt.Errorf("must be a time like 30s, 10m, 12h or 30d")
		}
	case KindPath:
		if !pathRe.MatchString(val) || strings.Contains(val, "/./") || strings.Contains(val, "/../") {
			return fmt.Errorf("must be a path like /api/ (plain segments, trailing slash, not /)")
		}
	case KindUpstream:
		if !originOK(val) {
			return fmt.Errorf("must be http://host[:port] or https://host[:port] with no path")
		}
	case KindOrigin:
		if val != "*" && !originOK(val) {
			return fmt.Errorf("must be * or http(s)://host[:port]")
		}
	default:
		return fmt.Errorf("unknown kind %q", v.Kind)
	}
	return nil
}
