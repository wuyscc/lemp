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
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
)

const (
	snippetsDir = "snippets"
	// tuneName is meow's global tuning file; the panel renders it elsewhere.
	tuneName = "00-lemp.conf"
	// headBytes is how much of a file nginx.file.list reads to classify it.
	headBytes = 4096
)

// nginxNameRe is the allowlist of editable files, relative to conf.d: a plain
// *.conf name, optionally inside snippets/. No other directory, no dot-files.
var nginxNameRe = regexp.MustCompile(`^(snippets/)?[A-Za-z0-9][A-Za-z0-9._-]{0,200}\.conf$`)

// validNginxName reports whether name may be read or written by nginx.file.*.
func validNginxName(name string) bool {
	return nginxNameRe.MatchString(name) && name != tuneName
}

// ValidNginxName is validNginxName for other packages (the REST layer).
func ValidNginxName(name string) bool { return validNginxName(name) }

func (s *Server) nginxName(name string) error {
	if !validNginxName(name) {
		return errf(CodeInvalidArgs, "name must be NAME.conf or snippets/NAME.conf (not "+tuneName+")")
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

// isPanelVhost: the panel's own vhost is never editable here.
func isPanelVhost(conf string) bool { return site.Parse(conf).Type == "panel" }

// readNginxFile returns the content of an allowlisted file ("" if absent).
func (s *Server) readNginxFile(name string) (string, error) {
	conf, err := s.vhosts().ReadRel(name)
	switch {
	case errors.Is(err, site.ErrNotRegular):
		return "", errf(CodePathEscape, "not a regular file")
	case err != nil:
		return "", errf(CodeIO, err.Error())
	}
	if len(conf) > MaxContentBytes {
		return "", errf(CodeTooLarge, "file is over 1 MiB")
	}
	if isPanelVhost(conf) {
		return "", errf(CodeConflict, "the panel's own vhost is not editable here")
	}
	return conf, nil
}

func (s *Server) nginxFileList(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return nil, errf(CodeIO, err.Error())
	}
	defer r.Close()
	out := NginxFileListResult{Files: []NginxFile{}}
	for _, dir := range []string{".", snippetsDir} {
		ents, err := fs.ReadDir(r.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) || (dir == snippetsDir && err != nil) {
			continue // no snippets dir, or one that is a symlink out of conf.d
		}
		if err != nil {
			return nil, errf(CodeIO, err.Error())
		}
		for _, e := range ents {
			name := path.Join(dir, e.Name())
			if dir == "." {
				name = e.Name()
			}
			if !e.Type().IsRegular() || !validNginxName(name) {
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
			out.Files = append(out.Files, NginxFile{Name: name, Size: fi.Size(), State: stateOf(head)})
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
	a, err := decodeArgs[NginxFileArgs](raw)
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
		return nil, errf(CodeBinary, "file is not valid UTF-8 text")
	}
	return NginxFileReadResult{Name: a.Name, Content: conf, State: stateOf(conf)}, nil
}

// mustExist is CodeNotFound unless name is there (ReadRel reads "" for both an
// absent and an empty file).
func (s *Server) mustExist(name string) error {
	r, err := os.OpenRoot(s.cfg.NginxDir)
	if err != nil {
		return errf(CodeIO, err.Error())
	}
	defer r.Close()
	if _, err := r.Lstat(name); err != nil {
		return errf(CodeNotFound, "no such file")
	}
	return nil
}

func (s *Server) nginxFileTest(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[NginxFileSaveArgs](raw)
	if err != nil {
		return nil, err
	}
	_, out, err := s.prepareNginx(ctx, a)
	if err != nil {
		return nil, err
	}
	return NginxFileTestResult{Output: out}, nil
}

func (s *Server) nginxFileSave(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeArgs[NginxFileSaveArgs](raw)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.saveNginx(ctx, a)
}

// saveNginx is the one write path of the editor: validate, stage-test, then
// the usual transaction (atomic replace, nginx -t, reload, restore on failure).
func (s *Server) saveNginx(ctx context.Context, a NginxFileSaveArgs) error {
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
	write := func() (snapshot, error) { return s.put(dir, base, conf, 0o644, -1) }
	return s.transact(ctx, []step{write}, CodeNginxTestFailed, []string{"nginx", "-t"}, "nginx")
}

// prepareNginx validates a request, applies the ownership policy and stages the
// result. It returns the content to write and nginx's output.
func (s *Server) prepareNginx(ctx context.Context, a NginxFileSaveArgs) (string, string, error) {
	if err := s.nginxName(a.Name); err != nil {
		return "", "", err
	}
	if len(a.Content) > MaxContentBytes {
		return "", "", errf(CodeTooLarge, "content is over 1 MiB")
	}
	if !utf8.ValidString(a.Content) || strings.ContainsRune(a.Content, 0) {
		return "", "", errf(CodeInvalidArgs, "content must be UTF-8 text")
	}
	prev, err := s.readNginxFile(a.Name)
	if err != nil {
		return "", "", err
	}
	conf := a.Content
	if isPanelVhost(conf) {
		return "", "", errf(CodeConflict, "the panel's own vhost is not editable here")
	}
	// A file the panel renders becomes the user's once they edit it: mark it so
	// a later site save does not overwrite the edits.
	if pv := site.Parse(prev); pv.Managed {
		if !site.Parse(conf).Meow {
			return "", "", errf(CodeInvalidArgs, "keep the '# meow-lemp:' header on the first line: the panel still manages this site")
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
	out, err := nginx.StageFiles(ctx, execRunner{s.cfg.Exec}, layout, rel)
	if err != nil {
		var te *nginx.TestError
		switch {
		case ctx.Err() != nil:
			return "", errf(CodeTimeout, ctx.Err().Error())
		case errors.As(err, &te):
			return "", errf(CodeNginxTestFailed, te.Output)
		}
		return "", errf(CodeIO, err.Error())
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
		return errf(CodePathEscape, "snippets is not a directory")
	case !errors.Is(err, fs.ErrNotExist):
		return errf(CodeIO, err.Error())
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return errf(CodeIO, err.Error())
	}
	return nil
}

// execRunner adapts the helper's Executor to sys.Runner (combined output).
// Stdin, when the command has any, goes through RunInput; an unreadable
// stdin fails the run instead of running the command on partial input.
type execRunner struct{ x Executor }

func (e execRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if c.Stdin == nil {
		out, err := e.x.Run(ctx, c.Name, c.Args...)
		return sys.Result{Stdout: out}, err
	}
	in, err := io.ReadAll(c.Stdin)
	if err != nil {
		return sys.Result{}, err
	}
	out, err := e.x.RunInput(ctx, in, c.Name, c.Args...)
	return sys.Result{Stdout: out}, err
}
