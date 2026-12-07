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

	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

// LogDir is where vhost access/error logs go; never taken from input.
const LogDir = "/var/log/nginx"

// IniFile is the panel's per-version drop-in; "zz-" sorts it after the
// installer's 99-lemp.ini.
const IniFile = "zz-lemp-panel.ini"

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

func (s *Server) sock(ver, domain string) string { return sockPath(s.php[ver], domain) }

// sessionDir is the per-site PHP session dir: helper-fixed, outside the doc root.
func (s *Server) sessionDir(domain string) string { return s.cfg.SessionDir + "/" + domain }

func poolFile(domain string) string { return site.PanelPoolSpec.ConfFile(domain) }

// renderVhost renders conf.d/<domain>.conf. prev is the vhost being replaced
// (zero if none): its installer type and www alias are kept. certDir is the
// directory of the certificate to serve over HTTPS ("" = HTTP only).
func (s *Server) renderVhost(a rpc.VhostArgs, prev site.Vhost, certDir string) (string, error) {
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
	}
	if a.PHP != "" {
		data.Sock = s.sock(a.PHP, a.Domain)
	}
	out, err := site.RenderPanelVhost(data)
	if err != nil {
		return "", errf(rpc.CodeInternal, err.Error())
	}
	return out, nil
}

func (s *Server) renderPool(a rpc.PoolArgs) (string, error) {
	return site.RenderPool(site.PoolConfig{
		Header:      site.PanelPoolSpec.Header,
		Domain:      a.Domain,
		User:        s.cfg.WebUser,
		Sock:        s.sock(a.PHP, a.Domain),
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
	if err := s.checkVhost(a); err != nil {
		return nil, err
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
			return nil, errf(rpc.CodeInvalidArgs, "ssl needs an installed certificate")
		}
		certDir = dir
	}
	conf, err := s.renderVhost(a, prev, certDir)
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
	return struct{}{}, s.transact(ctx, []txn.Step{auth, vhost}, "nginx")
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
	return struct{}{}, s.transact(ctx, steps, "nginx")
}

func (s *Server) writePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.PoolArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.checkPool(a); err != nil {
		return nil, err
	}
	conf, err := s.renderPool(a)
	if err != nil {
		return nil, err
	}
	if err := s.ensureSessionDir(a.Domain); err != nil {
		return nil, err
	}
	p := s.php[a.PHP]
	return struct{}{}, s.transact(ctx, []txn.Step{s.put(p.PoolDir, poolFile(a.Domain), conf, 0o644, -1)}, "php-fpm:"+p.Ver)
}

func (s *Server) deletePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.DeletePoolArgs](raw)
	if err != nil {
		return nil, err
	}
	if !rpc.ValidDomain(a.Domain) || s.php[a.PHP] == nil {
		return nil, errf(rpc.CodeInvalidArgs, "invalid domain or php version")
	}
	p := s.php[a.PHP]
	return struct{}{}, s.transact(ctx, []txn.Step{s.remove(p.PoolDir, poolFile(a.Domain))}, "php-fpm:"+p.Ver)
}

func (s *Server) writeIni(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.IniArgs](raw)
	if err != nil {
		return nil, err
	}
	p := s.php[a.PHP]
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
	return struct{}{}, s.transact(ctx, []txn.Step{st}, "php-fpm:"+p.Ver)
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

// ensureSessionDir creates <SessionDir>/<domain> (0700, web user) via
// os.Root. An existing entry must be a real directory, not a symlink. It is
// kept when the pool is deleted (a version switch deletes the old pool after
// the new one is live, and sessions must survive that).
func (s *Server) ensureSessionDir(domain string) error {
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
		return nil
	}
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	if err := r.Chown(domain, s.cfg.WebUID, s.cfg.WebGID); err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	return nil
}

// snapshot is a managed file's state before a step changed it.
type snapshot struct {
	dir, base string
	existed   bool
	data      []byte
	uid, gid  int
	perm      fs.FileMode
}

type helperRunner struct{ s *Server }

func (r helperRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if c.Env == nil {
		c.Env = helperEnv
	}
	return r.s.cfg.Runner.Run(ctx, c)
}

type helperDistro struct{ s *Server }

func (d helperDistro) NginxFixLabels(ctx context.Context) error {
	d.s.fixNginxLabels(ctx)
	return nil
}

