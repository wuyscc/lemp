package helper

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"meow/internal/core/stack/site"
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
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	found, err := s.vhosts().Scan(rpc.ValidDomain)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	out := rpc.SiteScanResult{Sites: []rpc.ScannedSite{}}
	for _, f := range found {
		out.Sites = append(out.Sites, s.scanned(f.Domain, f.Vhost, inventory))
	}
	return out, nil
}

// scanned turns a parsed installer vhost into an import candidate.
func (s *Server) scanned(domain string, v site.Vhost, inventory phpInventory) rpc.ScannedSite {
	c := site.ScanImportable(domain, v, s.cfg.SitesRoot, inventory.has)
	return rpc.ScannedSite{
		Domain:     c.Domain,
		Type:       c.Type,
		PHP:        c.PHP,
		Root:       c.Root,
		SSL:        c.SSL,
		Importable: c.Importable,
		Reason:     c.Reason,
	}
}

// docRootOf is the document root a vhost serves (certbot's webroot).
func (s *Server) docRootOf(domain string) (string, error) {
	v, ok, err := s.existing(domain)
	if err != nil {
		return "", err
	}
	if !ok || !site.ValidDocRoot(v.DocRoot) {
		return "", errf(rpc.CodeNoDocRoot, "vhost has no usable document root")
	}
	if fi, err := os.Stat(v.DocRoot); err != nil || !fi.IsDir() {
		return "", errf(rpc.CodeNoDocRoot, "document root does not exist")
	}
	return v.DocRoot, nil
}
