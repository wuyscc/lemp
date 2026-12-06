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
)

// LogDir is where vhost access/error logs go; never taken from input.
const LogDir = "/var/log/nginx"

// IniFile is the panel's per-version drop-in; "zz-" sorts it after the
// installer's 99-lemp.ini.
const IniFile = "zz-lemp-panel.ini"

//go:embed templates/*.tmpl
var tmplFS embed.FS

var tmpl = template.Must(template.New("").Option("missingkey=error").ParseFS(tmplFS, "templates/*.tmpl"))

type kv struct {
	Key   string
	Value string
}

// iniPairs renders an allowlisted ini map in stable key order.
func iniPairs(m map[string]int) []kv {
	out := make([]kv, 0, len(m))
	for k, v := range m {
		out = append(out, kv{k, strconv.Itoa(v) + IniLimits[k].Unit})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func render(name string, data any) (string, error) {
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, data); err != nil {
		return "", errf(CodeInternal, err.Error())
	}
	return b.String(), nil
}

// sockPath names the socket per version so two pools of one domain (during a
// version switch) never share a socket.
func sockPath(p *state.PHP, domain string) string {
	return p.SockDir + "/lemp-" + domain + "-php" + strings.ReplaceAll(p.Ver, ".", "") + ".sock"
}

func (s *Server) sock(ver, domain string) string { return sockPath(s.php[ver], domain) }

// sessionDir is the per-site PHP session dir: helper-fixed, outside the doc root.
func (s *Server) sessionDir(domain string) string { return s.cfg.SessionDir + "/" + domain }

func poolFile(domain string) string { return "lemp-" + domain + ".conf" }

// renderVhost renders conf.d/<domain>.conf. prev is the vhost being replaced
// (zero if none): its installer type and www alias are kept. certDir is the
// directory of the certificate to serve over HTTPS ("" = HTTP only).
func (s *Server) renderVhost(a VhostArgs, prev site.Vhost, certDir string) (string, error) {
	base := path.Join(s.cfg.SitesRoot, a.Domain)
	names := a.Domain
	if prev.HasName("www." + a.Domain) {
		names += " www." + a.Domain
	}
	v := struct {
		VhostArgs
		Header, Base, Names, DocRoot, Sock, LogDir, CertDir, Htpasswd, Snippet string
		Snippets, HTTPSnippets                                                 []string
	}{VhostArgs: a, Header: site.Header(site.TypeFor(a.PHP, prev), a.PHP, base), Base: base, Names: names, DocRoot: path.Join(base, a.Root), LogDir: LogDir,
		CertDir: certDir, Htpasswd: s.cfg.HtpasswdDir + "/" + a.Domain, Snippet: s.vhosts().Snippet()}
	if a.PHP != "" {
		v.Sock = s.sock(a.PHP, a.Domain)
	}
	v.Snippets, v.HTTPSnippets = s.snippetIncludes(a.Domain, a.Snippets)
	return render("vhost.conf.tmpl", v)
}

func (s *Server) renderPool(a PoolArgs) (string, error) {
	return render("pool.conf.tmpl", struct {
		PoolArgs
		User, Sock, SiteDir, SessionDir string
		Start, MaxSpare                 int
		Ini                             []kv
	}{PoolArgs: a, User: s.cfg.WebUser, Sock: s.sock(a.PHP, a.Domain), SiteDir: path.Join(s.cfg.SitesRoot, a.Domain),
		SessionDir: s.sessionDir(a.Domain),
		Start:      max(1, a.MaxChildren/4), MaxSpare: max(1, a.MaxChildren/2), Ini: iniPairs(a.Ini)})
}

func (s *Server) writeVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[VhostArgs](raw)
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
			return nil, errf(CodeInvalidArgs, "certificates not configured")
		}
		_, dir, ok, err := s.lookupCert(a.Domain)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errf(CodeInvalidArgs, "ssl needs an installed certificate")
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
	auth := func() (snapshot, error) { return s.remove(s.cfg.HtpasswdDir, a.Domain) }
	if a.BasicAuth != nil {
		line := a.BasicAuth.User + ":" + a.BasicAuth.Hash + "\n"
		// nginx workers (web user) read the file at request time.
		auth = func() (snapshot, error) { return s.put(s.cfg.HtpasswdDir, a.Domain, line, 0o640, s.cfg.WebGID) }
	}
	vhost := func() (snapshot, error) { return s.put(s.cfg.NginxDir, a.Domain+".conf", conf, 0o644, -1) }
	return struct{}{}, s.transact(ctx, []step{auth, vhost}, nginxTarget())
}

