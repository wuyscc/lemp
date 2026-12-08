package helper

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/template"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

// LogDir is where vhost access/error logs go; never taken from input.
const LogDir = "/var/log/nginx"

// IniFile is the panel's per-version drop-in; "zz-" sorts it after the
// installer's 99-lemp.ini.
const IniFile = "zz-meow-panel.ini"

//go:embed templates/*.tmpl
var tmplFS embed.FS

var tmpl = template.Must(template.New("").Option("missingkey=error").ParseFS(tmplFS, "templates/*.tmpl"))

// iniPairs renders an allowlisted ini map in stable key order.
func iniPairs(m map[string]int) []site.PoolIni {
	out := make([]site.PoolIni, 0, len(m))
	for k, v := range m {
		out = append(out, site.PoolIni{Key: k, Value: strconv.Itoa(v) + rpc.IniLimits[k].Unit})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func render(name string, data any) (string, error) {
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, data); err != nil {
		return "", errf(rpc.CodeInternal, err.Error())
	}
	return b.String(), nil
}

// sockPath names the socket per version so two pools of one domain (during a
// version switch) never share a socket.
func sockPath(p *state.PHP, domain string) string {
	return site.PanelPoolSpec.SockPath(p.SockDir, p.Ver, domain)
}

// sessionDir is the per-site PHP session dir: helper-fixed, outside the doc root.
func (s *Server) sessionDir(domain string) string { return s.cfg.SessionDir + "/" + domain }

func poolFile(domain string) string { return site.PanelPoolSpec.ConfFile(domain) }

// renderVhost renders conf.d/<domain>.conf. prev is the vhost being replaced
// (zero if none): its installer type and www alias are kept. certDir is the
// directory of the certificate to serve over HTTPS ("" = HTTP only).
func (s *Server) renderVhost(a rpc.VhostArgs, prev site.Vhost, certDir string, php *state.PHP) (string, error) {
	base := path.Join(s.cfg.SitesRoot, a.Domain)
	names := a.Domain
	if prev.HasName("www." + a.Domain) {
		names += " www." + a.Domain
	}
	redirects := make([]site.PanelVhostRedirect, len(a.Redirects))
	for i, r := range a.Redirects {
		redirects[i] = site.PanelVhostRedirect{From: r.From, To: r.To, Code: r.Code}
	}
	snippets, httpSnippets := s.snippetIncludes(a.Domain, a.Snippets)
	data := site.PanelVhostData{
		Header:       site.Header(site.TypeFor(a.PHP, prev), a.PHP, base),
		Domain:       a.Domain,
		Names:        names,
		DocRoot:      path.Join(base, a.Root),
		LogDir:       LogDir,
		CertDir:      certDir,
		BasicAuth:    a.BasicAuth != nil,
		Htpasswd:     s.cfg.HtpasswdDir + "/" + a.Domain,
		Redirects:    redirects,
		Snippet:      s.vhosts().Snippet(),
		Snippets:     snippets,
		HTTPSnippets: httpSnippets,
		DisableIPv6:  !nginx.HasIPv6(),
	}
	if php != nil {
		data.Sock = sockPath(php, a.Domain)
	}
	out, err := site.RenderPanelVhost(data)
	if err != nil {
		return "", errf(rpc.CodeInternal, err.Error())
	}
	return out, nil
}

func (s *Server) renderPool(a rpc.PoolArgs, p *state.PHP, user string) (string, error) {
	return site.RenderPool(site.PoolConfig{
		Header:      site.PanelPoolSpec.Header,
		Domain:      a.Domain,
		Name:        "lemp-" + a.Domain, // distinct from the installer pool it replaces
		User:        user,
		ListenUser:  s.cfg.WebUser,
		Sock:        sockPath(p, a.Domain),
		PM:          a.PM,
		MaxChildren: a.MaxChildren,
		SiteDir:     path.Join(s.cfg.SitesRoot, a.Domain),
		SessionDir:  s.sessionDir(a.Domain),
		Ini:         iniPairs(a.Ini),
	}), nil
}

func (s *Server) writeVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.VhostArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkVhost(a); err != nil {
		return nil, err
	}
	var php *state.PHP
	if a.PHP != "" {
		php, err = s.phpInfo(a.PHP)
		if err != nil {
			return nil, err
		}
		if php == nil {
			return nil, errf(rpc.CodeInvalidArgs, "php version not installed")
		}
	}
	prev, exists, err := s.existing(a.Domain)
	if err != nil {
		return nil, err
	}
	if err := mayReplace(prev, exists, a.Adopt, a.ResetEdited); err != nil {
		return nil, err
	}
	certDir := ""
	if a.SSL {
		if s.cfg.CertDir == "" {
			return nil, errf(rpc.CodeInvalidArgs, "certificates not configured")
		}
		_, dir, ok, err := s.lookupCert(a.Domain)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errf(rpc.CodeNoCert, "ssl needs an installed certificate")
		}
		certDir = dir
	}
	conf, err := s.renderVhost(a, prev, certDir, php)
	if err != nil {
		return nil, err
	}
	if err := s.ensureDocRoot(a.Domain, a.Root); err != nil {
		return nil, err
	}
	auth := s.remove(s.cfg.HtpasswdDir, a.Domain)
	if a.BasicAuth != nil {
		line := a.BasicAuth.User + ":" + a.BasicAuth.Hash + "\n"
		// nginx workers (web user) read the file at request time.
		auth = s.put(s.cfg.HtpasswdDir, a.Domain, line, 0o640, s.cfg.WebGID)
	}
	vhost := s.put(s.cfg.NginxDir, a.Domain+".conf", conf, 0o644, -1)
	if err := s.transact(ctx, []txn.Step{auth, vhost}, "nginx"); err != nil {
		return nil, err
	}
	s.dropInstallerPools(ctx, a.Domain)
	return struct{}{}, nil
}

