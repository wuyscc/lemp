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
	"time"

	"golang.org/x/sys/unix"

	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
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
// (zero if none): its installer type is kept, and its www alias unless a.WWW
// says otherwise. certDir is the directory of the certificate to serve over
// HTTPS ("" = HTTP only).
func (s *Server) renderVhost(a rpc.VhostArgs, prev site.Vhost, certDir string, php *state.PHP, e isolation.Entry, paths isolation.Paths) (string, error) {
	docRoot := paths.Code
	if a.Root != "" {
		docRoot = path.Join(paths.Code, a.Root)
	}
	names := a.Domain
	if wantsWWW(a, prev) {
		names += " www." + a.Domain
	}
	redirects := make([]site.PanelVhostRedirect, len(a.Redirects))
	for i, r := range a.Redirects {
		redirects[i] = site.PanelVhostRedirect{From: r.From, To: r.To, Code: r.Code}
	}
	snippets, httpSnippets := s.snippetIncludes(a.Domain, a.Snippets)
	typ := site.TypeFor(a.PHP, prev)
	if a.PHP != "" && (a.AppType == "wordpress" || a.AppType == "laravel") {
		typ = a.AppType
	}
	data := site.PanelVhostData{
		HTTPPort:     a.HTTPPort,
		HTTPSPort:    a.HTTPSPort,
		AppType:      typ,
		Header:       site.Header(typ, a.PHP, paths.Code),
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

// wantsWWW reports whether the vhost rendered from a serves www.<domain>:
// as a.WWW says, else as prev does.
func wantsWWW(a rpc.VhostArgs, prev site.Vhost) bool {
	if a.WWW != nil {
		return *a.WWW
	}
	return prev.HasName("www." + a.Domain)
}

func (s *Server) renderPool(a rpc.PoolArgs, p *state.PHP, e isolation.Entry, paths isolation.Paths) (string, error) {
	tuning := site.PoolTuning{PM: a.PM, MaxChildren: a.MaxChildren, Ini: iniPairs(a.Ini)}
	body, _, err := site.RenderIsolatedPool(e, paths, sockPath(p, e.ID), &tuning)
	if err != nil {
		return "", errf(rpc.CodeIO, err.Error())
	}
	return body, nil
}

func (s *Server) writeVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.VhostArgs](raw)
	if err != nil {
		return nil, err
	}
	change, err := s.writeVhostSteps(ctx, a)
	if err != nil {
		return nil, err
	}
	adapter := helperTxn{s: s, afterNginxReload: s.verifySitePorts(a)}
	return struct{}{}, adapter.transactServing(ctx, site.ServingChange{Nginx: change.steps})
}

