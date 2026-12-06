package helper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"meow/internal/core/sys"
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
			return out, errf(CodeTimeout, name+": "+ctx.Err().Error())
		}
		return out, errf(failCode, strings.TrimSpace(name+": "+err.Error()+"\n"+string(out)))
	}
	return res.Stdout, nil
}

func (s *Server) svcControl(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[SvcControlArgs](raw)
	if err != nil {
		return nil, err
	}
	if !s.units[a.Unit] {
		return nil, errf(CodeInvalidArgs, "unit not allowed")
	}
	if !svcOps[a.Op] {
		return nil, errf(CodeInvalidArgs, "op must be start|stop|restart|reload|status")
	}
	if a.Op == "status" {
		out, err := s.run(ctx, CodeExecFailed, "systemctl", "show", "--property=ActiveState", "--value", "--", a.Unit)
		if err != nil {
			return nil, err
		}
		return SvcControlResult{State: strings.TrimSpace(string(out))}, nil
	}
	if _, err := s.run(ctx, CodeExecFailed, "systemctl", a.Op, "--", a.Unit); err != nil {
		return nil, err
	}
	return SvcControlResult{}, nil
}

func (s *Server) nginxTestReload(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	out, err := s.run(ctx, CodeNginxTestFailed, "nginx", "-t")
	if err != nil {
		return nil, err
	}
	if _, err := s.run(ctx, CodeExecFailed, "systemctl", "reload", "--", "nginx"); err != nil {
		return nil, err
	}
	return NginxTestReloadResult{Output: string(out)}, nil
}

var writeModes = map[uint32]bool{0: true, 0o600: true, 0o640: true, 0o644: true}

// jail maps an absolute path to (root, dir relative to root, base name).
// Only lexical checks; symlinks are enforced by os.Root at write time.
// Helper-managed config dirs (nginx, PHP) are never roots: only the typed
// actions write there.
func (s *Server) jail(p string) (root, dir, base string, err error) {
	if p == "" || len(p) > 4096 || strings.ContainsRune(p, 0) || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", "", "", errf(CodeInvalidArgs, "path must be absolute and clean")
	}
	for _, r := range s.cfg.Roots {
		if rel, ok := strings.CutPrefix(p, r+"/"); ok {
			return r, filepath.Dir(rel), filepath.Base(rel), nil
		}
	}
	return "", "", "", errf(CodePathEscape, "path outside allowed roots")
}

func (s *Server) writeAtomic(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[WriteAtomicArgs](raw)
	if err != nil {
		return nil, err
	}
	if len(a.Content) > MaxContentBytes {
		return nil, errf(CodeInvalidArgs, "content too large")
	}
	if !writeModes[a.Mode] {
		return nil, errf(CodeInvalidArgs, "mode must be 0600, 0640 or 0644")
	}
	rootPath, dirRel, base, err := s.jail(a.Path)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	defer root.Close()
	// Pin the parent directory: os.Root refuses any resolution (symlinks,
	// "..") that leaves root, and later operations are relative to this fd.
	dir, err := root.OpenRoot(dirRel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errf(CodeInvalidArgs, "parent directory does not exist")
	}
	if err != nil {
		return nil, errf(CodePathEscape, err.Error())
	}
	defer dir.Close()

	var owner fs.FileInfo
	perm := fs.FileMode(0o644)
	fi, err := dir.Lstat(base)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return nil, errf(CodePathEscape, "target exists and is not a regular file")
		}
		owner, perm = fi, fi.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		if owner, err = dir.Stat("."); err != nil {
			return nil, errf(CodeIO, err.Error())
		}
	default:
		return nil, errf(CodeIO, err.Error())
	}
	if a.Mode != 0 {
		perm = fs.FileMode(a.Mode)
	}
	st := owner.Sys().(*syscall.Stat_t)

	if err := replace(dir, base, a.Content, int(st.Uid), int(st.Gid), perm); err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	return struct{}{}, nil
}

// replace atomically replaces base in dir via a temp file and rename.
func replace(dir *os.Root, base, content string, uid, gid int, perm fs.FileMode) error {
	rnd := make([]byte, 8)
	rand.Read(rnd)
	tmp := "." + base + ".tmp-" + hex.EncodeToString(rnd)
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = writeFile(f, content, uid, gid, perm)
	if err == nil {
		err = dir.Rename(tmp, base)
	}
	if err != nil {
		dir.Remove(tmp)
	}
	return err
}

func writeFile(f *os.File, content string, uid, gid int, perm fs.FileMode) error {
	defer f.Close()
	if _, err := f.WriteString(content); err != nil {
		return err
	}
	if err := f.Chown(uid, gid); err != nil {
		return err
	}
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}