func (s *Server) deleteVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DeleteVhostArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	prev, exists, err := s.existing(a.Domain)
	if err != nil {
		return nil, err
	}
	if err := mayDelete(prev, exists, a.Adopt); err != nil {
		return nil, err
	}
	steps := []txn.Step{
		s.remove(s.cfg.NginxDir, a.Domain+".conf"),
		s.remove(s.cfg.HtpasswdDir, a.Domain),
	}
	if err := s.transact(ctx, steps, "nginx"); err != nil {
		return nil, err
	}
	s.dropInstallerPools(ctx, a.Domain)
	return struct{}{}, nil
}

func (s *Server) writePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PoolArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := checkPool(a); err != nil {
		return nil, err
	}
	p, err := s.phpInfo(a.PHP)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errf(rpc.CodeInvalidArgs, "php version not installed")
	}
	user, uid, gid, err := s.siteUser(a.Domain)
	if err != nil {
		return nil, err
	}
	conf, err := s.renderPool(a, p, user)
	if err != nil {
		return nil, err
	}
	if err := s.ensureSessionDir(a.Domain, uid, gid); err != nil {
		return nil, err
	}
	return struct{}{}, (helperTxn{s: s, php: p}).transact(ctx, []txn.Step{s.put(p.PoolDir, poolFile(a.Domain), conf, 0o644, -1)}, "php-fpm:"+p.Ver)
}

func (s *Server) deletePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DeletePoolArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.phpInfo(a.PHP)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) || p == nil {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain or php version")
	}
	return struct{}{}, (helperTxn{s: s, php: p}).transact(ctx, []txn.Step{s.remove(p.PoolDir, poolFile(a.Domain))}, "php-fpm:"+p.Ver)
}

func (s *Server) writeIni(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.IniArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.phpInfo(a.PHP)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errf(rpc.CodeInvalidArgs, "php version not installed")
	}
	if k, m := rpc.CheckIni(a.Ini); k != "" {
		return nil, errf(rpc.CodeInvalidArgs, "ini "+k+" "+m)
	}
	st := s.remove(p.IniDir, IniFile)
	if len(a.Ini) > 0 {
		conf, err := render("php.ini.tmpl", iniPairs(a.Ini))
		if err != nil {
			return nil, err
		}
		st = s.put(p.IniDir, IniFile, conf, 0o644, -1)
	}
	return struct{}{}, (helperTxn{s: s, php: p}).transact(ctx, []txn.Step{st}, "php-fpm:"+p.Ver)
}

// ensureDocRoot creates <sites_root>/<domain>[/<root>] (0755, web user) via
// os.Root, so symlinks cannot lead outside sites_root.
func (s *Server) ensureDocRoot(domain, root string) error {
	r, err := os.OpenRoot(s.cfg.SitesRoot)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	p := ""
	segs := []string{domain}
	if root != "" {
		segs = append(segs, strings.Split(root, "/")...)
	}
	for _, seg := range segs {
		p = path.Join(p, seg)
		err := r.Mkdir(p, 0o755)
		if err == nil {
			if err := r.Chown(p, s.cfg.WebUID, s.cfg.WebGID); err != nil {
				return errf(rpc.CodeIO, err.Error())
			}
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return errf(rpc.CodePathEscape, err.Error())
		}
		fi, err := r.Stat(p)
		if err != nil {
			return errf(rpc.CodePathEscape, err.Error())
		}
		if !fi.IsDir() {
			return errf(rpc.CodeInvalidArgs, "doc root path exists and is not a directory")
		}
	}
	return nil
}

// ensureSessionDir creates <SessionDir>/<domain> (0700, the pool's user) via
// os.Root. An existing entry must be a real directory, not a symlink. It is
// kept when the pool is deleted (a version switch deletes the old pool after
// the new one is live, and sessions must survive that).
func (s *Server) ensureSessionDir(domain string, uid, gid int) error {
	r, err := os.OpenRoot(s.cfg.SessionDir)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	err = r.Mkdir(domain, 0o700)
	if errors.Is(err, fs.ErrExist) {
		fi, err := r.Lstat(domain)
		if err != nil || !fi.IsDir() {
			return errf(rpc.CodePathEscape, "session dir exists and is not a directory")
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) == uid {
			return nil
		}
	} else if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if err := chownSessions(r, domain, uid, gid); err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	return nil
}

// fixNginxLabels repairs the SELinux label of /run/nginx.pid, which `nginx -t`
// run as root can leave wrong (the confined service then cannot open it). Only
// on the rhel family; best effort.
func (s *Server) fixNginxLabels(ctx context.Context) {
	if !s.cfg.SELinux {
		return
	}
	if _, err := os.Stat("/run/nginx.pid"); err != nil {
		return
	}
	if _, err := s.cfg.Runner.Run(ctx, s.cmd("restorecon", "-F", "/run/nginx.pid")); err != nil {
		log.Printf("helper: restorecon /run/nginx.pid: %v", err)
	}
}