func (d helperDistro) PHPFPMBin(ver string) string {
	if p := d.s.php[ver]; p != nil {
		return p.FPMBin
	}
	return "php-fpm" + ver
}

func (d helperDistro) PHPFPMService(ver string) string {
	if p := d.s.php[ver]; p != nil {
		return p.FPMService
	}
	return "php" + ver + "-fpm"
}

type helperServices struct{ s *Server }

func (sv helperServices) Reload(ctx context.Context, svc string) error {
	_, err := sv.s.run(ctx, rpc.CodeExecFailed, "systemctl", "reload", "--", svc)
	return err
}

func (sv helperServices) Restart(ctx context.Context, svc string) error {
	_, err := sv.s.run(ctx, rpc.CodeExecFailed, "systemctl", "restart", "--", svc)
	return err
}

// transact runs steps via core/txn and maps validation/reload failures to
// helper protocol error codes.
func (s *Server) transact(ctx context.Context, steps []txn.Step, targets ...string) error {
	tx := txn.New(helperRunner{s}, nil, helperDistro{s}, helperServices{s})
	err := tx.Transact(ctx, false, steps, targets...)
	if err == nil {
		return nil
	}
	var re *txn.ReloadError
	if errors.As(err, &re) {
		if re.RollbackErr != nil {
			log.Printf("helper: rollback: %v", re.RollbackErr)
		}
		if re.ReapplyErr != nil {
			log.Printf("helper: reload %s after rollback: %v", re.Service, re.ReapplyErr)
		}
	}
	var he *rpc.Error
	if errors.As(err, &he) {
		return he
	}
	var ce *txn.CheckError
	if errors.As(err, &ce) {
		if ce.RollbackErr != nil {
			log.Printf("helper: rollback: %v", ce.RollbackErr)
		}
		if ctx.Err() != nil {
			return errf(rpc.CodeTimeout, ce.Cmd+": "+ctx.Err().Error())
		}
		code := rpc.CodeNginxTestFailed
		if strings.HasPrefix(ce.Target, "php-fpm:") {
			code = rpc.CodePHPTestFailed
		}
		return errf(code, strings.TrimSpace(ce.Cmd+": "+ce.Err.Error()+"\n"+string(ce.Output)))
	}
	return errf(rpc.CodeInternal, err.Error())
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

// take records the current state of dir/base. An existing entry must be a
// regular file.
func take(d *os.Root, dir, base string) (snapshot, error) {
	sn := snapshot{dir: dir, base: base}
	fi, err := d.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return sn, nil
	}
	if err != nil {
		return sn, errf(rpc.CodeIO, err.Error())
	}
	if !fi.Mode().IsRegular() {
		return sn, errf(rpc.CodePathEscape, "managed file is not a regular file")
	}
	if sn.data, err = d.ReadFile(base); err != nil {
		return sn, errf(rpc.CodeIO, err.Error())
	}
	st := fi.Sys().(*syscall.Stat_t)
	sn.existed, sn.uid, sn.gid, sn.perm = true, int(st.Uid), int(st.Gid), fi.Mode().Perm()
	return sn, nil
}

// put atomically writes dir/base owned by dir's owner (group gid if >= 0).
func (s *Server) put(dir, base, content string, perm fs.FileMode, gid int) txn.Step {
	return func() (func() error, bool, error) {
		d, err := os.OpenRoot(dir)
		if err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		defer d.Close()
		sn, err := take(d, dir, base)
		if err != nil {
			return nil, false, err
		}
		fi, err := d.Stat(".")
		if err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		st := fi.Sys().(*syscall.Stat_t)
		if gid < 0 {
			gid = int(st.Gid)
		}
		if err := sys.WriteFileRoot(d, base, []byte(content), perm, int(st.Uid), gid); err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		return sn.restore, true, nil
	}
}

// remove deletes dir/base if present.
func (s *Server) remove(dir, base string) txn.Step {
	return func() (func() error, bool, error) {
		d, err := os.OpenRoot(dir)
		if err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		defer d.Close()
		sn, err := take(d, dir, base)
		if err != nil || !sn.existed {
			return nil, false, err
		}
		if err := d.Remove(base); err != nil {
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		return sn.restore, true, nil
	}
}

func (sn snapshot) restore() error {
	d, err := os.OpenRoot(sn.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if !sn.existed {
		if err := d.Remove(sn.base); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return sys.WriteFileRoot(d, sn.base, sn.data, sn.perm, sn.uid, sn.gid)
}