func (s *Server) deleteVhost(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[DeleteVhostArgs](raw)
	if err != nil {
		return nil, err
	}
	if !ValidDomain(a.Domain) {
		return nil, errf(CodeInvalidArgs, "invalid domain")
	}
	prev, exists, err := s.existing(a.Domain)
	if err != nil {
		return nil, err
	}
	if err := mayDelete(prev, exists, a.Adopt); err != nil {
		return nil, err
	}
	steps := []step{
		func() (snapshot, error) { return s.remove(s.cfg.NginxDir, a.Domain+".conf") },
		func() (snapshot, error) { return s.remove(s.cfg.HtpasswdDir, a.Domain) },
	}
	return struct{}{}, s.transact(ctx, steps, nginxTarget())
}

func (s *Server) writePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[PoolArgs](raw)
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
	st := func() (snapshot, error) { return s.put(p.PoolDir, poolFile(a.Domain), conf, 0o644, -1) }
	return struct{}{}, s.transact(ctx, []step{st}, phpTarget(p))
}

func (s *Server) deletePool(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[DeletePoolArgs](raw)
	if err != nil {
		return nil, err
	}
	if !ValidDomain(a.Domain) || s.php[a.PHP] == nil {
		return nil, errf(CodeInvalidArgs, "invalid domain or php version")
	}
	p := s.php[a.PHP]
	st := func() (snapshot, error) { return s.remove(p.PoolDir, poolFile(a.Domain)) }
	return struct{}{}, s.transact(ctx, []step{st}, phpTarget(p))
}

func (s *Server) writeIni(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[IniArgs](raw)
	if err != nil {
		return nil, err
	}
	p := s.php[a.PHP]
	if p == nil {
		return nil, errf(CodeInvalidArgs, "php version not installed")
	}
	if k, m := CheckIni(a.Ini); k != "" {
		return nil, errf(CodeInvalidArgs, "ini "+k+" "+m)
	}
	st := func() (snapshot, error) { return s.remove(p.IniDir, IniFile) }
	if len(a.Ini) > 0 {
		conf, err := render("php.ini.tmpl", iniPairs(a.Ini))
		if err != nil {
			return nil, err
		}
		st = func() (snapshot, error) { return s.put(p.IniDir, IniFile, conf, 0o644, -1) }
	}
	return struct{}{}, s.transact(ctx, []step{st}, phpTarget(p))
}

// ensureDocRoot creates <sites_root>/<domain>[/<root>] (0755, web user) via
// os.Root, so symlinks cannot lead outside sites_root.
func (s *Server) ensureDocRoot(domain, root string) error {
	r, err := os.OpenRoot(s.cfg.SitesRoot)
	if err != nil {
		return errf(CodeIO, err.Error())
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
				return errf(CodeIO, err.Error())
			}
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return errf(CodePathEscape, err.Error())
		}
		fi, err := r.Stat(p)
		if err != nil {
			return errf(CodePathEscape, err.Error())
		}
		if !fi.IsDir() {
			return errf(CodeInvalidArgs, "doc root path exists and is not a directory")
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
		return errf(CodeIO, err.Error())
	}
	defer r.Close()
	err = r.Mkdir(domain, 0o700)
	if errors.Is(err, fs.ErrExist) {
		fi, err := r.Lstat(domain)
		if err != nil || !fi.IsDir() {
			return errf(CodePathEscape, "session dir exists and is not a directory")
		}
		return nil
	}
	if err != nil {
		return errf(CodeIO, err.Error())
	}
	if err := r.Chown(domain, s.cfg.WebUID, s.cfg.WebGID); err != nil {
		return errf(CodeIO, err.Error())
	}
	return nil
}

// step changes one managed file and returns what is needed to undo it.
type step func() (snapshot, error)

// snapshot is a managed file's state before a step changed it.
type snapshot struct {
	dir, base string
	changed   bool
	existed   bool
	data      []byte
	uid, gid  int
	perm      fs.FileMode
}

// target is the service a transaction validates and then reloads.
type target struct {
	testCode  string   // protocol code when the test rejects the change
	test      []string // validation argv
	unit      string   // systemd unit to reload
	fixLabels bool     // repair SELinux labels after the test (nginx -t as root)
}

