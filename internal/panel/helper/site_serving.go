package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/txn"
	"meow/internal/core/wwwalias"
	"meow/internal/panel/helper/rpc"
)

// siteServing coordinates site vhost/pool step construction, vhost ownership
// checks, and custom port listener verification for a serving change.
type siteServing struct {
	s     *Server
	ports portProbe
}

func (s *Server) serving() siteServing {
	return siteServing{
		s:     s,
		ports: defaultPortProbe(s.cfg.Root),
	}
}

type vhostChange struct {
	steps       []txn.Step
	previousPHP string
}

func (s *Server) writeVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.VhostArgs](raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.serving().writeVhost(ctx, a)
}

// applySiteServing prepares the pool and vhost edits that the serving change
// will apply together.
func (s *Server) applySiteServing(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SiteServingArgs](raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.applyServing(ctx, a)
}

func (s *Server) applyServing(ctx context.Context, a rpc.SiteServingArgs) error {
	return s.serving().apply(ctx, a)
}

func (p siteServing) writeVhost(ctx context.Context, a rpc.VhostArgs) error {
	change, err := p.writeVhostSteps(ctx, a)
	if err != nil {
		return err
	}
	return (helperTxn{s: p.s}).transactServingAfterReload(
		ctx,
		site.ServingChange{Nginx: change.steps},
		p.verifySitePorts(a),
	)
}

func (p siteServing) apply(ctx context.Context, a rpc.SiteServingArgs) error {
	if err := checkDomain(a.Domain); err != nil {
		return err
	}
	var vhost vhostChange
	var nextPHP string
	var err error
	if a.Vhost != nil {
		if a.Vhost.Domain != a.Domain {
			return errf(rpc.CodeInvalidArgs, "vhost domain does not match the site")
		}
		nextPHP = a.Vhost.PHP
		a.Vhost.Adopt = a.Adopt
		vhost, err = p.writeVhostSteps(ctx, *a.Vhost)
	} else {
		vhost, err = p.deleteVhostSteps(a.Domain, a.Adopt)
	}
	if err != nil {
		return err
	}
	if (a.Pool == nil) != (nextPHP == "") || a.Pool != nil && (a.Pool.Domain != a.Domain || a.Pool.PHP != nextPHP) {
		return errf(rpc.CodeInvalidArgs, "pool does not match the site and vhost PHP version")
	}
	inv, err := p.s.loadPHPInventory()
	if err != nil {
		return err
	}
	var afterNginxReload func(context.Context) error
	if a.Vhost != nil {
		afterNginxReload = p.verifySitePorts(*a.Vhost)
	}
	change := site.ServingChange{Nginx: vhost.steps}
	if a.Pool != nil {
		php, step, err := p.writePoolStep(ctx, inv, *a.Pool)
		if err != nil {
			return err
		}
		change.Pool = site.ServingPoolChange{Version: php.Ver, Edit: step}
	}
	previousPHP := vhost.previousPHP
	if previousPHP == "" {
		previousPHP = a.PreviousPHP
	}
	if previousPHP != "" && previousPHP != nextPHP {
		if php := inv.info(previousPHP); php != nil {
			name := site.PoolName(a.Domain)
			if _, err := os.Lstat(filepath.Join(php.PoolDir, name)); err == nil {
				change.RetiredPool = site.ServingPoolChange{Version: php.Ver, Edit: p.s.remove(php.PoolDir, name)}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return errf(rpc.CodeIO, err.Error())
			}
		}
	}
	return (helperTxn{s: p.s, php: inv}).transactServingAfterReload(ctx, change, afterNginxReload)
}

func (p siteServing) writeVhostSteps(ctx context.Context, a rpc.VhostArgs) (vhostChange, error) {
	if err := checkVhost(a); err != nil {
		return vhostChange{}, err
	}
	var php *state.PHP
	var err error
	if a.PHP != "" {
		php, err = p.s.phpInfo(a.PHP)
		if err != nil {
			return vhostChange{}, err
		}
		if php == nil {
			return vhostChange{}, errf(rpc.CodeInvalidArgs, "php version not installed")
		}
	}
	prev, exists, err := p.s.existing(a.Domain)
	if err != nil {
		return vhostChange{}, err
	}
	if err := mayReplace(prev, exists, a.Adopt, a.ResetEdited); err != nil {
		return vhostChange{}, err
	}
	if err := p.checkSiteListeners(ctx, a); err != nil {
		return vhostChange{}, err
	}
	e, paths, err := p.s.registeredSite(a.Domain)
	if err != nil {
		return vhostChange{}, err
	}
	www := wwwalias.Facts{Phase: wwwalias.Edit, Domain: a.Domain, Explicit: a.WWW, VhostNames: prev.Names, DNS: p.s.resolver()}
	if !exists {
		www.Phase = wwwalias.NewSite
		if a.WWWKeepUnknown {
			www.Phase = wwwalias.ReEnable
		}
	}
	certDir := ""
	var info rpc.CertInfo
	if a.SSL {
		if p.s.cfg.CertDir == "" {
			return vhostChange{}, errf(rpc.CodeInvalidArgs, "certificates not configured")
		}
		var dir string
		var ok bool
		info, dir, ok, err = p.s.lookupCert(a.Domain)
		if err != nil {
			return vhostChange{}, err
		}
		if !ok {
			return vhostChange{}, errf(rpc.CodeNoCert, "ssl needs an installed certificate")
		}
		certDir = dir
		www.Cert, www.CertNames = true, info.Names
	}
	decision := wwwalias.Decide(ctx, www)
	if decision.Refuse {
		return vhostChange{}, errf(rpc.CodeCertUnusable, "The certificate does not cover "+wwwalias.Name(a.Domain)+", so serving it needs a new certificate. Turn HTTPS off, turn www on, then set up HTTPS again.")
	}
	if a.SSL && a.CheckCertificate {
		if problem := siteCertificate(a.Domain, strings.Fields(decision.ServerName), info).CheckActivation(time.Now()); problem != nil {
			return vhostChange{}, problem
		}
	}
	conf, err := p.s.renderVhost(a, decision.ServerName, prev, certDir, php, e, paths)
	if err != nil {
		return vhostChange{}, err
	}
	auth := p.s.remove(p.s.cfg.HtpasswdDir, a.Domain)
	if a.BasicAuth != nil {
		line := a.BasicAuth.User + ":" + a.BasicAuth.Hash + "\n"
		// nginx workers (web user) read the file at request time.
		auth = p.s.put(p.s.cfg.HtpasswdDir, a.Domain, line, 0o640, p.s.cfg.WebGID)
	}
	vhost := p.s.put(p.s.cfg.NginxDir, a.Domain+".conf", conf, 0o644, -1)
	steps := []txn.Step{p.s.prepareDocRoot(paths.Code, a.Root, e.UID), auth, vhost}
	if app := p.s.siteURLStep(ctx, a, prev, e, paths); app != nil {
		steps = append(steps, app)
	}
	return vhostChange{steps: steps, previousPHP: prev.PHP}, nil
}

