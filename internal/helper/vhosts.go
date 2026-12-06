package helper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"strings"

	"meow/internal/core/stack/site"
)

// ManagedMark marks a vhost the panel rendered and may overwrite.
const ManagedMark = site.ManagedMark

func (s *Server) vhosts() site.Vhosts { return site.Vhosts{Dir: s.cfg.NginxDir} }

// readVhost returns the managed vhost of domain ("" if none).
func (s *Server) readVhost(domain string) (string, error) {
	conf, err := s.vhosts().Read(domain)
	switch {
	case errors.Is(err, site.ErrNotRegular):
		return "", errf(CodePathEscape, "managed vhost is not a regular file")
	case err != nil:
		return "", errf(CodeIO, err.Error())
	}
	return conf, nil
}

// existing reads conf.d/<domain>.conf; "" and a zero Vhost if absent.
func (s *Server) existing(domain string) (site.Vhost, bool, error) {
	conf, err := s.readVhost(domain)
	if err != nil || conf == "" {
		return site.Vhost{}, false, err
	}
	return site.Parse(conf), true, nil
}

// mayReplace refuses to re-render an existing vhost that is not the panel's:
// foreign files never, installer vhosts only when the caller adopts them, and
// files a person edited by hand (the user-edited mark) only on an explicit reset.
func mayReplace(v site.Vhost, exists, adopt, reset bool) error {
	switch {
	case !exists:
		return nil
	case v.UserEdited:
		if reset {
			return nil
		}
		return errf(CodeConflict, "vhost was edited by hand; reset it to the template to let the panel manage it again")
	case v.Managed || (adopt && v.Meow):
		return nil
	}
	return errf(CodeConflict, "vhost exists and is not managed by the panel")
}

// mayDelete is mayReplace for removing a site: a hand-edited vhost of a site
// the user deletes goes too.
func mayDelete(v site.Vhost, exists, adopt bool) error {
	if v.UserEdited {
		return nil
	}
	return mayReplace(v, exists, adopt, false)
}

// siteScan lists installer vhosts in conf.d that the panel does not manage.
func (s *Server) siteScan(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	found, err := s.vhosts().Scan(ValidDomain)
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	out := SiteScanResult{Sites: []ScannedSite{}}
	for _, f := range found {
		out.Sites = append(out.Sites, s.scanned(f.Domain, f.Vhost))
	}
	return out, nil
}

// scanned turns a parsed installer vhost into an import candidate. The panel
// supports sites whose base dir is <sites_root>/<domain> (files, cron, pools
// and backups are jailed there) and whose doc root is inside it.
func (s *Server) scanned(domain string, v site.Vhost) ScannedSite {
	sc := ScannedSite{Domain: domain, Type: v.Type, PHP: v.PHP, SSL: v.SSL}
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
		sc.Reason = "site directory is outside sites_root"
	case !inside || !site.ValidDocRoot(doc):
		sc.Reason = "document root is outside the site directory"
	case !ValidRoot(rel):
		sc.Reason = "unsupported document root"
	case v.PHP != "" && s.php[v.PHP] == nil:
		sc.Reason = "PHP " + v.PHP + " is not installed"
	case v.PHP == "" && v.Type != "static":
		sc.Reason = "PHP site without a PHP version"
	default:
		sc.Root = rel
		sc.Importable = true
	}
	return sc
}

// docRootOf is the document root a vhost serves (certbot's webroot).
func (s *Server) docRootOf(domain string) (string, error) {
	v, ok, err := s.existing(domain)
	if err != nil {
		return "", err
	}
	if !ok || !site.ValidDocRoot(v.DocRoot) {
		return "", errf(CodeInvalidArgs, "vhost has no usable document root")
	}
	if fi, err := os.Stat(v.DocRoot); err != nil || !fi.IsDir() {
		return "", errf(CodeInvalidArgs, "document root does not exist")
	}
	return v.DocRoot, nil
}
