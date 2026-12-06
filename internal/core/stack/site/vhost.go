package site

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"meow/internal/core/fsx"
)

func isOursText(s string) bool {
	if s == "" {
		return false
	}
	line1, _, _ := strings.Cut(s, "\n")
	return strings.HasPrefix(line1, headerPrefix)
}

func (d Vhosts) readOurs(domain string) (string, error) {
	s, err := d.Read(domain)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", fmt.Errorf("vhost %q does not exist", domain)
	}
	if !isOursText(s) {
		return "", fmt.Errorf("vhost %q is not managed by meow-lemp", domain)
	}
	return s, nil
}

// IsOurs reports whether domain has a regular vhost file whose line 1 starts
// with "# meow-lemp:".
func (d Vhosts) IsOurs(domain string) bool {
	s, err := d.Read(domain)
	return err == nil && isOursText(s)
}

// List returns the sorted list of domains in conf.d/*.conf where IsOurs is true.
func (d Vhosts) List() ([]string, error) {
	ents, err := os.ReadDir(d.Dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		domain, ok := strings.CutSuffix(e.Name(), ".conf")
		if ok && d.IsOurs(domain) {
			out = append(out, domain)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Get reads a header value ("type", "php", or "root") from domain's vhost.
// For "php", "-" is returned as "". For "root", if "# root:" is absent, it
// defaults to filepath.Join(SitesRoot, domain) (with SitesRoot defaulting to "/var/www").
func (d Vhosts) Get(domain, key string) (string, error) {
	s, err := d.readOurs(domain)
	if err != nil {
		return "", err
	}
	v := Parse(s)
	switch key {
	case "type":
		return v.Type, nil
	case "php":
		return v.PHP, nil
	case "root":
		if v.Base != "" {
			return v.Base, nil
		}
		root := d.SitesRoot
		if root == "" {
			root = "/var/www"
		}
		return filepath.Join(root, domain), nil
	default:
		return "", fmt.Errorf("unknown vhost key %q", key)
	}
}

// Write writes a vhost file atomically (mode 0644) with the "# meow-lemp:"
// header, optional "# root:" line, and body.
func (d Vhosts) Write(domain, typ, phpVer, root, body string) error {
	if err := os.MkdirAll(d.Dir, 0o755); err != nil {
		return err
	}
	if phpVer == "" {
		phpVer = "-"
	}
	var b strings.Builder
	b.WriteString(headerPrefix)
	b.WriteString(" type=")
	b.WriteString(typ)
	b.WriteString(" php=")
	b.WriteString(phpVer)
	b.WriteByte('\n')
	if root != "" {
		b.WriteString(rootPrefix)
		b.WriteString(root)
		b.WriteByte('\n')
	}
	b.WriteString(body)
	return fsx.WriteFile(d.Path(domain), []byte(b.String()), 0o644)
}

func includeHasText(s, inc string) bool {
	target := inc + ";"
	for _, line := range strings.Split(s, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "include" && fields[1] == target {
			return true
		}
	}
	return false
}

// IncludeHas reports whether domain is ours and contains an "include <inc>;" directive.
func (d Vhosts) IncludeHas(domain, inc string) bool {
	s, err := d.Read(domain)
	return err == nil && isOursText(s) && includeHasText(s, inc)
}

// IncludeAdd inserts "    include <inc>;" immediately after the first line whose
// first token is "server_name", while dropping any lines whose first token is
// in dropDirectives. It is idempotent if inc is already included, and fails if
// !IsOurs(domain).
func (d Vhosts) IncludeAdd(domain, inc string, dropDirectives ...string) error {
	s, err := d.readOurs(domain)
	if err != nil {
		return err
	}
	if includeHasText(s, inc) {
		return nil
	}
	drop := make(map[string]bool, len(dropDirectives))
	for _, dir := range dropDirectives {
		drop[dir] = true
	}
	hasNL := strings.HasSuffix(s, "\n")
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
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
	return fsx.WriteFile(d.Path(domain), []byte(res), 0o644)
}

// IncludeRemove drops any "include <inc>;" lines matching any of incs. It fails
// if !IsOurs(domain).
func (d Vhosts) IncludeRemove(domain string, incs ...string) error {
	s, err := d.readOurs(domain)
	if err != nil {
		return err
	}
	targets := make(map[string]bool, len(incs))
	for _, inc := range incs {
		targets[inc+";"] = true
	}
	hasNL := strings.HasSuffix(s, "\n")
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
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
	return fsx.WriteFile(d.Path(domain), []byte(res), 0o644)
}
