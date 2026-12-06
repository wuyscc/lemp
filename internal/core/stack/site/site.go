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
	headerPrefix = "# meow-lemp:"
	rootPrefix   = "# root: "
	// ManagedMark marks a vhost the panel rendered and may overwrite.
	ManagedMark = "# managed-by: meow-lemp-panel"
	managedLine = ManagedMark + "; saving the site in the panel overwrites this file"
	// UserEditedMark replaces the managed line once a person edited the file
	// by hand: the panel must not re-render it.
	UserEditedMark = ManagedMark + "; user-edited"

	// MaxVhostBytes bounds a vhost Scan reads.
	MaxVhostBytes = 1 << 20
)

// Types are the installer's site types (SITE_TYPES in modules/site.sh).
var Types = map[string]bool{"php": true, "static": true, "wordpress": true, "laravel": true}

var (
	listenSSLRe = regexp.MustCompile(`(?m)^\s*listen\s[^;]*\b443\b[^;]*\bssl\b`)
	docRootRe   = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
	digitsRe    = regexp.MustCompile(`^[0-9]+$`)
)

// ValidDocRoot reports whether p is an absolute path of plain segments.
func ValidDocRoot(p string) bool { return docRootRe.MatchString(p) }

// Vhost is what a vhost file says about its site.
type Vhost struct {
	Meow    bool // line 1 is the installer's header
	Managed bool // carries ManagedMark (also when UserEdited)
	// UserEdited: the mark says a person owns the content now; a panel
	// re-render would destroy their edits, so it is refused.
	UserEdited bool
	Type       string
	PHP        string
	Base       string   // "# root:" value, "" if absent
	Names      []string // first server_name
	DocRoot    string   // first root directive
	SSL        bool
}

// Parse reads the header and the first server_name / root of conf.
func Parse(conf string) Vhost {
	var v Vhost
	lines := strings.Split(conf, "\n")
	if len(lines) > 0 && strings.HasPrefix(lines[0], headerPrefix) {
		v.Meow = true
		for _, w := range strings.Fields(lines[0][len(headerPrefix):]) {
			switch k, val, _ := strings.Cut(w, "="); k {
			case "type":
				v.Type = val
			case "php":
				if val != "-" {
					v.PHP = val
				}
			}
		}
	}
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
		case len(f) == 2 && f[0] == "root" && v.DocRoot == "":
			v.DocRoot = f[1]
		}
	}
	v.SSL = listenSSLRe.MatchString(conf)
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

// Header renders the three header lines (each newline-terminated) of a
// panel-managed vhost.
func Header(typ, phpVer, base string) string {
	if phpVer == "" {
		phpVer = "-"
	}
	return headerPrefix + " type=" + typ + " php=" + phpVer + "\n" + rootPrefix + base + "\n" + managedLine + "\n"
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

// Vhosts is a vhost directory (conf.d). SitesRoot is the default base dir
// returned by Get(domain, "root") when a vhost has no "# root:" header line.
type Vhosts struct {
	Dir       string
	SitesRoot string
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
