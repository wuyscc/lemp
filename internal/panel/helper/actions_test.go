package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/resolver"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

type call []string

type fakeExec struct {
	calls []call
	stdin []string          // per call; "" for Run
	out   map[string][]byte // keyed by joined argv
	fail  map[string]error
	fn    func(stdin string) ([]byte, error) // if set, answers RunInput instead of out/fail
	// on, if set, answers a call first; handled=false falls through to fn/out/fail.
	on func(c call) (out []byte, err error, handled bool)
}

func (f *fakeExec) Run(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
	var in []byte
	if cmd.Stdin != nil {
		in, _ = io.ReadAll(cmd.Stdin)
	}
	c := append(call{cmd.Name}, cmd.Args...)
	f.calls = append(f.calls, c)
	f.stdin = append(f.stdin, string(in))
	if f.on != nil {
		if out, err, ok := f.on(c); ok {
			return sys.Result{Stdout: out}, err
		}
	}
	if f.fn != nil {
		out, err := f.fn(string(in))
		return sys.Result{Stdout: out}, err
	}
	k := strings.Join(c, " ")
	return sys.Result{Stdout: f.out[k]}, f.fail[k]
}

func newTestServer(t *testing.T, roots ...string) (*Server, *fakeExec) {
	t.Helper()
	fx := &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	s, err := New(Config{
		Root:        t.TempDir(),
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Units:       []string{"nginx", "php8.3-fpm", "mariadb"},
		Roots:       roots,
		Runner:      fx,
		LookupHost:  resolver.Static().LookupHost,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, fx
}

func do(s *Server, action string, args any) rpc.Response {
	raw, _ := json.Marshal(args)
	return s.Handle(context.Background(), rpc.Request{Action: action, Args: raw})
}

func wantCode(t *testing.T, r rpc.Response, code string) {
	t.Helper()
	if code == "" {
		if !r.OK || r.Error != nil {
			t.Fatalf("want ok, got %+v", r.Error)
		}
		return
	}
	if r.OK || r.Error == nil || r.Error.Code != code {
		t.Fatalf("want error %q, got ok=%v err=%+v", code, r.OK, r.Error)
	}
}

func TestUnitsFromEnv(t *testing.T) {
	e := &state.Env{PHP: []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm"}, {Ver: "8.2", FPMService: "php-fpm"}}, DB: state.DB{Service: "mariadb"}}
	got := rpc.Units(e)
	want := []string{"nginx", "php8.3-fpm", "php-fpm", "mariadb"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	for _, c := range []Config{
		{Units: []string{"nginx; rm -rf /"}, Runner: &fakeExec{}},
		{Units: []string{"-nginx"}, Runner: &fakeExec{}},
		{Roots: []string{"relative/dir"}, Runner: &fakeExec{}},
		{Roots: []string{"/"}, Runner: &fakeExec{}},
		{Roots: []string{"/var/www/"}, Runner: &fakeExec{}},
		{},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestUnknownAction(t *testing.T) {
	s, fx := newTestServer(t)
	wantCode(t, do(s, "shell.exec", map[string]string{"cmd": "id"}), rpc.CodeUnknownAction)
	wantCode(t, do(s, "", nil), rpc.CodeUnknownAction)
	if len(fx.calls) != 0 {
		t.Fatal(fx.calls)
	}
}

func TestSvcObserveDeduplicatesAliasesAndRejectsControl(t *testing.T) {
	s, fx := newTestServer(t)
	const show = "systemctl show --property=Id,LoadState,ActiveState -- "
	for _, alias := range []string{"clamav-freshclam.service", "freshclam.service"} {
		fx.out[show+alias] = []byte("Id=clamav-freshclam.service\nLoadState=loaded\nActiveState=active\n")
	}
	fx.out[show+"fail2ban.service"] = []byte("Id=fail2ban.service\nLoadState=not-found\nActiveState=inactive\n")
	units := decode[[]rpc.ObservedService](t, do(s, rpc.ActionSvcObserve, struct{}{}))
	if len(units) != 1 || units[0].Unit != "clamav-freshclam.service" || units[0].Status != "active" {
		t.Fatalf("observed services = %+v", units)
	}
	wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: units[0].Unit, Op: "restart"}), rpc.CodeInvalidArgs)
}

func TestSvcListReportsManagedAndObservedCapabilities(t *testing.T) {
	s, fx := newTestServer(t)
	s.cfg.DB = state.DB{Service: "mariadb", Engine: "mariadb"}
	const managedShow = "systemctl show --property=ActiveState --value -- "
	const observedShow = "systemctl show --property=Id,LoadState,ActiveState -- "
	fx.out[managedShow+"nginx"] = []byte("reloading\n")
	fx.fail[managedShow+"mariadb"] = errors.New("cannot read database unit")
	for _, alias := range []string{"sshd.service", "ssh.service"} {
		fx.out[observedShow+alias] = []byte("Id=ssh.service\nLoadState=loaded\n")
	}
	fx.out["clamscan --version"] = []byte("ClamAV 1.4\n")
	got := decode[[]rpc.Service](t, do(s, rpc.ActionSvcList, struct{}{}))
	want := []rpc.Service{
		{UnitInfo: rpc.UnitInfo{Unit: "nginx", Name: "nginx", Kind: "nginx"}, Status: "active", TestConfig: true},
		{UnitInfo: rpc.UnitInfo{Unit: "mariadb", Name: "mariadb", Kind: "database"}, Status: "unknown"},
		{UnitInfo: rpc.UnitInfo{Unit: "ssh.service", Name: "OpenSSH", Kind: "ssh"}, Status: "unknown", ReadOnly: true},
		{UnitInfo: rpc.UnitInfo{Unit: "clamav", Name: "ClamAV scanner", Kind: "clamav"}, Status: "on_demand", ReadOnly: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inventory = %+v", got)
	}
	res := decode[rpc.SvcControlResult](t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "nginx", Op: "restart", WithStatus: true}))
	if res.Service == nil || *res.Service != want[0] {
		t.Fatalf("action reported %+v", res.Service)
	}
	wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "ssh.service", Op: "restart", WithStatus: true}), rpc.CodeInvalidArgs)
}

