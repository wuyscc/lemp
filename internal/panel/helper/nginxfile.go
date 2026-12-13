package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/site"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

const (
	snippetsDir = "snippets"
	// tuneName and defaultVhostName are meow-managed files; excluded from nginx.file.*.
	tuneName         = "00-lemp.conf"
	defaultVhostName = "00-default.conf"
	// headBytes is how much of a file nginx.file.list reads to classify it.
	headBytes = 4096
)

func (s *Server) nginxName(name string) error {
	if !rpc.ValidNginxName(name) {
		return errf(rpc.CodeInvalidArgs, "name must be NAME.conf or snippets/NAME.conf (not "+tuneName+" or "+defaultVhostName+")")
	}
	return nil
}

// stateOf classifies a file by its header.
func stateOf(conf string) string {
	if snippets.Owned(conf) {
		return "snippet"
	}
	switch v := site.Parse(conf); {
	case v.UserEdited:
		return "user-edited"
	case v.Managed:
		return "managed"
	case v.Meow:
		return "installer"
	}
	return ""
}

// fileState is stateOf for conf.d-relative name, with "snippet-orphan" for a
// snippet file the panel wrote for a domain that no longer has a site (the
// next site removal sweeps it, see site.Manager.sweepSnippets).
func (s *Server) fileState(name, conf string, live *site.LiveSites) string {
	st := stateOf(conf)
	dir, base := path.Split(name)
	if st != "snippet" || dir != snippetsDir+"/" {
		return st
	}
	if d, ok := snippets.FileOwner(base, conf); ok {
		if has, err := live.Has(d); err == nil && !has {
			return "snippet-orphan"
		}
	}
	return st
}

func (s *Server) liveSites() *site.LiveSites {
	return &site.LiveSites{Registry: isolation.RegistryAt(s.cfg.Root), VhostDir: s.cfg.NginxDir}
}

// isPanelVhost: the panel's own vhost is never editable here.
func isPanelVhost(conf string) bool { return site.Parse(conf).Type == "panel" }

// readNginxFile returns the content of an allowlisted file ("" if absent).
func (s *Server) readNginxFile(name string) (string, error) {
	conf, err := s.vhosts().ReadRel(name)
	switch {
	case errors.Is(err, site.ErrNotRegular):
		return "", errf(rpc.CodePathEscape, "not a regular file")
	case err != nil:
		return "", errf(rpc.CodeIO, err.Error())
	}
	if len(conf) > rpc.MaxContentBytes {
		return "", errf(rpc.CodeTooLarge, "file is over 1 MiB")
	}
	if isPanelVhost(conf) {
		return "", errf(rpc.CodeConflict, "the panel's own vhost is not editable here")
	}
	return conf, nil
}

func (s *Server) nginxFileList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return nil, errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	out := rpc.NginxFileListResult{Files: []rpc.NginxFile{}}
	live := s.liveSites()
	for _, dir := range []string{".", snippetsDir} {
		ents, err := fs.ReadDir(r.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) || (dir == snippetsDir && err != nil) {
			continue // no snippets dir, or one that is a symlink out of conf.d
		}
		if err != nil {
			return nil, errf(rpc.CodeIO, err.Error())
		}
		for _, e := range ents {
			name := path.Join(dir, e.Name())
			if dir == "." {
				name = e.Name()
			}
			if !e.Type().IsRegular() || !rpc.ValidNginxName(name) {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			head, err := readHead(r, name)
			if err != nil || isPanelVhost(head) {
				continue
			}
			out.Files = append(out.Files, rpc.NginxFile{Name: name, Size: fi.Size(), State: s.fileState(name, head, live)})
		}
	}
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Name < out.Files[j].Name })
	return out, nil
}

func readHead(r *os.Root, name string) (string, error) {
	f, err := r.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, headBytes))
	return string(b), err
}

func (s *Server) nginxFileRead(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxFileArgs](raw)
	if err != nil {
		return nil, err
	}
	if err := s.nginxName(a.Name); err != nil {
		return nil, err
	}
	conf, err := s.readNginxFile(a.Name)
	if err != nil {
		return nil, err
	}
	if conf == "" {
		if err := s.mustExist(a.Name); err != nil {
			return nil, err
		}
	}
	if !utf8.ValidString(conf) {
		return nil, errf(rpc.CodeBinary, "file is not valid UTF-8 text")
	}
	return rpc.NginxFileReadResult{Name: a.Name, Content: conf, State: s.fileState(a.Name, conf, s.liveSites())}, nil
}

