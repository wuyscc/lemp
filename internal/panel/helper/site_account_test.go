package helper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

type isoFixture struct {
	root    string
	nginx   string
	poolDir string
	sockDir string
	iniDir  string
	cronDir string
	runner  *fakeExec
	users   map[string]int
	s       *Server
}

func newIsoFixture(t *testing.T, enabled bool) *isoFixture {
	t.Helper()
	root := t.TempDir()
	nginx := filepath.Join(root, "etc/nginx/conf.d")
	poolDir := filepath.Join(root, "etc/php/8.3/fpm/pool.d")
	sockDir := "/run/php"
	iniDir := filepath.Join(root, "etc/php/8.3/fpm/conf.d")
	cronDir := filepath.Join(root, "etc/cron.d")
	www := filepath.Join(root, "var/www")
	sess := filepath.Join(root, "var/lib/lemp/sessions")
	for _, d := range []string{
		nginx,
		filepath.Join(root, "etc/nginx/lemp-htpasswd"),
		filepath.Join(root, "etc/nginx/lemp-certs"),
		poolDir, iniDir, cronDir, www, sess,
		filepath.Join(root, "etc/meow-lemp"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if enabled {
		mainConf := filepath.Join(root, "etc/nginx/nginx.conf")
		if err := os.WriteFile(mainConf, []byte("user "+isolation.WebUser+";\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "etc/nginx/conf.d/00-meow-isolation.conf"), []byte("disable_symlinks if_not_owner;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(iniDir, "90-meow-isolation.ini"), []byte("opcache.validate_permission = 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runner := &fakeExec{}
	users := map[string]int{isolation.WebUser: os.Getuid()}
	lookup := func(name string) (int, int, error) {
		if uid, ok := users[name]; ok {
			return uid, os.Getgid(), nil
		}
		return 0, 0, errors.New("no such user")
	}
	prov := isolation.Provisioner{
		Runner: &isoAccountRunner{Fake: sys.NewFake(), users: users},
		Root:   root,
		Lookup: lookup,
	}
	cfg := Config{
		Root:        root,
		Units:       []string{"nginx", "php8.3-fpm"},
		Roots:       []string{www},
		NginxDir:    nginx,
		HtpasswdDir: filepath.Join(root, "etc/nginx/lemp-htpasswd"),
		CertDir:     filepath.Join(root, "etc/nginx/lemp-certs"),
		CronDir:     cronDir,
		WebUser:     isolation.WebUser,
		WebUID:      os.Getuid(),
		WebGID:      os.Getgid(),
		PHP:         []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "php-fpm8.3", PoolDir: poolDir, SockDir: sockDir, IniDir: iniDir}},
		Runner:      runner,
		LookupUser:  lookup,
		Accounts:    prov,
		LookupHost:  resolver.Static().LookupHost,
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &isoFixture{
		root: root, nginx: nginx, poolDir: poolDir, sockDir: sockDir,
		iniDir: iniDir, cronDir: cronDir, runner: runner, users: users, s: s,
	}
}

type isoAccountRunner struct {
	*sys.Fake
	users map[string]int
}

func (r *isoAccountRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	res, err := r.Fake.Run(ctx, c)
	if err != nil {
		return res, err
	}
	name := ""
	if len(c.Args) > 0 {
		name = c.Args[len(c.Args)-1]
	}
	switch c.Name {
	case "id", "getent":
		if _, ok := r.users[name]; !ok {
			return res, &sys.ExitError{Cmd: c, Code: 1}
		}
	case "useradd":
		r.users[name] = os.Getuid()
	case "userdel":
		delete(r.users, name)
	}
	return res, nil
}

func TestSiteCreateDisabledIsolation(t *testing.T) {
	f := newIsoFixture(t, false)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), rpc.CodeIsolationOff)
}

func TestSiteCreateRefusesExistingFilesAndSucceedsAfterEmptying(t *testing.T) {
	f := newIsoFixture(t, true)
	paths, err := isolation.PathsFor(f.root, "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.Code, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(paths.Code, "keep.txt")
	if err := os.WriteFile(marker, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), rpc.CodeSiteFilesExist)
	if _, ok, _ := isolation.RegistryAt(f.root).Get("a.example.com"); ok {
		t.Fatal("registry entry written despite CodeSiteFilesExist")
	}

	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	resp := do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"})
	wantCode(t, resp, "")
	var info rpc.SiteInfo
	if err := json.Unmarshal(resp.Data, &info); err != nil {
		t.Fatal(err)
	}
	if info.Domain != "a.example.com" || info.User != "s_a_example_com_e6d88828f9" || info.Dir != paths.Base {
		t.Errorf("info = %+v", info)
	}
}

func TestWritePoolAndVhostRequireRegisteredSite(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{
		Domain: "missing.example.com",
		Vhost:  &rpc.VhostArgs{Domain: "missing.example.com", PHP: "8.3"},
		Pool:   &rpc.PoolArgs{Domain: "missing.example.com", PHP: "8.3", PM: "ondemand", MaxChildren: 5},
	}), rpc.CodeNotFound)
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{
		Domain: "missing.example.com", PHP: "8.3",
	}), rpc.CodeNotFound)
}

