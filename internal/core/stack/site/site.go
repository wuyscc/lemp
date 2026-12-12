// Package site owns the vhost header format of meow's sites (the installer's
// modules/vhost.sh): what a vhost file says about its site, how that header is
// rendered, how a vhost directory is read and scanned, and which PHP settings a
// site may be given. The installer and the helper both go through it.
package site

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/php"
)

// The vhost header is the installer's: line 1 "# meow-lemp: type=TYPE
// php=VER|-", then "# root: BASE". The panel adds one comment line that the
// installer's parser ignores (it stops at the first non-comment line and only
// reads line 1 and "# root: ").
const (
	rootPrefix = "# root: "
	// ManagedMark marks a vhost the panel rendered and may overwrite.
	ManagedMark = "# managed-by: meow-meow-panel"
	managedLine = ManagedMark + "; saving the site in the panel overwrites this file"
	// UserEditedMark replaces the managed line once a person edited the file
	// by hand: the panel must not re-render it.
	UserEditedMark = ManagedMark + "; user-edited"

	// MaxVhostBytes bounds a vhost Scan reads.
	MaxVhostBytes = 1 << 20

	// RelDocRootSegPattern matches one plain path segment (not starting with '.').
	RelDocRootSegPattern = `[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}`
	// RelDocRootPattern matches a non-empty relative document root of up to 8
	// plain segments, none starting with '.'.
	RelDocRootPattern = `^` + RelDocRootSegPattern + `(?:/` + RelDocRootSegPattern + `){0,7}$`
)

// Types are the installer's site types (SITE_TYPES in modules/site.sh).
var Types = map[string]bool{"php": true, "static": true, "wordpress": true, "laravel": true}

var (
	docRootRe    = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
	relDocRootRe = regexp.MustCompile(RelDocRootPattern)
	digitsRe     = regexp.MustCompile(`^[0-9]+$`)
)

// ValidDocRoot reports whether p is an absolute path of plain segments.
func ValidDocRoot(p string) bool { return docRootRe.MatchString(p) }

// ValidRelDocRoot reports whether r is a valid document root relative to a
// site directory: "" or up to 8 plain segments, none starting with '.' (so no
// "." / ".." / hidden dirs).
func ValidRelDocRoot(r string) bool { return r == "" || relDocRootRe.MatchString(r) }

// Vhost is what a vhost file says about its site.
type Vhost struct {
	Meow    bool // line 1 is the installer's header
	Managed bool // carries ManagedMark (also when UserEdited)
	// UserEdited: the mark says a person owns the content now; a panel
	// re-render would destroy their edits, so it is refused.
	UserEdited     bool
	Type           string
	PHP            string
	Base           string   // "# root:" value, "" if absent
	Names          []string // first server_name
	DocRoot        string   // first root directive
	SSL            bool
	HTTPPort       int
	HTTPSPort      int
	AmbiguousPorts bool
}

// Parse reads the header and the first server_name / root of conf.
func Parse(conf string) Vhost {
	h := nginx.ParseVhostHeader(conf)
	v := Vhost{
		Meow: h.Meow,
		Type: h.Type,
		PHP:  h.PHP,
	}
	lines := strings.Split(conf, "\n")
	for i, l := range lines {
		if i > 0 && v.Meow && strings.HasPrefix(l, "#") {
			if b, ok := strings.CutPrefix(l, rootPrefix); ok && v.Base == "" {
				v.Base = b
			}
			if strings.HasPrefix(l, ManagedMark) {
				v.Managed = true
				v.UserEdited = strings.TrimRight(l, " \t\r") == UserEditedMark
			}
			continue
		}
		f := strings.Fields(strings.TrimSuffix(strings.TrimSpace(l), ";"))
		switch {
		case len(f) > 1 && f[0] == "server_name" && v.Names == nil:
			v.Names = f[1:]
		case len(f) == 2 && f[0] == "root" && v.DocRoot == "" && !strings.HasSuffix(f[1], "/var/lib/meow-lemp/acme"):
			v.DocRoot = f[1]
		}
	}
	listeners := Listeners(conf)
	if len(listeners) > 0 {
		v.HTTPPort, v.HTTPSPort, v.AmbiguousPorts = VhostPorts(listeners)
	}
	for _, l := range listeners {
		v.SSL = v.SSL || l.TLS
		if !v.Managed && v.HTTPPort != DefaultHTTPPort && l.Port == DefaultHTTPPort && !l.TLS {
			v.AmbiguousPorts = true
		}
	}
	return v
}

// HasName reports whether n is one of the server names.
func (v Vhost) HasName(n string) bool {
	for _, x := range v.Names {
		if x == n {
			return true
		}
	}
	return false
}