func TestSvcControl(t *testing.T) {
	s, fx := newTestServer(t)
	wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "php8.3-fpm", Op: "restart"}), "")
	if want := (call{"systemctl", "restart", "--", "php8.3-fpm"}); !reflect.DeepEqual(fx.calls, []call{want}) {
		t.Fatalf("calls %v", fx.calls)
	}

	fx.calls = nil
	fx.out["systemctl show --property=ActiveState --value -- mariadb"] = []byte("active\n")
	r := do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "mariadb", Op: "status"})
	wantCode(t, r, "")
	var res rpc.SvcControlResult
	json.Unmarshal(r.Data, &res)
	if res.State != "active" {
		t.Fatalf("state %q", res.State)
	}
}

func TestSvcControlValidation(t *testing.T) {
	s, fx := newTestServer(t)
	for _, a := range []any{
		rpc.SvcControlArgs{Unit: "sshd", Op: "stop"},
		rpc.SvcControlArgs{Unit: "nginx; reboot", Op: "stop"},
		rpc.SvcControlArgs{Unit: "--help", Op: "stop"},
		rpc.SvcControlArgs{Unit: "nginx", Op: "enable"},
		rpc.SvcControlArgs{Unit: "nginx", Op: ""},
		map[string]string{"unit": "nginx", "op": "stop", "extra": "x"},
		"not an object",
	} {
		wantCode(t, do(s, rpc.ActionSvcControl, a), rpc.CodeInvalidArgs)
	}
	r := s.Handle(context.Background(), rpc.Request{Action: rpc.ActionSvcControl, Args: json.RawMessage(`{"unit":"nginx","op":"stop"}{"unit":"x"}`)})
	wantCode(t, r, rpc.CodeInvalidArgs)
	if len(fx.calls) != 0 {
		t.Fatal(fx.calls)
	}
}

func TestSvcControlExecErrors(t *testing.T) {
	s, fx := newTestServer(t)
	fx.fail["systemctl stop -- nginx"] = errors.New("exit status 1")
	wantCode(t, do(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "nginx", Op: "stop"}), rpc.CodeExecFailed)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fx.fail["systemctl start -- nginx"] = context.Canceled
	raw, _ := json.Marshal(rpc.SvcControlArgs{Unit: "nginx", Op: "start"})
	wantCode(t, s.Handle(ctx, rpc.Request{Action: rpc.ActionSvcControl, Args: raw}), rpc.CodeTimeout)
}