func TestWritePoolIsolatedConfigAndIniOverride(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")
	paths, _ := isolation.PathsFor(f.root, "a.example.com")
	siteIni := "memory_limit = 128M\ndisplay_errors = On\nopen_basedir = /etc\n"
	if err := os.WriteFile(paths.PHPIni, []byte(siteIni), 0o640); err != nil {
		t.Fatal(err)
	}

	wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{
		Domain: "a.example.com",
		Vhost:  &rpc.VhostArgs{Domain: "a.example.com", PHP: "8.3", Root: "public"},
		Pool: &rpc.PoolArgs{
			Domain:      "a.example.com",
			PHP:         "8.3",
			PM:          "dynamic",
			MaxChildren: 12,
			Ini:         map[string]int{"memory_limit": 256},
		},
	}), "")

	poolPath := site.IsolatedPoolFile(f.poolDir, "a.example.com")
	b, err := os.ReadFile(poolPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"user = s_a_example_com_e6d88828f9",
		"listen.group = " + isolation.WebUser,
		"pm = dynamic",
		"pm.max_children = 12",
		"php_admin_value[open_basedir] = " + paths.Code + "/:" + paths.Tmp + "/:" + paths.Sessions + "/",
		"php_admin_value[display_errors] = On",
		"php_admin_value[memory_limit] = 256M",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("pool missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "128M") {
		t.Errorf("panel ini did not override conf.d/php.ini:\n%s", got)
	}
	if strings.Contains(got, "open_basedir] = /etc") {
		t.Errorf("rejected key open_basedir leaked into pool:\n%s", got)
	}
}

func TestWriteVhostUsesIsolatedPaths(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")
	paths, _ := isolation.PathsFor(f.root, "a.example.com")

	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{
		Domain: "a.example.com",
		PHP:    "8.3",
		Root:   "public",
	}), "")

	b, err := os.ReadFile(filepath.Join(f.nginx, "a.example.com.conf"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"root " + filepath.Join(paths.Code, "public") + ";",
		"access_log " + filepath.Join(paths.NginxLogs, "access.log") + " ",
		"error_log " + filepath.Join(paths.NginxLogs, "error.log") + ";",
		"include " + filepath.Join(paths.NginxConf, "*.conf") + ";",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("vhost missing %q:\n%s", want, got)
		}
	}
}

func TestSiteRemoveDisabledSiteAndIdempotent(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")
	panelCron := filepath.Join(f.cronDir, "lemp-a_example_com")
	if err := os.WriteFile(panelCron, []byte("* * * * * s_a_example_com_e6d88828f9 /usr/bin/php\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rotateFile := filepath.Join(f.root, "etc/logrotate.d/meow-a.example.com")

	wantCode(t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{Domain: "a.example.com", User: isolation.DefaultUser("a.example.com")}), "")
	if _, ok := f.users["s_a_example_com_e6d88828f9"]; ok {
		t.Error("user still exists after site.remove")
	}
	if _, ok, _ := isolation.RegistryAt(f.root).Get("a.example.com"); ok {
		t.Error("registry entry still exists after site.remove")
	}
	for _, p := range []string{rotateFile, panelCron} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists: %v", p, err)
		}
	}
	// Second call is idempotent.
	wantCode(t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{Domain: "a.example.com", User: isolation.DefaultUser("a.example.com")}), "")
}

type remoteFailRunner struct {
	code   int
	stderr string
}

func (r remoteFailRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	return sys.Result{ExitCode: r.code, Stderr: []byte(r.stderr)}, &sys.ExitError{Cmd: c, Code: r.code}
}

func TestSiteCreateMapsRemoteTypedSentinels(t *testing.T) {
	tests := []struct {
		name      string
		code      int
		stderr    string
		wantCode  string
		wantField string
	}{
		{
			name:      "site files exist",
			code:      isolation.ExitSiteFilesExist,
			stderr:    "localized or custom message without english phrase\n",
			wantCode:  rpc.CodeSiteFilesExist,
			wantField: "domain",
		},
		{
			name:      "user taken",
			code:      isolation.ExitUserTaken,
			stderr:    "localized or custom message without english phrase\n",
			wantCode:  rpc.CodeUserTaken,
			wantField: "user",
		},
		{
			name:      "user mismatch",
			code:      isolation.ExitUserMismatch,
			stderr:    "localized or custom message without english phrase\n",
			wantCode:  rpc.CodeUserTaken,
			wantField: "user",
		},
		{
			name:     "generic exec error",
			code:     1,
			stderr:   "unexpected failure\n",
			wantCode: rpc.CodeExecFailed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newIsoFixture(t, true)
			f.s.cfg.Accounts = isolation.Remote{
				Runner: remoteFailRunner{code: tc.code, stderr: tc.stderr},
				Root:   f.root,
			}
			resp := do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com", User: "shop"})
			wantCode(t, resp, tc.wantCode)
			if tc.wantField != "" && resp.Error.Field != tc.wantField {
				t.Errorf("field = %q, want %q", resp.Error.Field, tc.wantField)
			}
		})
	}
}