// mustExist is CodeNotFound unless name is there (ReadRel reads "" for both an
// absent and an empty file).
func (s *Server) mustExist(name string) error {
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	defer r.Close()
	if _, err := r.Lstat(name); err != nil {
		return errf(rpc.CodeNotFound, "no such file")
	}
	return nil
}

func (s *Server) nginxFileTest(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxFileSaveArgs](raw)
	if err != nil {
		return nil, err
	}
	_, out, err := s.prepareNginx(ctx, a)
	if err != nil {
		return nil, err
	}
	return rpc.NginxFileTestResult{Output: out}, nil
}

func (s *Server) nginxFileSave(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[rpc.NginxFileSaveArgs](raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.saveNginx(ctx, a)
}

// saveNginx is the one write path of the editor: validate, stage-test, then
// the usual transaction (atomic replace, nginx -t, reload, restore on failure).
func (s *Server) saveNginx(ctx context.Context, a rpc.NginxFileSaveArgs) error {
	conf, _, err := s.prepareNginx(ctx, a)
	if err != nil {
		return err
	}
	dir, base := s.cfg.NginxDir, a.Name
	if sub, b, ok := strings.Cut(a.Name, "/"); ok {
		dir, base = filepath.Join(s.cfg.NginxDir, sub), b
		if err := s.ensureSnippetsDir(dir); err != nil {
			return err
		}
	}
	return s.transact(ctx, []txn.Step{s.put(dir, base, conf, 0o644, -1)}, "nginx")
}

// prepareNginx validates a request, applies the ownership policy and stages the
// result. It returns the content to write and nginx's output.
func (s *Server) prepareNginx(ctx context.Context, a rpc.NginxFileSaveArgs) (string, string, error) {
	if err := s.nginxName(a.Name); err != nil {
		return "", "", err
	}
	if len(a.Content) > rpc.MaxContentBytes {
		return "", "", errf(rpc.CodeTooLarge, "content is over 1 MiB")
	}
	if !utf8.ValidString(a.Content) || strings.ContainsRune(a.Content, 0) {
		return "", "", errf(rpc.CodeInvalidArgs, "content must be UTF-8 text")
	}
	prev, err := s.readNginxFile(a.Name)
	if err != nil {
		return "", "", err
	}
	conf := a.Content
	if isPanelVhost(conf) {
		return "", "", errf(rpc.CodeConflict, "the panel's own vhost is not editable here")
	}
	// A file the panel renders becomes the user's once they edit it: mark it so
	// a later site save does not overwrite the edits.
	if pv := site.Parse(prev); pv.Managed {
		if !site.Parse(conf).Meow {
			return "", "", errf(rpc.CodeInvalidArgs, "keep the '# meow-lemp:' header on the first line: the panel still manages this site")
		}
		conf = site.MarkUserEdited(conf)
	}
	out, err := s.stage(ctx, map[string]string{a.Name: conf})
	if err != nil {
		return "", "", err
	}
	return conf, out, nil
}

// stage runs nginx -t on a copy of the tree with files (names relative to
// conf.d) placed in it, mapping failures to helper errors.
func (s *Server) stage(ctx context.Context, files map[string]string) (string, error) {
	layout := nginx.Layout{Dir: filepath.Dir(s.cfg.NginxDir)}
	rel := make(map[string]string, len(files))
	for n, c := range files {
		rel[filepath.Join(filepath.Base(s.cfg.NginxDir), n)] = c
	}
	out, err := nginx.StageFiles(ctx, s.cfg.Runner, layout, rel)
	if err != nil {
		var te *nginx.TestError
		switch {
		case ctx.Err() != nil:
			return "", errf(rpc.CodeTimeout, ctx.Err().Error())
		case errors.As(err, &te):
			return "", errf(rpc.CodeNginxTestFailed, te.Output)
		}
		return "", errf(rpc.CodeIO, err.Error())
	}
	return out, nil
}

// ensureSnippetsDir creates conf.d/snippets (as a real directory) when missing.
func (s *Server) ensureSnippetsDir(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case err == nil && fi.IsDir():
		return nil
	case err == nil:
		return errf(rpc.CodePathEscape, "snippets is not a directory")
	case !errors.Is(err, fs.ErrNotExist):
		return errf(rpc.CodeIO, err.Error())
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return errf(rpc.CodeIO, err.Error())
	}
	return nil
}