func TestSvcTest(t *testing.T) {
	fx := &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	s, err := New(Config{
		Root:        t.TempDir(),
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		Units:       []string{"nginx", "php8.3-fpm", "mariadb"},
		PHP:         []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3"}},
		Runner:      fx,
	})
	if err != nil {
		t.Fatal(err)
	}

	// nginx -t succeeds
	fx.out["nginx -t"] = []byte("nginx: configuration file /etc/nginx/nginx.conf test is successful\n")
	r := do(s, rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "nginx"})
	wantCode(t, r, "")
	var res rpc.SvcTestResult
	json.Unmarshal(r.Data, &res)
	if !res.OK || res.Output != "nginx: configuration file /etc/nginx/nginx.conf test is successful" {
		t.Fatalf("got %+v", res)
	}

	// nginx -t fails: RPC still succeeds with OK=false and diagnostic output
	fx.out["nginx -t"] = []byte("nginx: [emerg] unexpected \"}\" in /etc/nginx/conf.d/bad.conf:3\n")
	fx.fail["nginx -t"] = errors.New("exit status 1")
	r = do(s, rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "nginx"})
	wantCode(t, r, "")
	res = rpc.SvcTestResult{}
	json.Unmarshal(r.Data, &res)
	if res.OK || !strings.Contains(res.Output, "unexpected") {
		t.Fatalf("got %+v", res)
	}

	// php-fpm -t succeeds
	fx.out["/usr/sbin/php-fpm8.3 -t"] = []byte("NOTICE: configuration file /etc/php/8.3/fpm/php-fpm.conf test is successful\n")
	r = do(s, rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "php8.3-fpm"})
	wantCode(t, r, "")
	res = rpc.SvcTestResult{}
	json.Unmarshal(r.Data, &res)
	if !res.OK || !strings.Contains(res.Output, "test is successful") {
		t.Fatalf("got %+v", res)
	}

	// unsupported / disallowed units
	wantCode(t, do(s, rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "mariadb"}), rpc.CodeInvalidArgs)
	wantCode(t, do(s, rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "sshd"}), rpc.CodeInvalidArgs)

	// canceled context returns timeout
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fx.fail["/usr/sbin/php-fpm8.3 -t"] = context.Canceled
	raw, _ := json.Marshal(rpc.SvcTestArgs{Unit: "php8.3-fpm"})
	wantCode(t, s.Handle(ctx, rpc.Request{Action: rpc.ActionSvcTest, Args: raw}), rpc.CodeTimeout)
}

func TestNginxTestReload(t *testing.T) {
	s, fx := newTestServer(t)
	wantCode(t, do(s, rpc.ActionNginxTestReload, nil), "")
	want := []call{{"nginx", "-t"}, {"systemctl", "reload", "--", "nginx"}}
	if !reflect.DeepEqual(fx.calls, want) {
		t.Fatalf("calls %v", fx.calls)
	}

	fx.calls = nil
	fx.out["nginx -t"] = []byte("nginx: [emerg] unexpected \"}\"")
	fx.fail["nginx -t"] = errors.New("exit status 1")
	r := do(s, rpc.ActionNginxTestReload, nil)
	wantCode(t, r, rpc.CodeNginxTestFailed)
	if !strings.Contains(r.Error.Message, "emerg") {
		t.Fatalf("message %q", r.Error.Message)
	}
	if len(fx.calls) != 1 {
		t.Fatalf("reloaded after failed test: %v", fx.calls)
	}

	wantCode(t, do(s, rpc.ActionNginxTestReload, map[string]string{"x": "y"}), rpc.CodeInvalidArgs)
}

// --- fs.write_atomic ---

func jailFixture(t *testing.T) (s *Server, root, outside string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "www")
	outside = filepath.Join(base, "outside")
	for _, d := range []string{root, outside, filepath.Join(root, "site", "conf")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, _ = newTestServer(t, root)
	return s, root, outside
}

