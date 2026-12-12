package helper

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
	"meow/internal/core/stack/site"
	"meow/internal/core/wwwalias"
	"meow/internal/panel/helper/rpc"
)

func (s *Server) vhosts() site.Vhosts { return site.Vhosts{Dir: s.cfg.NginxDir} }

// readVhost returns the managed vhost of domain ("" if none).
func (s *Server) readVhost(domain string) (string, error) {
	conf, err := s.vhosts().Read(domain)
	switch {
	case errors.Is(err, site.ErrNotRegular):
		return "", errf(rpc.CodePathEscape, "managed vhost is not a regular file")
	case err != nil:
		return "", errf(rpc.CodeIO, err.Error())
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

func mapOwnershipErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, site.ErrUserEdited):
		return errf(rpc.CodeVhostUserEdited, err.Error())
	case errors.Is(err, site.ErrConflict):
		return errf(rpc.CodeConflict, err.Error())
	default:
		return err
	}
}

func mayReplace(v site.Vhost, exists, adopt, reset bool) error {
	return mapOwnershipErr(site.MayReplace(v, exists, adopt, reset))
}

func mayDelete(v site.Vhost, exists, adopt bool) error {
	return mapOwnershipErr(site.MayDelete(v, exists, adopt))
}

// siteScan lists installer vhosts in conf.d that the panel does not manage.
func (s *Server) siteScan(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteScanArgs](raw)
	if err != nil {
		return nil, err
	}
	if a.Domain != "" || a.CreationKey != "" {
		return s.scanAppSite(a)
	}
	found, err := s.vhosts().Scan(rpc.ValidDomain)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	reg := isolation.RegistryAt(s.cfg.Root)
	out := rpc.SiteScanResult{Sites: []rpc.ScannedSite{}}
	for _, f := range found {
		e, ok, err := reg.Get(f.Domain)
		if err != nil || !ok {
			continue
		}
		paths, err := isolation.PathsFor(s.cfg.Root, f.Domain)
		if err != nil {
			continue
		}
		out.Sites = append(out.Sites, s.scanned(f.Domain, f.Vhost, e, paths, inventory))
	}
	return out, nil
}

// wwwDNSTimeout bounds the www.<domain> lookup of a site read, so a slow
// resolver delays the site page by at most this much.
const wwwDNSTimeout = 2 * time.Second

// siteWWW reports whether domain's vhost serves www.<domain>. A missing vhost
// serves nothing. With CheckDNS it also says whether www.<domain> resolves.
func (s *Server) siteWWW(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteWWWArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	v, _, err := s.existing(a.Domain)
	if err != nil {
		return nil, err
	}
	out := rpc.SiteWWWResult{WWW: v.HasName(wwwalias.Name(a.Domain))}
	if a.CheckDNS {
		ctx, cancel := context.WithTimeout(ctx, wwwDNSTimeout)
		defer cancel()
		out.DNS = wwwDNS(s.resolver().Lookup(ctx, wwwalias.Name(a.Domain)).Status)
	}
	return out, nil
}

func wwwDNS(status resolver.Status) string {
	switch status {
	case resolver.Found:
		return rpc.WWWDNSResolves
	case resolver.NotFound:
		return rpc.WWWDNSMissing
	}
	return rpc.WWWDNSUnknown
}

func (s *Server) scanAppSite(a rpc.SiteScanArgs) (rpc.SiteScanResult, error) {
	out := rpc.SiteScanResult{Sites: []rpc.ScannedSite{}}
	if !rpc.ValidDomain(a.Domain) || !isolation.ValidCreationKey(a.CreationKey) {
		return out, errf(rpc.CodeInvalidArgs, "invalid application site identity")
	}
	e, ok, err := isolation.RegistryAt(s.cfg.Root).Get(a.Domain)
	if err != nil {
		return out, errf(rpc.CodeIO, err.Error())
	}
	if !ok || isolation.CheckCreation(e, a.CreationKey) != nil {
		return out, nil
	}
	v, found, err := s.existing(a.Domain)
	if err != nil || !found || !v.Meow || (!v.Managed && !v.UserEdited) {
		return out, err
	}
	paths, err := isolation.PathsFor(s.cfg.Root, a.Domain)
	if err != nil {
		return out, err
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return out, err
	}
	out.Sites = append(out.Sites, s.scanned(a.Domain, v, e, paths, inventory))
	return out, nil
}

// scanned turns a parsed installer vhost into an import candidate.
func (s *Server) scanned(domain string, v site.Vhost, e isolation.Entry, paths isolation.Paths, inventory phpInventory) rpc.ScannedSite {
	c := site.ScanImportableAt(domain, v, paths.Code, inventory.has)
	http, https := site.Ports(v.HTTPPort, v.HTTPSPort)
	return rpc.ScannedSite{
		HostID:     e.ID,
		Domain:     c.Domain,
		User:       e.User,
		Dir:        paths.Base,
		Type:       c.Type,
		PHP:        c.PHP,
		Root:       c.Root,
		SSL:        c.SSL,
		HTTPPort:   http,
		HTTPSPort:  https,
		Importable: c.Importable,
		Reason:     c.Reason,
	}
}
