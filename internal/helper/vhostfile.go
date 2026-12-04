package helper

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
)

// The vhost header is the installer's (modules/vhost.sh): line 1
// "# meow-lemp: type=TYPE php=VER|-", then "# root: BASE". The panel adds one
// comment line that the installer's parser ignores (it stops at the first
// non-comment line and only reads line 1 and "# root: ").
const (
	headerPrefix = "# meow-lemp:"
	rootPrefix   = "# root: "
	// ManagedMark marks a vhost the panel rendered and may overwrite.
	ManagedMark = "# managed-by: meow-lemp-panel"
	// snippetName is the installer's nginx snippet (meow php set) with
	// client_max_body_size and fastcgi_read_timeout; PHP vhosts include it.
	snippetName = "snippets/meow-php.conf"

	maxVhostBytes = 1 << 20
)

// siteTypes are the installer's site types (SITE_TYPES in modules/site.sh).
var siteTypes = map[string]bool{"php": true, "static": true, "wordpress": true, "laravel": true}

var (
	listenSSLRe = regexp.MustCompile(`(?m)^\s*listen\s[^;]*\b443\b[^;]*\bssl\b`)
	docRootRe   = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
)

// vhostFile is what the helper reads out of an existing conf.d vhost.
type vhostFile struct {
	Meow    bool // line 1 is the installer's header
	Managed bool // carries ManagedMark
	Type    string
	PHP     string
	Base    string   // "# root:" value, "" if absent
	Names   []string // first server_name
	DocRoot string   // first root directive
	SSL     bool
}

func parseVhost(conf string) vhostFile {
	var v vhostFile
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

func (v vhostFile) hasName(n string) bool {
	for _, x := range v.Names {
		if x == n {
			return true
		}
	}
	return false
}

// existing reads conf.d/<domain>.conf; "" and a zero vhostFile if absent.
func (s *Server) existing(domain string) (vhostFile, bool, error) {
	conf, err := s.readVhost(domain)
	if err != nil || conf == "" {
		return vhostFile{}, false, err
	}
	return parseVhost(conf), true, nil
}

// mayReplace refuses to change an existing vhost that is not the panel's:
// foreign files never, installer vhosts only when the caller adopts them.
func mayReplace(v vhostFile, exists, adopt bool) error {
	if !exists || v.Managed || (adopt && v.Meow) {
		return nil
	}
	return errf(CodeConflict, "vhost exists and is not managed by the panel")
}

// siteScan lists installer vhosts in conf.d that the panel does not manage.
func (s *Server) siteScan(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	out := SiteScanResult{Sites: []ScannedSite{}}
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	defer r.Close()
	ents, err := fs.ReadDir(r.FS(), ".")
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	for _, e := range ents {
		domain, ok := strings.CutSuffix(e.Name(), ".conf")
		if !ok || !ValidDomain(domain) || !e.Type().IsRegular() {
			continue
		}
		b, err := r.ReadFile(e.Name())
		if err != nil || len(b) > maxVhostBytes {
			continue
		}
		v := parseVhost(string(b))
		if !v.Meow || v.Managed || !siteTypes[v.Type] {
			continue
		}
		out.Sites = append(out.Sites, s.scanned(domain, v))
	}
	sort.Slice(out.Sites, func(i, j int) bool { return out.Sites[i].Domain < out.Sites[j].Domain })
	return out, nil
}

// scanned turns a parsed installer vhost into an import candidate. The panel
// supports sites whose base dir is <sites_root>/<domain> (files, cron, pools
// and backups are jailed there) and whose doc root is inside it.
func (s *Server) scanned(domain string, v vhostFile) ScannedSite {
	site := ScannedSite{Domain: domain, Type: v.Type, PHP: v.PHP, SSL: v.SSL}
	base := path.Join(s.cfg.SitesRoot, domain)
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
	case base != path.Join(s.cfg.SitesRoot, domain):
		site.Reason = "site directory is outside sites_root"
	case !inside || !docRootRe.MatchString(doc):
		site.Reason = "document root is outside the site directory"
	case !ValidRoot(rel):
		site.Reason = "unsupported document root"
	case v.PHP != "" && s.php[v.PHP] == nil:
		site.Reason = "PHP " + v.PHP + " is not installed"
	case v.PHP == "" && v.Type != "static":
		site.Reason = "PHP site without a PHP version"
	default:
		site.Root = rel
		site.Importable = true
	}
	return site
}

// docRootOf is the document root a vhost serves (certbot's webroot).
func (s *Server) docRootOf(domain string) (string, error) {
	v, ok, err := s.existing(domain)
	if err != nil {
		return "", err
	}
	if !ok || !docRootRe.MatchString(v.DocRoot) {
		return "", errf(CodeInvalidArgs, "vhost has no usable document root")
	}
	if fi, err := os.Stat(v.DocRoot); err != nil || !fi.IsDir() {
		return "", errf(CodeInvalidArgs, "document root does not exist")
	}
	return v.DocRoot, nil
}

// snippet is the installer's PHP nginx snippet, or "" while it does not exist.
func (s *Server) snippet() string {
	p := path.Join(s.cfg.NginxDir, snippetName)
	if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
		return p
	}
	return ""
}