func TestWriteAtomicNewAndReplace(t *testing.T) {
	s, root, _ := jailFixture(t)
	p := filepath.Join(root, "site", "conf", "a.conf")

	wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "one"}), "")
	assertFile(t, p, "one", 0o644)

	os.Chmod(p, 0o640)
	wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "two"}), "")
	assertFile(t, p, "two", 0o640) // existing mode preserved

	wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "three", Mode: 0o600}), "")
	assertFile(t, p, "three", 0o600)

	ents, _ := os.ReadDir(filepath.Dir(p))
	if len(ents) != 1 {
		t.Fatalf("temp file left behind: %v", ents)
	}
}

func TestWriteAtomicSymlinkInsideRootAllowed(t *testing.T) {
	s, root, _ := jailFixture(t)
	os.Symlink("site", filepath.Join(root, "alias"))
	wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: filepath.Join(root, "alias", "b.conf"), Content: "x"}), "")
	assertFile(t, filepath.Join(root, "site", "b.conf"), "x", 0o644)

	// os.Root treats absolute symlinks as escapes even when they point inside.
	os.Symlink(filepath.Join(root, "site"), filepath.Join(root, "abs"))
	wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: filepath.Join(root, "abs", "c.conf"), Content: "x"}), rpc.CodePathEscape)
}

func TestWriteAtomicJailEscapes(t *testing.T) {
	s, root, outside := jailFixture(t)
	victim := filepath.Join(outside, "victim")
	os.WriteFile(victim, []byte("orig"), 0o644)
	os.Symlink(outside, filepath.Join(root, "evil"))                    // symlinked parent dir
	os.Symlink(victim, filepath.Join(root, "site", "link.conf"))        // symlinked final component
	os.Symlink(filepath.Join(root, "evil"), filepath.Join(root, "hop")) // chained symlink

	cases := map[string]string{
		filepath.Join(outside, "x"):              rpc.CodePathEscape,
		root:                                     rpc.CodePathEscape,
		root + "x/a":                             rpc.CodePathEscape, // sibling sharing prefix
		"/etc/passwd":                            rpc.CodePathEscape,
		filepath.Join(root, "evil", "victim"):    rpc.CodePathEscape,
		filepath.Join(root, "evil", "new"):       rpc.CodePathEscape,
		filepath.Join(root, "hop", "victim"):     rpc.CodePathEscape,
		filepath.Join(root, "site", "link.conf"): rpc.CodePathEscape,
		filepath.Join(root, "site"):              rpc.CodePathEscape, // directory target
		root + "/site/../../outside/victim":      rpc.CodeInvalidArgs,
		root + "/site/./a":                       rpc.CodeInvalidArgs,
		root + "//site/a":                        rpc.CodeInvalidArgs,
		root + "/site/a/":                        rpc.CodeInvalidArgs,
		"site/a":                                 rpc.CodeInvalidArgs,
		"":                                       rpc.CodeInvalidArgs,
		root + "/site/a\x00b":                    rpc.CodeInvalidArgs,
		filepath.Join(root, "missing", "dir", "a"): rpc.CodeInvalidArgs,
	}
	for p, code := range cases {
		t.Run(p, func(t *testing.T) {
			wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "pwned"}), code)
		})
	}
	assertFile(t, victim, "orig", 0o644)
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Fatal("file created outside jail")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 1 {
		t.Fatalf("outside dir modified: %v", ents)
	}
}

func TestWriteAtomicValidation(t *testing.T) {
	s, root, _ := jailFixture(t)
	p := filepath.Join(root, "site", "a")
	for _, a := range []any{
		rpc.WriteAtomicArgs{Path: p, Content: "x", Mode: 0o777},
		rpc.WriteAtomicArgs{Path: p, Content: "x", Mode: 0o4755},
		rpc.WriteAtomicArgs{Path: p, Content: "x", Mode: 0o666},
		rpc.WriteAtomicArgs{Path: p, Content: strings.Repeat("a", rpc.MaxContentBytes+1)},
		map[string]any{"path": p, "content": "x", "owner": "root"},
	} {
		wantCode(t, do(s, rpc.ActionFSWriteAtomic, a), rpc.CodeInvalidArgs)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("file written despite invalid args")
	}
}

func assertFile(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(p)
	if string(b) != content || fi.Mode() != mode {
		t.Fatalf("%s: got %q %v, want %q %v", p, b, fi.Mode(), content, mode)
	}
}

// --- nginx managed dir ---

