// Package snippets is the catalogue of nginx config fragments a site can
// switch on (security headers, caching, CORS, ...). Each snippet is an
// embedded text/template with typed, validated variables, so the library path
// never accepts raw nginx text (that is the editor's job). A snippet renders
// to a file the site's vhost includes: conf.d/snippets/<domain>--<name>.conf
// inside the server block, and, for the few that need http-level directives
// (rate limiting zones), <domain>--<name>.http.conf before it.
//
// The package is pure: it renders text and validates values, nothing else.
package snippets

import (
	"bytes"
	"embed"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"text/template"
)

//go:embed tmpl/*.tmpl
var tmplFS embed.FS

var tmpl = template.Must(template.New("").Option("missingkey=error").ParseFS(tmplFS, "tmpl/*.tmpl"))

// HeaderPrefix starts the first line of every rendered file; the helper only
// overwrites or removes files that carry it.
const HeaderPrefix = "# meow-snippet:"

// Snippet is one catalogue entry.
type Snippet struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Vars        []Var  `json:"vars"`
	// HTTP: the snippet also has a part that lives at http level.
	HTTP bool `json:"http"`
	// check is a cross-field validation of the resolved values.
	check func(map[string]string) error
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

// ValidName reports whether n has the shape of a snippet name (it need not exist).
func ValidName(n string) bool { return nameRe.MatchString(n) }

// Catalogue returns every snippet, sorted by name. The result is a copy.
func Catalogue() []Snippet {
	out := make([]Snippet, len(catalogue))
	copy(out, catalogue)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Lookup finds a snippet by name.
func Lookup(name string) (Snippet, bool) {
	for _, s := range catalogue {
		if s.Name == name {
			return s, true
		}
	}
	return Snippet{}, false
}

// Resolve merges vars over the defaults and validates the result. Unknown
// names, values that fail their kind and missing required values are errors;
// the error text names the variable.
func (s Snippet) Resolve(vars map[string]string) (map[string]string, error) {
	known := map[string]bool{}
	for _, v := range s.Vars {
		known[v.Name] = true
	}
	for k := range vars {
		if !known[k] {
			return nil, fmt.Errorf("unknown variable %q", k)
		}
	}
	out := make(map[string]string, len(s.Vars))
	for _, v := range s.Vars {
		val := vars[v.Name]
		if val == "" {
			if v.Required {
				return nil, fmt.Errorf("variable %s is required", v.Name)
			}
			val = v.Default
		}
		if err := v.Validate(val); err != nil {
			return nil, fmt.Errorf("variable %s %v", v.Name, err)
		}
		out[v.Name] = val
	}
	if s.check != nil {
		if err := s.check(out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Rendered is a snippet rendered for one site.
type Rendered struct {
	Name string
	// Vars are the resolved variables (defaults filled in): what to store.
	Vars map[string]string
	// Server is the file included inside the server block; HTTP, when not
	// empty, is the file included at http level (before the server block).
	Server string
	HTTP   string
}

var domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// ServerFile is the file name, relative to conf.d, of the server part.
func ServerFile(domain, name string) string { return "snippets/" + domain + "--" + name + ".conf" }

// HTTPFile is the file name, relative to conf.d, of the http part.
func HTTPFile(domain, name string) string { return "snippets/" + domain + "--" + name + ".http.conf" }

// zone names an nginx shared-memory zone unique to the domain (a domain has
// no underscore, so the mapping is injective).
func zone(domain string) string {
	return strings.NewReplacer(".", "_d_", "-", "_h_").Replace(domain)
}

type data struct {
	Domain, Zone string
	V            map[string]string
}

// Render resolves vars and renders the snippet for domain.
func Render(name, domain string, vars map[string]string) (Rendered, error) {
	s, ok := Lookup(name)
	if !ok {
		return Rendered{}, fmt.Errorf("unknown snippet %q", name)
	}
	if !domainRe.MatchString(domain) || strings.Contains(domain, "..") {
		return Rendered{}, fmt.Errorf("invalid domain")
	}
	res, err := s.Resolve(vars)
	if err != nil {
		return Rendered{}, err
	}
	d := data{Domain: domain, Zone: zone(domain), V: res}
	r := Rendered{Name: name, Vars: res}
	if r.Server, err = exec(name+".conf.tmpl", name, domain, d); err != nil {
		return Rendered{}, err
	}
	if s.HTTP {
		if r.HTTP, err = exec(name+".http.conf.tmpl", name, domain, d); err != nil {
			return Rendered{}, err
		}
	}
	return r, nil
}

func exec(file, name, domain string, d data) (string, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s domain=%s\n# Written by the meow panel. Applying or removing the snippet there rewrites or deletes this file.\n\n", HeaderPrefix, name, domain)
	if err := tmpl.ExecuteTemplate(&b, file, d); err != nil {
		return "", fmt.Errorf("render %s: %w", name, err)
	}
	return b.String(), nil
}

// Owned reports whether conf starts with a snippet header.
func Owned(conf string) bool { return strings.HasPrefix(conf, HeaderPrefix) }

// FileOwner returns the domain of a snippet file the panel wrote: base (the
// file name inside conf.d/snippets) and the header line of conf must name the
// same snippet and domain. ok is false for anything else, a hand-edited file
// that lost its header included, which must never be touched.
func FileOwner(base, conf string) (domain string, ok bool) {
	line, _, _ := strings.Cut(conf, "\n")
	rest, found := strings.CutPrefix(line, HeaderPrefix+" ")
	if !found {
		return "", false
	}
	f := strings.Fields(rest)
	if len(f) != 2 || !ValidName(f[0]) {
		return "", false
	}
	d, found := strings.CutPrefix(f[1], "domain=")
	if !found || !domainRe.MatchString(d) || strings.Contains(d, "..") {
		return "", false
	}
	if base != path.Base(ServerFile(d, f[0])) && base != path.Base(HTTPFile(d, f[0])) {
		return "", false
	}
	return d, true
}

// SiteFile reports whether base has the shape of a snippet file of domain:
// <domain>--<name>.conf or <domain>--<name>.http.conf. A snippet name has no
// dot, so the file of one domain never matches another (a.b--c.d--x.conf is
// a.b--c.d's, not a.b's).
func SiteFile(domain, base string) bool {
	rest, ok := strings.CutPrefix(base, domain+"--")
	if !ok {
		return false
	}
	name, ok := strings.CutSuffix(rest, ".conf")
	if !ok {
		return false
	}
	name = strings.TrimSuffix(name, ".http")
	return ValidName(name)
}
