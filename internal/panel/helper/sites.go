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
	"strings"
	"text/template"

	"golang.org/x/sys/unix"

	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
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

func render(name string, data any) (string, error) {
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, name, data); err != nil {
		return "", errf(rpc.CodeInternal, err.Error())
	}
	return b.String(), nil
}

// renderVhost renders conf.d/<domain>.conf serving server_name names (the
// www alias rule's ServerName). prev is the vhost being replaced (zero if
// none): its installer type is kept. certDir is the directory of the
// certificate to serve over HTTPS ("" = HTTP only).
func (s *Server) renderVhost(a rpc.VhostArgs, names string, prev site.Vhost, certDir string, php *state.PHP, e isolation.Entry, paths isolation.Paths) (string, error) {
	serving := site.Serving{
		Entry: e, Paths: paths, Names: names, DocRoot: paths.Code, VhostDir: s.cfg.NginxDir,
		Type:     site.TypeFor(a.PHP, prev),
		PHP:      a.PHP,
		HTTPPort: a.HTTPPort, HTTPSPort: a.HTTPSPort, CertDir: certDir,
	}
	if a.Root != "" {
		serving.DocRoot = path.Join(paths.Code, a.Root)
	}
	if a.PHP != "" && (a.AppType == "wordpress" || a.AppType == "laravel") {
		serving.Type = a.AppType
	}
	if php != nil {
		serving.SockDir = php.SockDir
	}
	if a.BasicAuth != nil {
		serving.Htpasswd = s.cfg.HtpasswdDir + "/" + a.Domain
	}
	for _, r := range a.Redirects {
		serving.Redirects = append(serving.Redirects, site.VhostRedirect{From: r.From, To: r.To, Code: r.Code})
	}
	serving.Snippets, serving.HTTPSnippets = s.snippetIncludes(a.Domain, a.Snippets)
	out, err := serving.Vhost()
	if err != nil {
		return "", errf(rpc.CodeInternal, err.Error())
	}
	return out, nil
}

func (s *Server) renderPool(a rpc.PoolArgs, p *state.PHP, e isolation.Entry, paths isolation.Paths) (string, error) {
	serving := site.Serving{Entry: e, Paths: paths, PHP: p.Ver, SockDir: p.SockDir}
	tuning := site.PoolTuning{PM: a.PM, MaxChildren: a.MaxChildren, Ini: site.PoolIniPairs(a.Ini)}
	body, _, err := serving.Pool(&tuning)
	if err != nil {
		return "", errf(rpc.CodeIO, err.Error())
	}
	return body, nil
}

func (s *Server) writeIni(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.IniArgs](raw)
	if err != nil {
		return nil, err
	}
	inv, err := s.loadPHPInventory()
	if err != nil {
		return nil, err
	}
	p := inv.info(a.PHP)
	if p == nil {
		return nil, errf(rpc.CodeInvalidArgs, "php version not installed")
	}
	if k, m := rpc.CheckIni(a.Ini); k != "" {
		return nil, errf(rpc.CodeInvalidArgs, "ini "+k+" "+m)
	}
	st := s.remove(p.IniDir, IniFile)
	if len(a.Ini) > 0 {
		conf, err := render("php.ini.tmpl", site.PoolIniPairs(a.Ini))
		if err != nil {
			return nil, err
		}
		st = s.put(p.IniDir, IniFile, conf, 0o644, -1)
	}
	return struct{}{}, (helperTxn{s: s, php: inv}).transact(ctx, []txn.Step{st}, "php-fpm:"+p.Ver)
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