func (s *Server) writeVhostSteps(ctx context.Context, a rpc.VhostArgs) (vhostChange, error) {
	if err := checkVhost(a); err != nil {
		return vhostChange{}, err
	}
	var php *state.PHP
	var err error
	if a.PHP != "" {
		php, err = s.phpInfo(a.PHP)
		if err != nil {
			return vhostChange{}, err
		}
		if php == nil {
			return vhostChange{}, errf(rpc.CodeInvalidArgs, "php version not installed")
		}
	}
	prev, exists, err := s.existing(a.Domain)
	if err != nil {
		return vhostChange{}, err
	}
	if err := mayReplace(prev, exists, a.Adopt, a.ResetEdited); err != nil {
		return vhostChange{}, err
	}
	if err := s.checkSiteListeners(ctx, a); err != nil {
		return vhostChange{}, err
	}
	e, paths, err := s.registeredSite(a.Domain)
	if err != nil {
		return vhostChange{}, err
	}
	alias := "www." + a.Domain
	detect := a.WWW == nil && !exists
	if detect {
		// A new vhost names www only when it resolves, or, for a re-enabled
		// site, when the lookup could not tell.
		status := s.resolver().Lookup(ctx, alias).Status
		found := status == resolver.Found || status == resolver.Unknown && a.WWWKeepUnknown
		a.WWW = &found
	}
	certDir := ""
	if a.SSL {
		if s.cfg.CertDir == "" {
			return vhostChange{}, errf(rpc.CodeInvalidArgs, "certificates not configured")
		}
		info, dir, ok, err := s.lookupCert(a.Domain)
		if err != nil {
			return vhostChange{}, err
		}
		if !ok {
			return vhostChange{}, errf(rpc.CodeNoCert, "ssl needs an installed certificate")
		}
		if wantsWWW(a, prev) && !prev.HasName(alias) && !certificateCovers(info, alias) {
			if !detect {
				return vhostChange{}, errf(rpc.CodeCertUnusable, "The certificate does not cover "+alias+", so serving it needs a new certificate. Turn HTTPS off, turn www on, then set up HTTPS again.")
			}
			// Detection never names a host the certificate cannot serve.
			a.WWW = new(false)
		}
		next := site.Vhost{Names: []string{a.Domain}}
		if wantsWWW(a, prev) {
			next.Names = append(next.Names, alias)
		}
		if a.CheckCertificate {
			if problem := siteCertificate(a.Domain, next, info).CheckActivation(time.Now()); problem != nil {
				return vhostChange{}, problem
			}
		}
		certDir = dir
	}
	conf, err := s.renderVhost(a, prev, certDir, php, e, paths)
	if err != nil {
		return vhostChange{}, err
	}
	auth := s.remove(s.cfg.HtpasswdDir, a.Domain)
	if a.BasicAuth != nil {
		line := a.BasicAuth.User + ":" + a.BasicAuth.Hash + "\n"
		// nginx workers (web user) read the file at request time.
		auth = s.put(s.cfg.HtpasswdDir, a.Domain, line, 0o640, s.cfg.WebGID)
	}
	vhost := s.put(s.cfg.NginxDir, a.Domain+".conf", conf, 0o644, -1)
	steps := []txn.Step{s.prepareDocRoot(paths.Code, a.Root, e.UID), auth, vhost}
	if app := s.siteURLStep(ctx, a, prev, e, paths); app != nil {
		steps = append(steps, app)
	}
	return vhostChange{steps: steps, previousPHP: prev.PHP}, nil
}

func (s *Server) deleteVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DeleteVhostArgs](raw)
	if err != nil {
		return nil, err
	}
	change, err := s.deleteVhostSteps(a)
	if err != nil {
		return nil, err
	}
	return struct{}{}, (helperTxn{s: s}).transactServing(ctx, site.ServingChange{Nginx: change.steps})
}

func (s *Server) deleteVhostSteps(a rpc.DeleteVhostArgs) (vhostChange, error) {
	if !rpc.ValidDomain(a.Domain) {
		return vhostChange{}, errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	prev, exists, err := s.existing(a.Domain)
	if err != nil {
		return vhostChange{}, err
	}
	if err := mayDelete(prev, exists, a.Adopt); err != nil {
		return vhostChange{}, err
	}
	return vhostChange{steps: []txn.Step{
		s.remove(s.cfg.NginxDir, a.Domain+".conf"),
		s.remove(s.cfg.HtpasswdDir, a.Domain),
	}, previousPHP: prev.PHP}, nil
}

func (s *Server) writePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PoolArgs](raw)
	if err != nil {
		return nil, err
	}
	p, step, err := s.writePoolStep(ctx, a)
	if err != nil {
		return nil, err
	}
	change := site.ServingChange{Pool: site.ServingPoolChange{Version: p.Ver, Edit: step}}
	return struct{}{}, (helperTxn{s: s, php: p}).transactServing(ctx, change)
}

