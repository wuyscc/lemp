package nginx

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

// stageRunner stands in for nginx: it follows the main file's includes (the
// directory of the -c file is the conf prefix) and fails when a loaded file
// contains "BROKEN".
type stageRunner struct {
	conf    string // -c argument
	sawLive bool
	loaded  []string
}

func (r *stageRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	r.conf = c.Args[len(c.Args)-1]
	dir := filepath.Dir(r.conf)
	b, _ := os.ReadFile(r.conf)
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(strings.TrimSuffix(strings.TrimSpace(l), ";"))
		if len(f) != 2 || f[0] != "include" {
			continue
		}
		pat := f[1]
		if !filepath.IsAbs(pat) {
			pat = filepath.Join(dir, pat)
		}
		if !strings.HasPrefix(pat, dir) {
			r.sawLive = true
		}
		files, _ := filepath.Glob(pat)
		for _, p := range files {
			r.loaded = append(r.loaded, strings.TrimPrefix(p, dir+"/"))
			d, _ := os.ReadFile(p)
			if strings.Contains(string(d), "BROKEN") {
				return sys.Result{Stderr: []byte("nginx: [emerg] unknown directive in " + p + ":1\nnginx: configuration file " + r.conf + " test failed\n")},
					&sys.ExitError{Code: 1}
			}
		}
	}
	return sys.Result{Stderr: []byte("nginx: configuration file " + r.conf + " test is successful\n")}, nil
}

type runnerFunc func(sys.Cmd) (sys.Result, error)

func (f runnerFunc) Run(_ context.Context, c sys.Cmd) (sys.Result, error) { return f(c) }

func fixture(t *testing.T) Layout {
	t.Helper()
	d := filepath.Join(t.TempDir(), "nginx")
	for p, c := range map[string]string{
		"nginx.conf":                   "events {}\nhttp {\n    include " + d + "/mime.types;\n    include " + d + "/conf.d/*.conf;\n}\n",
		"mime.types":                   "types {}\n",
		"conf.d/a.conf":                "server { server_name a; include conf.d/snippets/s.conf; }\n",
		"conf.d/snippets/s.conf":       "# s\n",
		"lemp-certs/x.com/privkey.pem": "SECRET",
	} {
		p = filepath.Join(d, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	return Layout{Dir: d}
}

func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		if e.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			fi, _ := e.Info()
			m[p] = string(b) + "|" + fi.Mode().String()
		} else {
			m[p] = "dir"
		}
		return nil
	})
	return m
}

func TestStageValidAndLiveUntouched(t *testing.T) {
	l := fixture(t)
	before := snapshotTree(t, l.Dir)
	r := &stageRunner{}
	out, err := Stage(t.Context(), r, l, "conf.d/new.conf", "server { listen 80; }\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "successful") || strings.Contains(out, "meow-nginx-stage") || !strings.Contains(out, l.Dir) {
		t.Fatalf("output not scrubbed: %q", out)
	}
	if r.sawLive {
		t.Fatal("an include still points at the live tree")
	}
	got := strings.Join(r.loaded, ",")
	if !strings.Contains(got, "conf.d/new.conf") || !strings.Contains(got, "conf.d/a.conf") || !strings.Contains(got, "mime.types") {
		t.Fatalf("loaded %v", r.loaded)
	}
	if _, err := os.Stat(filepath.Dir(r.conf)); err == nil {
		t.Fatal("staging dir left behind")
	}
	after := snapshotTree(t, l.Dir)
	if len(before) != len(after) {
		t.Fatalf("live tree changed: %v -> %v", before, after)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s changed", k)
		}
	}
}