func (p siteServing) deleteVhostSteps(domain string, adopt bool) (vhostChange, error) {
	if !rpc.ValidDomain(domain) {
		return vhostChange{}, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	prev, exists, err := p.s.existing(domain)
	if err != nil {
		return vhostChange{}, err
	}
	if err := mayDelete(prev, exists, adopt); err != nil {
		return vhostChange{}, err
	}
	return vhostChange{steps: []txn.Step{
		p.s.remove(p.s.cfg.NginxDir, domain+".conf"),
		p.s.remove(p.s.cfg.HtpasswdDir, domain),
	}, previousPHP: prev.PHP}, nil
}

func (p siteServing) writePoolStep(ctx context.Context, inv phpInventory, a rpc.PoolArgs) (*state.PHP, txn.Step, error) {
	if err := checkPool(a); err != nil {
		return nil, nil, err
	}
	php := inv.info(a.PHP)
	if php == nil {
		return nil, nil, errf(rpc.CodeInvalidArgs, "php version not installed")
	}
	e, paths, err := p.s.registeredSite(a.Domain)
	if err != nil {
		return nil, nil, err
	}
	if err := p.s.isolationHost(inv).EnsureOPcache(ctx, php.Ver); err != nil {
		if he, ok := busyError(err); ok {
			return nil, nil, he
		}
		return nil, nil, errf(rpc.CodeExecFailed, err.Error())
	}
	conf, err := p.s.renderPool(a, php, e, paths)
	if err != nil {
		return nil, nil, err
	}
	return php, p.s.put(php.PoolDir, site.PoolName(a.Domain), conf, 0o644, -1), nil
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

func (p siteServing) checkSiteListeners(ctx context.Context, a rpc.VhostArgs) error {
	http, https := site.Ports(a.HTTPPort, a.HTTPSPort)
	if http == site.DefaultHTTPPort && (!a.SSL || https == site.DefaultHTTPSPort) {
		return nil
	}
	res, err := p.s.run(ctx, rpc.CodeNginxTestFailed, "nginx", "-T")
	p.s.fixNginxLabels(ctx)
	if err != nil {
		return err
	}
	listeners := site.Listeners(string(res))
	if http != site.DefaultHTTPPort {
		if err := p.checkSitePort(listeners, "http_port", http, false); err != nil {
			return err
		}
	}
	if a.SSL && https != site.DefaultHTTPSPort {
		return p.checkSitePort(listeners, "https_port", https, true)
	}
	return nil
}

func (p siteServing) checkSitePort(listeners []site.Listener, field string, port int, tls bool) error {
	inNginx := false
	for _, listener := range listeners {
		if listener.Port != port {
			continue
		}
		if listener.TLS != tls {
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("port %d already uses the other protocol in Nginx", port)}
		}
		inNginx = true
	}
	if inNginx {
		return nil
	}
	portStr := strconv.Itoa(port)
	if err := p.ports.checkBind("tcp4", net.JoinHostPort("0.0.0.0", portStr)); err != nil {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("Nginx cannot bind TCP port %d. Check for another service using it", port)}
	}
	if nginx.HasIPv6() {
		if err := p.ports.checkBind("tcp6", net.JoinHostPort("::", portStr)); err != nil {
			return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: fmt.Sprintf("Nginx cannot bind IPv6 TCP port %d. Check for another service using it", port)}
		}
	}
	return nil
}

// systemctl reload reports that nginx accepted the signal. Check that the
// master actually opened the custom sockets before committing the change.
func (p siteServing) verifySitePorts(a rpc.VhostArgs) func(context.Context) error {
	http, https := site.Ports(a.HTTPPort, a.HTTPSPort)
	if http == site.DefaultHTTPPort && (!a.SSL || https == site.DefaultHTTPSPort) {
		return nil
	}
	return func(ctx context.Context) error {
		if http != site.DefaultHTTPPort {
			if err := p.ports.waitOpen(ctx, "http_port", http); err != nil {
				return err
			}
		}
		if a.SSL && https != site.DefaultHTTPSPort {
			return p.ports.waitOpen(ctx, "https_port", https)
		}
		return nil
	}
}