// TypeFor is the site type for a vhost serving phpVer ("" = static): the type
// of the vhost being replaced when it still fits (wordpress, laravel), else
// php or static.
func TypeFor(phpVer string, prev Vhost) string {
	if Types[prev.Type] && (prev.Type == "static") == (phpVer == "") {
		return prev.Type
	}
	if phpVer == "" {
		return "static"
	}
	return "php"
}

func installHeader(typ, phpVer, root string) string {
	if phpVer == "" {
		phpVer = "-"
	}
	var b strings.Builder
	b.WriteString(nginx.VhostHeaderPrefix)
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
	return b.String()
}

// Header renders the three header lines (each newline-terminated) of a
// panel-managed vhost.
func Header(typ, phpVer, base string) string {
	return installHeader(typ, phpVer, base) + managedLine + "\n"
}

// MarkUserEdited returns conf with the managed line replaced by UserEditedMark
// (added after the header when it has none). A file without the installer's
// header is returned unchanged: it is not the panel's to mark.
func MarkUserEdited(conf string) string {
	if !Parse(conf).Meow {
		return conf
	}
	lines := strings.Split(conf, "\n")
	for i := 1; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "#") {
			break
		}
		if strings.HasPrefix(lines[i], ManagedMark) {
			lines[i] = UserEditedMark
			return strings.Join(lines, "\n")
		}
	}
	at := 1
	for at < len(lines) && strings.HasPrefix(lines[at], rootPrefix) {
		at++
	}
	lines = append(lines[:at], append([]string{UserEditedMark}, lines[at:]...)...)
	return strings.Join(lines, "\n")
}

// Setting is one key `meow php set` accepts (modules/phpcfg.sh PHPCFG_KEYS),
// with the shape of its value.
type Setting struct {
	Key     string `json:"key"`
	Kind    string `json:"kind"` // size | int | onoff | timezone | errlevel
	Example string `json:"example"`
}

// Settings lists the keys a site-facing caller (the panel) may set.
var Settings = []Setting{
	{"upload_max_filesize", "size", "128M"},
	{"post_max_size", "size", "140M"},
	{"memory_limit", "size", "256M"},
	{"max_execution_time", "int", "120"},
	{"max_input_time", "int", "120"},
	{"max_input_vars", "int", "5000"},
	{"max_file_uploads", "int", "50"},
	{"session.gc_maxlifetime", "int", "1440"},
	{"date.timezone", "timezone", "Europe/Berlin"},
	{"display_errors", "onoff", "Off"},
	{"opcache.enable", "onoff", "On"},
	{"error_reporting", "errlevel", "E_ALL & ~E_NOTICE"},
}

// ValidSetting reports whether a 'meow php set' key and value are acceptable
// from an untrusted caller: php.Valid plus length caps, and an error_reporting
// that is at most six digits or a single-spaced E_ expression.
func ValidSetting(key, val string) bool {
	if !php.Valid(key, val) {
		return false
	}
	switch key {
	case "upload_max_filesize", "post_max_size", "memory_limit",
		"max_execution_time", "max_input_time", "max_input_vars", "max_file_uploads", "session.gc_maxlifetime":
		return len(val) <= 10
	case "date.timezone":
		return len(val) <= 64
	case "error_reporting":
		if digitsRe.MatchString(val) {
			return len(val) <= 6
		}
		return len(val) <= 128 && !strings.ContainsAny(val, "\t\n\v\f\r") && !strings.Contains(val, "  ")
	}
	return true
}

// ErrNotRegular is returned by Read when the vhost is not a regular file.
var ErrNotRegular = errors.New("vhost is not a regular file")

// Vhosts is a vhost directory (conf.d).
type Vhosts struct {
	Dir string
}

// In is the vhost directory of an nginx layout.
func In(l nginx.Layout) Vhosts { return Vhosts{Dir: l.VhostDir()} }

// Path is the vhost file of domain.
func (d Vhosts) Path(domain string) string { return filepath.Join(d.Dir, domain+".conf") }

// Snippet is meow's PHP nginx snippet, or "" while it does not exist.
func (d Vhosts) Snippet() string {
	p := path.Join(d.Dir, nginx.PHPSnippetName)
	if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
		return p
	}
	return ""
}

// Read returns the vhost text of domain, "" when there is none. Symlinks
// cannot lead out of the directory; a non-regular entry is ErrNotRegular.
func (d Vhosts) Read(domain string) (string, error) { return d.ReadRel(domain + ".conf") }

// ReadRel is Read for a file path relative to the directory (e.g.
// "snippets/x.conf"), with the same confinement: "" when absent, ErrNotRegular
// for anything but a regular file, and no resolution that leaves the directory.
func (d Vhosts) ReadRel(rel string) (string, error) {
	r, err := os.OpenRoot(d.Dir)
	if err != nil {
		return "", err
	}
	defer r.Close()
	fi, err := r.Lstat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return "", ErrNotRegular
	}
	b, err := r.ReadFile(rel)
	return string(b), err
}