func TestStageBrokenIsScrubbedTestError(t *testing.T) {
	l := fixture(t)
	_, err := Stage(t.Context(), &stageRunner{}, l, "conf.d/a.conf", "BROKEN\n")
	var te *TestError
	if !errors.As(err, &te) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(te.Output, "meow-nginx-stage") || !strings.Contains(te.Output, l.Dir+"/conf.d/a.conf") {
		t.Fatalf("output %q", te.Output)
	}
	if b, _ := os.ReadFile(filepath.Join(l.Dir, "conf.d/a.conf")); strings.Contains(string(b), "BROKEN") {
		t.Fatal("live file overwritten")
	}
}

func TestStageSkipsSecretsAndMissingDirs(t *testing.T) {
	l := fixture(t)
	r := &stageRunner{}
	// A new snippet in a snippets dir that does not exist yet.
	os.RemoveAll(filepath.Join(l.Dir, "conf.d/snippets"))
	if _, err := Stage(t.Context(), r, l, "conf.d/snippets/new.conf", "# x\n"); err != nil {
		t.Fatal(err)
	}
	// The stage copy has no private keys.
	if _, err := Stage(t.Context(), runnerFunc(func(c sys.Cmd) (sys.Result, error) {
		if _, err := os.Stat(filepath.Join(filepath.Dir(c.Args[2]), "lemp-certs")); err == nil {
			t.Error("lemp-certs copied")
		}
		return sys.Result{}, nil
	}), l, "conf.d/x.conf", ""); err != nil {
		t.Fatal(err)
	}
	// A missing nginx dir is nginx's error to report, not Stage's.
	if _, err := Stage(t.Context(), r, Layout{Dir: filepath.Join(t.TempDir(), "none")}, "conf.d/x.conf", ""); err != nil {
		t.Fatal(err)
	}
}

func TestStageRejectsBadPath(t *testing.T) {
	l := fixture(t)
	for _, p := range []string{"", "..", "../x", "/etc/x"} {
		if _, err := Stage(t.Context(), &stageRunner{}, l, p, ""); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestStageKeepsSymlinks(t *testing.T) {
	l := fixture(t)
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(l.Dir, "modules"))
	os.Symlink("conf.d/snippets", filepath.Join(l.Dir, "snip"))
	_, err := Stage(t.Context(), runnerFunc(func(c sys.Cmd) (sys.Result, error) {
		d := filepath.Dir(c.Args[2])
		if got, _ := os.Readlink(filepath.Join(d, "modules")); got != outside {
			t.Errorf("modules -> %q", got)
		}
		if got, _ := os.Readlink(filepath.Join(d, "snip")); got != filepath.Join(d, "conf.d/snippets") {
			t.Errorf("snip -> %q", got)
		}
		return sys.Result{}, nil
	}), l, "conf.d/x.conf", "")
	if err != nil {
		t.Fatal(err)
	}
}

// An include that does not start its line (after a `{`, `}` or `;`) is still
// pointed at the copy; otherwise nginx reads the live file instead of the
// candidate and a broken candidate passes (found against a real nginx).
func TestRewriteIncludesMidLine(t *testing.T) {
	live, tmp := "/etc/nginx", "/tmp/s"
	for in, want := range map[string]string{
		"include /etc/nginx/a.conf;":                         "include /tmp/s/a.conf;",
		"    include \"/etc/nginx/a.conf\";":                 "    include \"/tmp/s/a.conf\";",
		"location /x { include /etc/nginx/a.conf; }":         "location /x { include /tmp/s/a.conf; }",
		"server { listen 80; include '/etc/nginx/a.conf'; }": "server { listen 80; include '/tmp/s/a.conf'; }",
		"}include /etc/nginx/a.conf;include /etc/nginx/b;":   "}include /tmp/s/a.conf;include /tmp/s/b;",
		"include conf.d/a.conf;":                             "include conf.d/a.conf;",
		"root /etc/nginx/html;":                              "root /etc/nginx/html;",
		"x_include /etc/nginx/a.conf;":                       "x_include /etc/nginx/a.conf;",
		"include /etc/nginxfoo/a.conf;":                      "include /etc/nginxfoo/a.conf;",
	} {
		if got := rewriteIncludes(in, live, tmp); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}
