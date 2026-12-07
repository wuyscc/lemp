package site

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
)

func (d Vhosts) readOurs(domain string) (string, error) {
	s, err := d.Read(domain)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", fmt.Errorf("vhost %q does not exist", domain)
	}
	if !nginx.ParseVhostHeader(s).Meow {
		return "", fmt.Errorf("vhost %q is not managed by meow-lemp", domain)
	}
	return s, nil
}

// IsOurs reports whether domain has a regular vhost file whose line 1 starts
// with "# meow-lemp:".
func (d Vhosts) IsOurs(domain string) bool {
	s, err := d.Read(domain)
	return err == nil && nginx.ParseVhostHeader(s).Meow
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
	return sys.WriteFile(d.Path(domain), []byte(b.String()), 0o644)
}

// IncludeHas reports whether domain is ours and contains an "include <inc>;" directive.
func (d Vhosts) IncludeHas(domain, inc string) bool {
	s, err := d.Read(domain)
	return err == nil && nginx.ParseVhostHeader(s).Meow && nginx.HasInclude(s, inc)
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
	res := nginx.InsertInclude(s, inc, dropDirectives...)
	if res == s {
		return nil
	}
	return sys.WriteFile(d.Path(domain), []byte(res), 0o644)
}

// IncludeRemove drops any "include <inc>;" lines matching any of incs. It fails
// if !IsOurs(domain).
func (d Vhosts) IncludeRemove(domain string, incs ...string) error {
	s, err := d.readOurs(domain)
	if err != nil {
		return err
	}
	res := nginx.RemoveInclude(s, incs...)
	return sys.WriteFile(d.Path(domain), []byte(res), 0o644)
}
