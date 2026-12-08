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
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"meow/internal/core/isolation"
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
func sockPath(p *state.PHP, id string) string {
	return site.IsolatedSock(p.SockDir, p.Ver, id)
}

func poolFile(domain string) string { return filepath.Base(site.IsolatedPoolFile("", domain)) }

// renderVhost renders conf.d/<domain>.conf. prev is the vhost being replaced
// (zero if none): its installer type and www alias are kept. certDir is the
// directory of the certificate to serve over HTTPS ("" = HTTP only).
func (s *Server) renderVhost(a rpc.VhostArgs, prev site.Vhost, certDir string, php *state.PHP, e isolation.Entry, paths isolation.Paths) (string, error) {
	docRoot := paths.Code
	if a.Root != "" {
		docRoot = path.Join(paths.Code, a.Root)
	}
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
		Header:       site.Header(site.TypeFor(a.PHP, prev), a.PHP, paths.Code),
		Domain:       a.Domain,
		Names:        names,
		DocRoot:      docRoot,
		AccessLog:    filepath.Join(paths.NginxLogs, "access.log"),
		ErrorLog:     filepath.Join(paths.NginxLogs, "error.log"),
		Include:      filepath.Join(paths.NginxConf, "*.conf"),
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
		data.Sock = sockPath(php, e.ID)
	}
	out, err := site.RenderPanelVhost(data)
	if err != nil {
		return "", errf(rpc.CodeInternal, err.Error())
	}
	return out, nil
}

func (s *Server) renderPool(a rpc.PoolArgs, p *state.PHP, e isolation.Entry, paths isolation.Paths) (string, error) {
	cfg := site.IsolatedPoolConfig(e, paths, sockPath(p, e.ID))
	cfg.PM = a.PM
	cfg.MaxChildren = a.MaxChildren

	b, err := os.ReadFile(paths.PHPIni)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", errf(rpc.CodeIO, err.Error())
	}
	sitePairs, _ := site.ParseSiteIni(b)
	for _, pair := range sitePairs {
		cfg.AdminIni = setPoolIni(cfg.AdminIni, pair)
	}
	for _, pair := range iniPairs(a.Ini) {
		cfg.AdminIni = setPoolIni(cfg.AdminIni, pair)
	}
	return site.RenderPool(cfg), nil
}

func setPoolIni(list []site.PoolIni, item site.PoolIni) []site.PoolIni {
	for i := range list {
		if list[i].Key == item.Key {
			list[i].Value = item.Value
			return list
		}
	}
	return append(list, item)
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
	e, paths, err := s.registeredSite(a.Domain)
	if err != nil {
		return nil, err
	}
	conf, err := s.renderVhost(a, prev, certDir, php, e, paths)
	if err != nil {
		return nil, err
	}
	if err := s.ensureDocRoot(paths.Code, a.Root, e.UID); err != nil {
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
	e, paths, err := s.registeredSite(a.Domain)
	if err != nil {
		return nil, err
	}
	if err := s.isolationHost().EnsureOPcache(ctx, p.Ver); err != nil {
		return nil, errf(rpc.CodeExecFailed, err.Error())
	}
	conf, err := s.renderPool(a, p, e, paths)
	if err != nil {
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

// ensureDocRoot creates <public_html>[/<root>] (2750, site user : meow-web)
// via os.Root, so symlinks cannot lead outside public_html.
func (s *Server) ensureDocRoot(codeDir, root string, uid int) error {
	if root == "" {
		return nil
	}
	r, err := os.OpenRoot(codeDir)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	p := ""
	for _, seg := range strings.Split(root, "/") {
		p = path.Join(p, seg)
		err := r.Mkdir(p, 0o750)
		if err == nil {
			if err := r.Chmod(p, 0o2750); err != nil {
				return errf(rpc.CodeIO, err.Error())
			}
			if err := r.Chown(p, uid, s.cfg.WebGID); err != nil {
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