func (s *Server) writePoolStep(ctx context.Context, a rpc.PoolArgs) (*state.PHP, txn.Step, error) {
	if err := checkPool(a); err != nil {
		return nil, nil, err
	}
	p, err := s.phpInfo(a.PHP)
	if err != nil {
		return nil, nil, err
	}
	if p == nil {
		return nil, nil, errf(rpc.CodeInvalidArgs, "php version not installed")
	}
	e, paths, err := s.registeredSite(a.Domain)
	if err != nil {
		return nil, nil, err
	}
	if err := s.isolationHost().EnsureOPcache(ctx, p.Ver); err != nil {
		if he, ok := busyError(err); ok {
			return nil, nil, he
		}
		return nil, nil, errf(rpc.CodeExecFailed, err.Error())
	}
	conf, err := s.renderPool(a, p, e, paths)
	if err != nil {
		return nil, nil, err
	}
	return p, s.put(p.PoolDir, poolFile(a.Domain), conf, 0o644, -1), nil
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
	change := site.ServingChange{RetiredPool: site.ServingPoolChange{Version: p.Ver, Edit: s.remove(p.PoolDir, poolFile(a.Domain))}}
	return struct{}{}, (helperTxn{s: s, php: p}).transactServing(ctx, change)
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

// prepareDocRoot creates the requested directories within public_html. On
// rollback it removes only the directories from this step that are still empty.
func (s *Server) prepareDocRoot(codeDir, root string, uid int) txn.Step {
	return func() (func() error, bool, error) {
		if root == "" {
			return nil, false, nil
		}
		r, err := os.OpenRoot(codeDir)
		if err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		defer r.Close()
		code, err := r.Stat(".")
		if err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		var created []docRootDir
		undo := func() error { return undoDocRoot(codeDir, code, created) }
		p := ""
		for _, seg := range strings.Split(root, "/") {
			p = path.Join(p, seg)
			err := r.Mkdir(p, 0o750)
			if err == nil {
				info, err := r.Lstat(p)
				if err != nil {
					return undo, false, errf(rpc.CodeIO, err.Error())
				}
				if !info.IsDir() {
					return undo, false, errf(rpc.CodePathEscape, "doc root directory changed during creation")
				}
				created = append(created, docRootDir{path: p, info: info})
				if err := setupDocRootDir(r, p, info, uid, s.cfg.WebGID); err != nil {
					return undo, false, err
				}
				continue
			}
			if !errors.Is(err, fs.ErrExist) {
				return undo, false, errf(rpc.CodePathEscape, err.Error())
			}
			fi, err := r.Stat(p)
			if err != nil {
				return undo, false, errf(rpc.CodePathEscape, err.Error())
			}
			if !fi.IsDir() {
				return undo, false, errf(rpc.CodeInvalidArgs, "doc root path exists and is not a directory")
			}
		}
		if len(created) == 0 {
			return nil, false, nil
		}
		return undo, true, nil
	}
}

type docRootDir struct {
	path string
	info fs.FileInfo
}

func setupDocRootDir(root *os.Root, name string, created fs.FileInfo, uid, gid int) error {
	dir, err := root.OpenFile(name, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if !os.SameFile(info, created) {
		return errf(rpc.CodePathEscape, "doc root directory changed during creation")
	}
	if err := dir.Chown(uid, gid); err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if err := dir.Chmod(os.ModeSetgid | 0o750); err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	return nil
}

func undoDocRoot(codeDir string, code fs.FileInfo, created []docRootDir) error {
	if len(created) == 0 {
		return nil
	}
	root, err := os.OpenRoot(codeDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(info, code) {
		return err
	}
	var errs []error
	for i := len(created) - 1; i >= 0; i-- {
		dir := created[i]
		info, err := root.Lstat(dir.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !os.SameFile(info, dir.info) {
			continue
		}
		parent, err := root.OpenFile(path.Dir(dir.path), os.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// Directory-only removal preserves even entries inserted after the
		// identity check, including files and populated directories.
		err = unix.Unlinkat(int(parent.Fd()), path.Base(dir.path), unix.AT_REMOVEDIR)
		parent.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTEMPTY) &&
			!errors.Is(err, unix.EEXIST) && !errors.Is(err, unix.ENOTDIR) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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

func (s *Server) resolver() resolver.Resolver {
	return resolver.Resolver{LookupHost: s.cfg.LookupHost}
}
