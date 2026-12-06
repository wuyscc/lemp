package nginx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"meow/internal/core/sys"
)

// TestError is nginx rejecting a staged configuration. Output is nginx's own
// text with the staging directory replaced by the real one.
type TestError struct{ Output string }

func (e *TestError) Error() string { return "nginx test failed: " + e.Output }

// maxRewrite bounds a config file Stage rewrites includes in.
const maxRewrite = 4 << 20

// skipDirs are directories of the nginx tree that no include reads and that
// hold secrets (private keys, password hashes); Stage does not copy them.
var skipDirs = map[string]bool{"lemp-certs": true, "lemp-htpasswd": true}

// Stage tests the configuration as it would be with content at rel (a path
// relative to the nginx directory, e.g. "conf.d/site.conf"): it copies the
// nginx tree to a temporary directory, places content there, points the
// absolute `include` lines at the copy and runs `nginx -t -c <copy>/nginx.conf`.
// Live files are never touched. Certificates, password files and PHP sockets
// are referenced by absolute path outside the tree and stay as they are.
//
// A rejection is a *TestError; on success the returned text is nginx's.
func Stage(ctx context.Context, run sys.Runner, l Layout, rel, content string) (string, error) {
	return StageFiles(ctx, run, l, map[string]string{rel: content})
}

// StageFiles is Stage for several candidate files at once (path relative to
// the nginx directory -> content), e.g. a snippet together with a vhost that
// includes it.
func StageFiles(ctx context.Context, run sys.Runner, l Layout, files map[string]string) (string, error) {
	clean := make(map[string]string, len(files))
	for rel, content := range files {
		rel = filepath.Clean(rel)
		if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return "", fmt.Errorf("stage: invalid path %q", rel)
		}
		clean[rel] = content
	}
	live := l.dir()
	tmp, err := os.MkdirTemp("", "meow-nginx-stage-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := copyTree(live, tmp, live, tmp, ""); err != nil {
		return "", fmt.Errorf("stage: copy nginx tree: %w", err)
	}
	for rel, content := range clean {
		dst := filepath.Join(tmp, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", err
		}
		if fi, err := os.Lstat(dst); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			os.Remove(dst)
		}
		if err := os.WriteFile(dst, []byte(rewriteIncludes(content, live, tmp)), 0o600); err != nil {
			return "", err
		}
	}
	res, err := run.Run(ctx, sys.Cmd{Name: "nginx", Args: []string{"-t", "-c", filepath.Join(tmp, "nginx.conf")}})
	out := strings.TrimSpace(strings.ReplaceAll(string(res.Stdout)+string(res.Stderr), tmp, live))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return out, cerr
		}
		if out == "" {
			out = err.Error()
		}
		return out, &TestError{Output: out}
	}
	return out, nil
}

// copyTree copies src to dst: directories and regular files (config files get
// their includes rewritten); symlinks stay symlinks, pointing into the copy
// when they point inside the tree and at the original target otherwise, so
// `modules` and the like still resolve. A missing top directory is not an error.
func copyTree(src, dst, live, tmp, relDir string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	ents, err := os.ReadDir(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range ents {
		name := e.Name()
		s, d := filepath.Join(src, name), filepath.Join(dst, name)
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(s)
			if err != nil {
				return err
			}
			abs := target
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(src, target)
			}
			if rel, err := filepath.Rel(live, abs); err == nil && !strings.HasPrefix(rel, "..") {
				target = filepath.Join(tmp, rel)
			} else {
				target = abs
			}
			if err := os.Symlink(target, d); err != nil {
				return err
			}
		case e.IsDir():
			if relDir == "" && skipDirs[name] {
				continue
			}
			if err := copyTree(s, d, live, tmp, filepath.Join(relDir, name)); err != nil {
				return err
			}
		case e.Type().IsRegular():
			b, err := os.ReadFile(s)
			if err != nil {
				return err
			}
			if (strings.HasSuffix(name, ".conf") || name == "nginx.conf") && len(b) <= maxRewrite {
				b = []byte(rewriteIncludes(string(b), live, tmp))
			}
			if err := os.WriteFile(d, b, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// rewriteIncludes points `include <live>/...;` directives at tmp, wherever a
// directive can start: at the start of a line or after `{`, `}` or `;`
// (`location /x { include ...; }`). Relative includes resolve against the
// config file's directory under -c and need no change.
func rewriteIncludes(conf, live, tmp string) string {
	re := regexp.MustCompile(`(?m)(^|[{};])(\s*include\s+["']?)` + regexp.QuoteMeta(live) + `/`)
	return re.ReplaceAllString(conf, "${1}${2}"+strings.ReplaceAll(tmp, "$", "$$")+"/")
}