func nginxFixture(t *testing.T) (s *Server, nginxConf, sites string) {
	t.Helper()
	base := t.TempDir()
	nginxConf = filepath.Join(base, "nginx")
	sites = filepath.Join(base, "www")
	for _, d := range []string{
		filepath.Join(nginxConf, "lemp-sites", "sub"),
		filepath.Join(nginxConf, "modules-enabled"),
		filepath.Join(nginxConf, "conf.d"),
		sites,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(Config{
		Roots:    []string{sites},
		NginxDir: filepath.Join(nginxConf, "lemp-sites"),
		Runner:   &fakeExec{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, nginxConf, sites
}

// Raw writes can no longer reach the nginx config at all: vhosts are only
// written by nginx.write_vhost from typed fields.
func TestWriteAtomicNginxDirRefused(t *testing.T) {
	s, nc, sites := nginxFixture(t)
	ls := filepath.Join(nc, "lemp-sites")
	for _, p := range []string{
		filepath.Join(ls, "example.com.conf"),
		filepath.Join(nc, "nginx.conf"),
		filepath.Join(nc, "modules-enabled", "x.conf"),
		filepath.Join(nc, "conf.d", "x.conf"),
		filepath.Join(ls, "sub", "x.conf"),
	} {
		t.Run(p, func(t *testing.T) {
			wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "load_module /x.so;"}), rpc.CodePathEscape)
		})
	}
	wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: sites + "/x/../lemp-sites.conf", Content: "x"}), rpc.CodeInvalidArgs)
	if ents, _ := os.ReadDir(ls); len(ents) != 1 { // only "sub"
		t.Fatalf("nginx dir modified: %v", ents)
	}
}

func TestWriteAtomicSitesRootCannotReachNginxDir(t *testing.T) {
	s, nc, sites := nginxFixture(t)
	os.Symlink(filepath.Join(nc, "lemp-sites"), filepath.Join(sites, "abs"))
	rel, _ := filepath.Rel(sites, filepath.Join(nc, "lemp-sites"))
	os.Symlink(rel, filepath.Join(sites, "rel"))
	for _, p := range []string{filepath.Join(sites, "abs", "evil.conf"), filepath.Join(sites, "rel", "evil.conf")} {
		wantCode(t, do(s, rpc.ActionFSWriteAtomic, rpc.WriteAtomicArgs{Path: p, Content: "x"}), rpc.CodePathEscape)
	}
	if ents, _ := os.ReadDir(filepath.Join(nc, "lemp-sites")); len(ents) != 1 { // only "sub"
		t.Fatalf("nginx dir modified: %v", ents)
	}
}

func TestNewRejectsOverlappingManagedDirs(t *testing.T) {
	for _, c := range []Config{
		{Roots: []string{"/etc/nginx"}, NginxDir: "/etc/nginx/lemp-sites"},
		{Roots: []string{"/var/www/nginx/lemp-sites/x"}, NginxDir: "/var/www/nginx/lemp-sites"},
		{Roots: []string{"/etc/nginx/lemp-sites"}, NginxDir: "/etc/nginx/lemp-sites"},
		{NginxDir: "relative"},
		{Roots: []string{"/etc/php"}, PHP: []state.PHP{{Ver: "8.3", PoolDir: "/etc/php/8.3/fpm/pool.d"}}},
		{Roots: []string{"/etc/opt/remi/php83/php.d"}, PHP: []state.PHP{{Ver: "8.3", IniDir: "/etc/opt/remi/php83/php.d"}}},
		{Roots: []string{"/etc/nginx"}, HtpasswdDir: "/etc/nginx/lemp-htpasswd"},
		{WebUser: "www-data\nuser = root"},
		{Roots: []string{"/etc/letsencrypt/live"}, LEDir: "/etc/letsencrypt"},
		{LEDir: "relative"},
	} {
		c.Runner = &fakeExec{}
		if _, err := New(c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func TestEnsureDir(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "lemp-sites")
	if err := EnsureDir(d, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(d)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", fi, err)
	}
	if err := EnsureDir(d, os.Getuid(), os.Getgid()); err != nil { // idempotent
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	os.Symlink(base, link)
	if err := EnsureDir(link, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("accepted symlink as managed dir")
	}
	f := filepath.Join(base, "file")
	os.WriteFile(f, nil, 0o644)
	if err := EnsureDir(f, os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("accepted regular file as managed dir")
	}
}
