package laravel

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
)

// isoHost answers id, getent and useradd like a host would. project stands in
// for create-project and the code it runs as the site user.
type isoHost struct {
	*sys.Fake
	uids    map[string]int
	project func(code string)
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
	case "userdel":
		delete(h.uids, name)
	}
	if len(c.Args) > 3 && c.Args[1] == "create-project" {
		h.project(c.Args[3])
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

func plainProject(code string) {
	_ = os.MkdirAll(filepath.Join(code, "public"), 0o755)
	_ = os.WriteFile(filepath.Join(code, ".env"), []byte("APP_URL=x\n"), 0o644)
}

func enableIsolation(t *testing.T, m *Manager, dir string) *isoHost {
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
	h := &isoHost{Fake: sys.NewFake(), uids: map[string]int{}, project: plainProject}
	m.Runner, m.Composer.Runner, m.Sites.Runner, m.Sites.Lookup = h, h, h, h.lookup
	m.Sites.Isolation = &isolation.Host{
		Runner:     h,
		Root:       dir,
		Layout:     lay,
		Txn:        m.Sites.Txn,
		PHP:        []state.PHP{{Ver: "8.3", IniDir: ini}},
		PHPService: fakeDistro{}.PHPFPMService,
	}
	return h
}

const (
	isoDomain = "app.example.com"
	isoUser   = "s_app_example_com"
)

func isoOptions() site.AddOptions {
	return site.AddOptions{Domain: isoDomain, Isolated: true, DB: true}
}

func TestNewLaravelIsolated(t *testing.T) {
	m, dir := setupLaravel(t, map[string]string{"MEOW_LARAVEL_CRON": "y"})
	h := enableIsolation(t, m, dir)
	res, err := m.New(context.Background(), isoOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	base := filepath.Join(dir, "meow", isoDomain)
	code, tmp := filepath.Join(base, "public_html"), filepath.Join(base, "tmp")
	env := filepath.Join(code, ".env")

	calls := h.Calls()
	createAt := slices.IndexFunc(calls, func(c sys.Cmd) bool { return slices.Contains(c.Args, "create-project") })
	if createAt < 0 {
		t.Fatalf("no create-project in %q", h.Lines())
	}
	create := calls[createAt]
	if create.User != isoUser || create.Dir != tmp {
		t.Errorf("composer: user=%q dir=%q", create.User, create.Dir)
	}
	want := append(sys.UserEnv(isoUser, tmp), "COMPOSER_HOME="+filepath.Join(tmp, "composer"))
	if !slices.Equal(create.Env, want) {
		t.Errorf("composer env = %q, want %q", create.Env, want)
	}
	chownAt := slices.Index(h.Lines(), "chown -h "+isoUser+":meow-web "+env)
	if chownAt < createAt {
		t.Errorf(".env not handed back (%d): %q", chownAt, h.Lines())
	}
	got, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"APP_URL=http://app.example.com", "DB_PASSWORD=secretpw"} {
		if !strings.Contains(string(got), line+"\n") {
			t.Errorf(".env lacks %q:\n%s", line, got)
		}
	}
	if st, err := os.Stat(env); err != nil || st.Mode().Perm() != 0o640 {
		t.Errorf(".env: %v %v", st, err)
	}

	cron := filepath.Join(dir, "etc/cron.d/meow-lemp-app-example-com")
	line, err := os.ReadFile(cron)
	if err != nil {
		t.Fatal(err)
	}
	if want := "* * * * * " + isoUser + " cd " + code + " && php8.3 artisan schedule:run >> /dev/null 2>&1\n"; string(line) != want {
		t.Errorf("cron = %q, want %q", line, want)
	}
	if res.Site.User != isoUser {
		t.Errorf("site = %+v", res.Site)
	}

	// 'meow site remove' recognises the cron file as this site's.
	if err := m.Sites.Remove(context.Background(), isoDomain, site.RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cron); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cron left after remove: %v", err)
	}
}

// create-project runs code of the site user, which can leave anything at .env.
func TestNewLaravelIsolatedDoesNotFollowEnv(t *testing.T) {
	for name, plant := range map[string]func(env, secret string) error{
		"symlink": func(env, secret string) error { return os.Symlink(secret, env) },
		"fifo":    func(env, _ string) error { return syscall.Mkfifo(env, 0o644) },
		// A second name of a file that belongs to someone else.
		"hard link": func(env, secret string) error { return os.Link(secret, env) },
	} {
		t.Run(name, func(t *testing.T) {
			m, dir := setupLaravel(t, map[string]string{"MEOW_YES": "1"})
			h := enableIsolation(t, m, dir)
			secret := filepath.Join(dir, "secret")
			if err := os.WriteFile(secret, []byte("root only\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var env string
			h.project = func(code string) {
				env = filepath.Join(code, ".env")
				if err := plant(env, secret); err != nil {
					t.Error(err)
				}
			}
			if _, err := m.New(context.Background(), isoOptions()); err == nil || !strings.Contains(err.Error(), env) {
				t.Fatalf("err = %v, want one about %s", err, env)
			}
			if got, err := os.ReadFile(secret); err != nil || string(got) != "root only\n" {
				t.Errorf("secret = %q %v", got, err)
			}
			if st, err := os.Stat(secret); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("secret mode: %v %v", st, err)
			}
			if slices.ContainsFunc(h.Lines(), func(l string) bool { return strings.HasPrefix(l, "chown -h ") }) {
				t.Errorf("chown after a refused .env: %q", h.Lines())
			}
		})
	}
}

// A cron file naming a removed user would run in a later site of that name.
func TestNewLaravelIsolatedFailureRemovesCron(t *testing.T) {
	m, dir := setupLaravel(t, map[string]string{"MEOW_LARAVEL_CRON": "y"})
	h := enableIsolation(t, m, dir)
	cron := filepath.Join(dir, "etc/cron.d/meow-lemp-app-example-com")
	refused := false
	// Reject the pool that is checked after the AppHook has written the cron.
	m.Sites.Txn = txn.New(sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		if _, err := os.Stat(cron); err == nil && c.Name == "php-fpm8.3" {
			refused = true
			return sys.Result{}, errors.New("bad pool")
		}
		return h.Run(ctx, c)
	}), nil, fakeDistro{}, fakeSvc{})
	if _, err := m.New(context.Background(), isoOptions()); err == nil {
		t.Fatal("expected an error")
	}
	if !refused {
		t.Fatal("the cron file was not there when the pool check ran")
	}
	if _, err := os.Stat(cron); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cron left behind: %v", err)
	}
}