// Found is one installer vhost of a Scan.
type Found struct {
	Domain string
	Vhost  Vhost
}

// Scan lists the installer vhosts in the directory that the panel does not
// manage, sorted by domain. validDomain filters file names.
func (d Vhosts) Scan(validDomain func(string) bool) ([]Found, error) {
	r, err := os.OpenRoot(d.Dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	ents, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return nil, err
	}
	var out []Found
	for _, e := range ents {
		domain, ok := strings.CutSuffix(e.Name(), ".conf")
		if !ok || !validDomain(domain) || !e.Type().IsRegular() {
			continue
		}
		b, err := r.ReadFile(e.Name())
		if err != nil || len(b) > MaxVhostBytes {
			continue
		}
		v := Parse(string(b))
		if !v.Meow || v.Managed || !Types[v.Type] {
			continue
		}
		out = append(out, Found{domain, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}

var (
	// ErrUserEdited is returned by MayReplace when a vhost was edited by hand
	// and reset was not requested.
	ErrUserEdited = errors.New("vhost was edited by hand; reset it to the template to let the panel manage it again")
	// ErrConflict is returned by MayReplace / MayDelete when an existing vhost
	// is not managed by the panel (and not an adopted installer vhost).
	ErrConflict = errors.New("vhost exists and is not managed by the panel")
)

// MayReplace reports whether an existing vhost may be re-rendered:
// foreign files never, installer vhosts only when adopt is true, and
// hand-edited files (UserEdited) only when reset is true.
func MayReplace(v Vhost, exists, adopt, reset bool) error {
	switch {
	case !exists:
		return nil
	case v.UserEdited:
		if reset {
			return nil
		}
		return ErrUserEdited
	case v.Managed || (adopt && v.Meow):
		return nil
	}
	return ErrConflict
}

// MayDelete is MayReplace for removing a site: a hand-edited vhost of a site
// the user deletes goes too.
func MayDelete(v Vhost, exists, adopt bool) error {
	if v.UserEdited {
		return nil
	}
	return MayReplace(v, exists, adopt, false)
}

// ImportCandidate is the result of classifying an installer-made vhost for
// panel import.
type ImportCandidate struct {
	Domain     string
	Type       string
	PHP        string
	Root       string
	SSL        bool
	Importable bool
	Reason     string
}

// ScanImportableAt classifies a vhost whose files live under siteBase.
func ScanImportableAt(domain string, v Vhost, siteBase string, hasPHP func(string) bool) ImportCandidate {
	sc := ImportCandidate{Domain: domain, Type: v.Type, PHP: v.PHP, SSL: v.SSL}
	base := siteBase
	if v.Base != "" {
		base = v.Base
	}
	doc := v.DocRoot
	if doc == "" {
		doc = path.Join(base, "public")
	}
	rel, inside := strings.CutPrefix(doc, base)
	inside = inside && (rel == "" || rel[0] == '/')
	rel = strings.TrimPrefix(rel, "/")
	switch {
	case v.AmbiguousPorts:
		sc.Reason = "HTTP and HTTPS listener ports need manual review"
	case base != siteBase:
		sc.Reason = "site directory is outside the site folder"
	case !inside || !ValidDocRoot(doc):
		sc.Reason = "document root is outside the site directory"
	case !ValidRelDocRoot(rel):
		sc.Reason = "unsupported document root"
	case v.PHP != "" && (hasPHP == nil || !hasPHP(v.PHP)):
		sc.Reason = "PHP " + v.PHP + " is not installed"
	case v.PHP == "" && v.Type != "static":
		sc.Reason = "PHP site without a PHP version"
	default:
		sc.Root = rel
		sc.Importable = true
	}
	return sc
}

// DropName removes name from every server_name directive in conf and keeps
// the rest of the file as it is. A directive that would be left with no name,
// or that shares its line with a comment or another directive, stays as it is.
func DropName(conf, name string) string {
	lines := strings.SplitAfter(conf, "\n")
	for i, l := range lines {
		body := strings.TrimRight(l, "\r\n")
		eol := l[len(body):]
		trimmed := strings.TrimSpace(body)
		if strings.Contains(trimmed, "#") || strings.Count(trimmed, ";") != 1 || !strings.HasSuffix(trimmed, ";") {
			continue
		}
		f := strings.Fields(strings.TrimSuffix(trimmed, ";"))
		if len(f) < 2 || f[0] != "server_name" {
			continue
		}
		keep := slices.DeleteFunc(slices.Clone(f[1:]), func(n string) bool { return n == name })
		if len(keep) == 0 || len(keep) == len(f)-1 {
			continue
		}
		indent := body[:len(body)-len(strings.TrimLeft(body, " \t"))]
		lines[i] = indent + "server_name " + strings.Join(keep, " ") + ";" + eol
	}
	return strings.Join(lines, "")
}
