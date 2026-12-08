package wp

import (
	"context"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// isoHost answers id, getent and useradd like a host would, and echoes the
// command line as wp-cli does after --prompt.
type isoHost struct {
	*sys.Fake
	uids map[string]int
}

func (h *isoHost) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	res, err := h.Fake.Run(ctx, c)
	if err != nil {
		return res, err
	}
	name := ""
	if len(c.Args) > 0 {
		name = c.Args[len(c.Args)-1]
	}
	switch c.Name {
	case "id", "getent":
		if _, ok := h.uids[name]; !ok {
			return res, &sys.ExitError{Cmd: c, Code: 1}
		}
	case "useradd":
		h.uids[name] = 990
	}
	if slices.Contains(c.Args, "--prompt=admin_password") {
		in := h.Stdins()
		echo := "wp core install --admin_password='" + strings.TrimSpace(string(in[len(in)-1])) + "'\n"
		if c.Stdout != nil {
			_, _ = io.WriteString(c.Stdout, echo)
		} else {
			res.Stdout = []byte(echo)
		}
	}
	return res, nil
}

func (h *isoHost) lookup(name string) (int, int, error) {
	uid, ok := h.uids[name]
	if !ok {
		return 0, 0, user.UnknownUserError(name)
	}
	return uid, uid, nil
}

// enableIsolation turns m into a manager on a host with isolation enabled and
// returns the host and the path of the UI log.
func enableIsolation(t *testing.T, m *Manager, dir string) (*isoHost, string) {
	t.Helper()
	lay := m.Sites.Layout
	for path, data := range map[string]string{
		lay.MainConf(): "user meow-web;\n",
		filepath.Join(lay.VhostDir(), "00-meow-isolation.conf"): "disable_symlinks if_not_owner;\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ini := "/etc/php/8.3/fpm/conf.d"
	if err := os.MkdirAll(filepath.Join(dir, ini), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &isoHost{Fake: sys.NewFake(), uids: map[string]int{}}
	log := filepath.Join(dir, "meow.log")
	var out strings.Builder
	u := ui.New(ui.Options{Out: &out, Err: &out, Runner: h, LogPath: log, DebugDir: dir})
	m.Runner, m.UI = h, u
	m.Sites.Runner, m.Sites.UI, m.Sites.Lookup = h, u, h.lookup
	m.Sites.Isolation = &isolation.Host{
		Runner:     h,
		Root:       dir,
		Layout:     lay,
		Txn:        m.Sites.Txn,
		PHP:        []state.PHP{{Ver: "8.3", IniDir: ini}},
		PHPService: fakeDistro{}.PHPFPMService,
	}
	return h, log
}

func TestInstallWordPressIsolated(t *testing.T) {
	const pass = "s3cret-admin-pw"
	env := map[string]string{
		"MEOW_YES":               "1",
		"MEOW_WP_ADMIN_USER":     "boss",
		"MEOW_WP_ADMIN_EMAIL":    "b@example.com",
		"MEOW_WP_ADMIN_PASSWORD": pass,
	}
	m, hc, _, dir := setupWP(t, env)
	h, log := enableIsolation(t, m, dir)

	res, err := m.Install(context.Background(), site.AddOptions{Domain: "blog.example.com", Isolated: true})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	const owner = "s_blog_example_com"
	docroot := res.Site.DocRoot
	tmp := filepath.Join(dir, "meow/blog.example.com/tmp")
	config := filepath.Join(docroot, "wp-config.php")

	calls, stdins := h.Calls(), h.Stdins()
	tarAt, chownAt, installAt := -1, -1, -1
	for i, c := range calls {
		for _, a := range c.Args {
			if strings.Contains(a, pass) {
				t.Errorf("password in the arguments of %s", c.Name)
			}
		}
		switch {
		case c.Name == "tar":
			tarAt = i
		case c.String() == "chown -h "+owner+":meow-web "+config:
			chownAt = i
		case c.Name == "php8.3":
			installAt = i
		}
	}
	if tarAt < 0 || chownAt < 0 || installAt < 0 || chownAt > installAt {
		t.Fatalf("tar=%d chown=%d install=%d in %q", tarAt, chownAt, installAt, h.Lines())
	}

	tar := calls[tarAt]
	if tar.User != owner || tar.Dir != docroot || !slices.Equal(tar.Args, []string{"-xzf", "-", "--strip-components=1"}) {
		t.Errorf("tar: user=%q dir=%q args=%q", tar.User, tar.Dir, tar.Args)
	}
	if string(stdins[tarAt]) != string(hc.routes[wpTarURL]) {
		t.Error("tar did not get the archive on stdin")
	}

	install := calls[installAt]
	if install.User != owner || install.Dir != docroot {
		t.Errorf("wp-cli: user=%q dir=%q", install.User, install.Dir)
	}
	if !slices.Equal(install.Env, sys.UserEnv(owner, tmp)) {
		t.Errorf("wp-cli env = %q", install.Env)
	}
	if slices.Contains(install.Args, "--allow-root") || !slices.Contains(install.Args, "--prompt=admin_password") {
		t.Errorf("wp-cli args = %q", install.Args)
	}
	if string(stdins[installAt]) != pass+"\n" {
		t.Errorf("wp-cli stdin = %q", stdins[installAt])
	}
	// wp-cli repeats a prompted value in its output.
	logged, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logged), pass) {
		t.Errorf("password in the log:\n%s", logged)
	}
	if st, err := os.Stat(config); err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf("wp-config.php: %v %v", st, err)
	}
}