func nginxTarget() target {
	return target{testCode: CodeNginxTestFailed, test: []string{"nginx", "-t"}, unit: "nginx", fixLabels: true}
}

func phpTarget(p *state.PHP) target {
	return target{testCode: CodePHPTestFailed, test: []string{p.FPMBin, "-t"}, unit: p.FPMService}
}

// transact runs steps; if any changed a file it runs tg's test then reloads
// its unit. Any failure restores every file touched so far. It is not
// core/txn on purpose: steps write through os.Root with fixed ownership,
// failures carry protocol codes, and there is no UI.
func (s *Server) transact(ctx context.Context, steps []step, tg target) error {
	var done []snapshot
	fail := func(err error) error {
		for i := len(done) - 1; i >= 0; i-- {
			if rerr := done[i].restore(); rerr != nil {
				log.Printf("helper: rollback %s/%s: %v", done[i].dir, done[i].base, rerr)
			}
		}
		return err
	}
	changed := false
	for _, st := range steps {
		sn, err := st()
		if err != nil {
			return fail(err)
		}
		done = append(done, sn)
		changed = changed || sn.changed
	}
	if !changed {
		return nil
	}
	_, err := s.run(ctx, tg.testCode, tg.test[0], tg.test[1:]...)
	if tg.fixLabels {
		s.fixNginxLabels(ctx)
	}
	if err != nil {
		return fail(err)
	}
	if _, err := s.run(ctx, CodeExecFailed, "systemctl", "reload", "--", tg.unit); err != nil {
		fail(err)
		// The unit may have half-applied the new config; reload the restored one.
		if _, rerr := s.run(ctx, CodeExecFailed, "systemctl", "reload", "--", tg.unit); rerr != nil {
			log.Printf("helper: reload %s after rollback: %v", tg.unit, rerr)
		}
		return err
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

// take records the current state of dir/base. An existing entry must be a
// regular file.
func take(d *os.Root, dir, base string) (snapshot, error) {
	sn := snapshot{dir: dir, base: base}
	fi, err := d.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return sn, nil
	}
	if err != nil {
		return sn, errf(CodeIO, err.Error())
	}
	if !fi.Mode().IsRegular() {
		return sn, errf(CodePathEscape, "managed file is not a regular file")
	}
	if sn.data, err = d.ReadFile(base); err != nil {
		return sn, errf(CodeIO, err.Error())
	}
	st := fi.Sys().(*syscall.Stat_t)
	sn.existed, sn.uid, sn.gid, sn.perm = true, int(st.Uid), int(st.Gid), fi.Mode().Perm()
	return sn, nil
}

// put atomically writes dir/base owned by dir's owner (group gid if >= 0).
func (s *Server) put(dir, base, content string, perm fs.FileMode, gid int) (snapshot, error) {
	d, err := os.OpenRoot(dir)
	if err != nil {
		return snapshot{}, errf(CodeIO, err.Error())
	}
	defer d.Close()
	sn, err := take(d, dir, base)
	if err != nil {
		return sn, err
	}
	fi, err := d.Stat(".")
	if err != nil {
		return sn, errf(CodeIO, err.Error())
	}
	st := fi.Sys().(*syscall.Stat_t)
	if gid < 0 {
		gid = int(st.Gid)
	}
	if err := replace(d, base, content, int(st.Uid), gid, perm); err != nil {
		return sn, errf(CodeIO, err.Error())
	}
	sn.changed = true
	return sn, nil
}

// remove deletes dir/base if present.
func (s *Server) remove(dir, base string) (snapshot, error) {
	d, err := os.OpenRoot(dir)
	if err != nil {
		return snapshot{}, errf(CodeIO, err.Error())
	}
	defer d.Close()
	sn, err := take(d, dir, base)
	if err != nil || !sn.existed {
		return sn, err
	}
	if err := d.Remove(base); err != nil {
		return sn, errf(CodeIO, err.Error())
	}
	sn.changed = true
	return sn, nil
}

func (sn snapshot) restore() error {
	if !sn.changed {
		return nil
	}
	d, err := os.OpenRoot(sn.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if !sn.existed {
		return d.Remove(sn.base)
	}
	return replace(d, sn.base, string(sn.data), sn.uid, sn.gid, sn.perm)
}
