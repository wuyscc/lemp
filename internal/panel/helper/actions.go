package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

var svcOps = map[string]bool{"start": true, "stop": true, "restart": true, "reload": true, "status": true}

func (s *Server) cmd(name string, args ...string) sys.Cmd {
	return sys.Cmd{Name: name, Args: args, Env: helperEnv}
}

// run executes argv and maps failures to structured errors.
func (s *Server) run(ctx context.Context, failCode string, name string, args ...string) ([]byte, error) {
	res, err := s.cfg.Runner.Run(ctx, s.cmd(name, args...))
	if err != nil {
		out := combinedOutput(res)
		if ctx.Err() != nil {
			return out, errf(rpc.CodeTimeout, name+": "+ctx.Err().Error())
		}
		return out, errf(failCode, strings.TrimSpace(name+": "+err.Error()+"\n"+string(out)))
	}
	return res.Stdout, nil
}

func (s *Server) svcControl(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SvcControlArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.servicePHP(a.Unit)
	if err != nil {
		return nil, err
	}
	if !svcOps[a.Op] {
		return nil, errf(rpc.CodeInvalidArgs, "op must be start|stop|restart|reload|status")
	}
	if (a.Op == "reload" || a.Op == "restart") && configUnit(a.Unit, p) {
		// Never load a change another process is still writing.
		lockCtx, unlock, he := s.lock(ctx, configLock, "")
		if he != nil {
			return nil, he
		}
		defer unlock()
		ctx = lockCtx
	}
	if a.Op == "status" {
		out, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", "show", "--property=ActiveState", "--value", "--", a.Unit)
		if err != nil {
			return nil, err
		}
		return rpc.SvcControlResult{State: strings.TrimSpace(string(out))}, nil
	}
	if _, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", a.Op, "--", a.Unit); err != nil {
		return nil, err
	}
	return rpc.SvcControlResult{}, nil
}

// configUnit reports whether unit reads the nginx/PHP configuration that
// transactions change: nginx or a PHP-FPM service (p is its inventory entry).
func configUnit(unit string, p *state.PHP) bool {
	return unit == "nginx" || p != nil || (strings.Contains(unit, "php") && strings.Contains(unit, "fpm"))
}

func (s *Server) svcTest(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.SvcTestArgs](raw)
	if err != nil {
		return nil, err
	}
	p, err := s.servicePHP(a.Unit)
	if err != nil {
		return nil, err
	}
	var bin string
	switch {
	case a.Unit == "nginx":
		bin = "nginx"
	case p != nil:
		bin = p.FPMBin
	}
	if bin == "" {
		return nil, errf(rpc.CodeInvalidArgs, "config test is only supported for nginx and php-fpm")
	}
	lockCtx, unlock, he := s.lock(ctx, configLock, "")
	if he != nil {
		return nil, he
	}
	defer unlock()
	ctx = lockCtx
	res, err := s.cfg.Runner.Run(ctx, s.cmd(bin, "-t"))
	if err != nil && ctx.Err() != nil {
		return nil, errf(rpc.CodeTimeout, bin+": "+ctx.Err().Error())
	}
	return rpc.SvcTestResult{
		OK:     err == nil,
		Output: strings.TrimSpace(string(combinedOutput(res))),
	}, nil
}

func (s *Server) nginxTestReload(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	lockCtx, unlock, he := s.lock(ctx, configLock, "")
	if he != nil {
		return nil, he
	}
	defer unlock()
	ctx = lockCtx
	out, err := s.run(ctx, rpc.CodeNginxTestFailed, "nginx", "-t")
	if err != nil {
		return nil, err
	}
	if _, err := s.run(ctx, rpc.CodeExecFailed, "systemctl", "reload", "--", "nginx"); err != nil {
		return nil, err
	}
	return rpc.NginxTestReloadResult{Output: string(out)}, nil
}

var writeModes = map[uint32]bool{0: true, 0o600: true, 0o640: true, 0o644: true}

// jail maps an absolute path to (root, dir relative to root, base name).
// Only lexical checks; symlinks are enforced by os.Root at write time.
// Helper-managed config dirs (nginx, PHP) are never roots: only the typed
// actions write there.
func (s *Server) jail(p string) (root, dir, base string, err error) {
	if p == "" || len(p) > 4096 || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", "", "", errf(rpc.CodeInvalidArgs, "path must be absolute and clean")
	}
	for _, r := range s.cfg.Roots {
		if rel, ok := strings.CutPrefix(p, r+"/"); ok {
			return r, filepath.Dir(rel), filepath.Base(rel), nil
		}
	}
	return "", "", "", errf(rpc.CodePathEscape, "path outside allowed roots")
}

func (s *Server) writeAtomic(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.WriteAtomicArgs](raw)
	if err != nil {
		return nil, err
	}
	if len(a.Content) > rpc.MaxContentBytes {
		return nil, errf(rpc.CodeInvalidArgs, "content too large")
	}
	if !writeModes[a.Mode] {
		return nil, errf(rpc.CodeInvalidArgs, "mode must be 0600, 0640 or 0644")
	}
	rootPath, dirRel, base, err := s.jail(a.Path)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	defer root.Close()
	// Pin the parent directory: os.Root refuses any resolution (symlinks,
	// "..") that leaves root, and later operations are relative to this fd.
	dir, err := root.OpenRoot(dirRel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errf(rpc.CodeInvalidArgs, "parent directory does not exist")
	}
	if err != nil {
		return nil, errf(rpc.CodePathEscape, err.Error())
	}
	defer dir.Close()

	var owner fs.FileInfo
	perm := fs.FileMode(0o644)
	fi, err := dir.Lstat(base)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return nil, errf(rpc.CodePathEscape, "target exists and is not a regular file")
		}
		owner, perm = fi, fi.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		if owner, err = dir.Stat("."); err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
	default:
		return nil, errf(rpc.CodeIO, err.Error())
	}
	if a.Mode != 0 {
		perm = fs.FileMode(a.Mode)
	}
	st := owner.Sys().(*syscall.Stat_t)

	if err := sys.WriteFileRoot(dir, base, []byte(a.Content), perm, int(st.Uid), int(st.Gid)); err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	return struct{}{}, nil
}
