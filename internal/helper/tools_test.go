package helper

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"meow/internal/core/stack/site"
	"meow/internal/core/state"
)

// toolExec fakes RunTool: it records argv and env, prints lines and can block.
type toolExec struct {
	fakeExec
	mu    sync.Mutex
	argv  []string
	env   []string
	lines []string
	code  int
	err   error
	block chan struct{} // if set, wait for close or ctx
	after func()        // runs before returning (writes creds)
}

func (x *toolExec) RunTool(ctx context.Context, env []string, on func(string), name string, args ...string) (int, error) {
	x.mu.Lock()
	x.argv, x.env = append([]string{name}, args...), env
	x.mu.Unlock()
	for _, l := range x.lines {
		on(l)
	}
	if x.block != nil {
		select {
		case <-x.block:
		case <-ctx.Done():
			return -1, ctx.Err()
		}
	}
	if x.after != nil {
		x.after()
	}
	return x.code, x.err
}

type toolFix struct {
	s     *Server
	x     *toolExec
	nginx string
	creds string
}

func newToolFix(t *testing.T, mod func(*Config)) *toolFix {
	t.Helper()
	base := t.TempDir()
	f := &toolFix{x: &toolExec{fakeExec: fakeExec{out: map[string][]byte{}, fail: map[string]error{}}},
		nginx: filepath.Join(base, "conf.d"), creds: filepath.Join(base, "credentials")}
	os.MkdirAll(f.nginx, 0o755)
	cfg := Config{AllowedUIDs: []uint32{uint32(os.Getuid())}, NginxDir: f.nginx, MeowBin: "/opt/meow-lemp/meow", CredsFile: f.creds,
		PHP: []state.PHP{{Ver: "8.3"}, {Ver: "8.2"}}, DB: state.DB{Engine: "mariadb", Service: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"}, OwnedFile: filepath.Join(base, "owned.json"),
		Exec: f.x, ToolTimeout: 5 * time.Second}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	t.Cleanup(s.Close)
	return f
}

func (f *toolFix) run(t *testing.T, a ToolRunArgs, want string) string {
	t.Helper()
	r := do(f.s, ActionToolsRun, a)
	wantCode(t, r, want)
	if want != "" {
		return ""
	}
	var res ToolRunResult
	json.Unmarshal(r.Data, &res)
	return res.Job
}

func (f *toolFix) status(t *testing.T, job string, off int64) ToolStatusResult {
	t.Helper()
	r := do(f.s, ActionToolsStatus, ToolStatusArgs{Job: job, Offset: off})
	wantCode(t, r, "")
	var res ToolStatusResult
	json.Unmarshal(r.Data, &res)
	return res
}

func (f *toolFix) wait(t *testing.T, job string) ToolStatusResult {
	t.Helper()
	for i := 0; i < 500; i++ {
		f.s.tools.wg.Wait()
		if st := f.status(t, job, 0); st.State != ToolRunning {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return ToolStatusResult{}
}

func (f *toolFix) vhost(domain string) {
	os.WriteFile(filepath.Join(f.nginx, domain+".conf"), []byte("# meow-lemp: type=php php=8.3\n"), 0o644)
}

func TestToolsArgvAndEnv(t *testing.T) {
	cases := []struct {
		a     ToolRunArgs
		vhost bool
		argv  []string
	}{
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "wp.example.com", PHP: "8.2", PMA: true}, false, []string{"wp", "install", "wp.example.com", "--php", "8.2", "--pma"}},
		{ToolRunArgs{Tool: ToolLaravelNew, Domain: "app.example.com", DB: true}, false, []string{"laravel", "new", "app.example.com", "--db"}},
		{ToolRunArgs{Tool: ToolPMAInstall}, false, []string{"pma", "install"}},
		{ToolRunArgs{Tool: ToolPMARemove}, false, []string{"pma", "remove"}},
		{ToolRunArgs{Tool: ToolPMAAttach, Domain: "a.example.com"}, true, []string{"pma", "attach", "a.example.com"}},
		{ToolRunArgs{Tool: ToolComposerInstall}, false, []string{"composer", "install"}},
		{ToolRunArgs{Tool: ToolPHPSet, PHP: "8.3", Settings: map[string]string{"upload_max_filesize": "128M", "display_errors": "Off", "date.timezone": "Europe/Berlin"}}, false,
			[]string{"php", "set", "date.timezone=Europe/Berlin", "display_errors=Off", "upload_max_filesize=128M", "--php", "8.3"}},
		{ToolRunArgs{Tool: ToolPHPShow}, false, []string{"php", "show"}},
		{ToolRunArgs{Tool: ToolTuneShow}, false, []string{"tune", "--show"}},
		{ToolRunArgs{Tool: ToolStatus}, false, []string{"status"}},
		{ToolRunArgs{Tool: ToolVerify}, false, []string{"verify"}},
		{ToolRunArgs{Tool: ToolVersions}, false, []string{"versions"}},
	}
	for _, c := range cases {
		f := newToolFix(t, nil)
		if c.vhost {
			f.vhost(c.a.Domain)
		}
		st := f.wait(t, f.run(t, c.a, ""))
		if st.State != ToolOK || st.ExitCode != 0 {
			t.Fatalf("%s: %+v", c.a.Tool, st)
		}
		if want := append([]string{"/opt/meow-lemp/meow"}, c.argv...); !reflect.DeepEqual(f.x.argv, want) {
			t.Errorf("%s argv %v want %v", c.a.Tool, f.x.argv, want)
		}
		if c.a.Tool == ToolPMARemove != slicesHas(f.x.env, "MEOW_REMOVE=y") {
			t.Errorf("%s env %v", c.a.Tool, f.x.env)
		}
		for _, e := range f.x.env {
			if !strings.HasPrefix(e, "MEOW_") && !strings.HasPrefix(e, "PATH=") && !strings.HasPrefix(e, "HOME=") && !strings.HasPrefix(e, "LC_ALL=") && !strings.HasPrefix(e, "NO_COLOR=") {
				t.Errorf("unexpected env %q", e)
			}
		}
		if !slicesHas(f.x.env, "MEOW_YES=1") || !slicesHas(f.x.env, "HOME=/root") {
			t.Errorf("env %v", f.x.env)
		}
	}
}

func slicesHas(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func TestToolsValidation(t *testing.T) {
	f := newToolFix(t, nil)
	f.vhost("have.example.com")
	long := strings.Repeat("a", 129)
	bad := []ToolRunArgs{
		{Tool: "rm"},
		{Tool: ToolWPInstall},                                          // domain missing
		{Tool: ToolWPInstall, Domain: "Bad.com"},                       // not lowercase
		{Tool: ToolWPInstall, Domain: "a.example.com; id"},             // injection
		{Tool: ToolWPInstall, Domain: "a.example.com", PHP: "7.4"},     // not installed
		{Tool: ToolWPInstall, Domain: "a.example.com", PHP: "8.3 --x"}, // injection
		{Tool: ToolWPInstall, Domain: "a.example.com", DB: true},       // not a wp flag
		{Tool: ToolWPInstall, Domain: "a.example.com", Settings: map[string]string{"memory_limit": "1M"}},
		{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "a b"}},
		{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Email: "nope"}},
		{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Password: "short"}},
		{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Password: long}},
		{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Title: "x\ny"}},
		{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{}},
		{Tool: ToolPMAInstall, Domain: "a.example.com"},
		{Tool: ToolPMAInstall, PHP: "8.3"},
		{Tool: ToolStatus, PMA: true},
		{Tool: ToolPMAAttach},
		{Tool: ToolPHPSet},
		{Tool: ToolPHPSet, Settings: map[string]string{}},
		{Tool: ToolPHPSet, Settings: map[string]string{"disable_functions": ""}},
		{Tool: ToolPHPSet, Settings: map[string]string{"memory_limit": "128"}},
		{Tool: ToolPHPSet, Settings: map[string]string{"memory_limit": "128M\n"}},
		{Tool: ToolPHPSet, Settings: map[string]string{"display_errors": "on"}},
		{Tool: ToolPHPSet, Settings: map[string]string{"max_input_vars": "-1"}},
		{Tool: ToolPHPSet, Settings: map[string]string{"date.timezone": "Europe/../x y"}},
		{Tool: ToolPHPSet, Settings: map[string]string{"error_reporting": "E_ALL; rm"}},
		{Tool: ToolPHPSet, Settings: map[string]string{"memory_limit": "128M"}, PHP: "5.6"},
	}
	for _, a := range bad {
		if r := do(f.s, ActionToolsRun, a); r.OK || r.Error == nil || r.Error.Code != CodeInvalidArgs {
			t.Errorf("%+v: %+v", a, r)
		}
	}
	// field names, never values, in messages
	r := do(f.s, ActionToolsRun, ToolRunArgs{Tool: ToolWPInstall, Domain: "a.example.com", Admin: &WPAdmin{User: "admin", Password: "short"}})
	if strings.Contains(r.Error.Message, "short") || !strings.HasPrefix(r.Error.Message, "admin.password: ") {
		t.Fatalf("message %q", r.Error.Message)
	}
	// good values
	for _, kv := range [][2]string{{"error_reporting", "E_ALL & ~E_NOTICE"}, {"error_reporting", "32767"}, {"date.timezone", "UTC"}, {"date.timezone", "America/Argentina/Buenos_Aires"}, {"post_max_size", "1G"}, {"opcache.enable", "On"}} {
		if !site.ValidSetting(kv[0], kv[1]) {
			t.Errorf("%v rejected", kv)
		}
	}
	if len(f.x.calls) != 0 || f.x.argv != nil {
		t.Fatal("nothing may have run")
	}
	// unknown fields and trailing data are refused by the strict decoder
	if r := f.s.Handle(context.Background(), Request{Action: ActionToolsRun, Args: json.RawMessage(`{"tool":"status","argv":["x"]}`)}); r.OK {
		t.Fatal("unknown field accepted")
	}
}

func TestToolsVhostRules(t *testing.T) {
	f := newToolFix(t, nil)
	f.vhost("have.example.com")
	// meow wp install / laravel new create the vhost: it must not exist yet
	f.run(t, ToolRunArgs{Tool: ToolWPInstall, Domain: "have.example.com"}, CodeConflict)
	f.run(t, ToolRunArgs{Tool: ToolLaravelNew, Domain: "have.example.com"}, CodeConflict)
	// pma attach edits an existing vhost: it must exist
	f.run(t, ToolRunArgs{Tool: ToolPMAAttach, Domain: "none.example.com"}, CodeInvalidArgs)
	f.wait(t, f.run(t, ToolRunArgs{Tool: ToolPMAAttach, Domain: "have.example.com"}, ""))
}

func TestToolsDisabled(t *testing.T) {
	f := newToolFix(t, func(c *Config) { c.MeowBin = "" })
	f.run(t, ToolRunArgs{Tool: ToolStatus}, CodeInvalidArgs)
	g := newToolFix(t, func(c *Config) { c.Exec = &fakeExec{} }) // no ToolExecutor
	g.run(t, ToolRunArgs{Tool: ToolStatus}, CodeInvalidArgs)
	if _, err := New(Config{MeowBin: "meow", Exec: &fakeExec{}}); err == nil {
		t.Fatal("relative MeowBin accepted")
	}
}

func TestToolsOutputOffsetAndStates(t *testing.T) {
	f := newToolFix(t, nil)
	f.x.lines = []string{"one", "\x1b[32mtwo\x1b[0m", "  ", "three\t"}
	f.x.block = make(chan struct{})
	job := f.run(t, ToolRunArgs{Tool: ToolStatus}, "")
	var st ToolStatusResult
	for i := 0; i < 200 && !strings.Contains(st.Output, "three"); i++ {
		time.Sleep(5 * time.Millisecond)
		st = f.status(t, job, 0)
	}
	if st.State != ToolRunning || st.ExitCode != -1 || st.Output != "one\ntwo\nthree\n" || st.NextOffset != 14 || st.Truncated {
		t.Fatalf("%+v", st)
	}
	if again := f.status(t, job, st.NextOffset); again.Output != "" || again.Offset != 14 || again.NextOffset != 14 {
		t.Fatalf("incremental %+v", again)
	}
	if mid := f.status(t, job, 4); mid.Output != "two\nthree\n" || mid.Offset != 4 {
		t.Fatalf("mid %+v", mid)
	}
	if past := f.status(t, job, 9999); past.Output != "" || past.Offset != 14 {
		t.Fatalf("past %+v", past)
	}
	// single flight, even for a read-only tool
	f.run(t, ToolRunArgs{Tool: ToolVerify}, CodeBusy)
	close(f.x.block)
	done := f.wait(t, job)
	if done.State != ToolOK || done.ExitCode != 0 || done.FinishedAt == nil {
		t.Fatalf("%+v", done)
	}
	// list: newest first, and a second job may start now
	j2 := f.run(t, ToolRunArgs{Tool: ToolVerify}, "")
	f.wait(t, j2)
	r := do(f.s, ActionToolsList, struct{}{})
	wantCode(t, r, "")
	var l ToolListResult
	json.Unmarshal(r.Data, &l)
	if len(l.Jobs) != 2 || l.Jobs[0].ID != j2 || l.Jobs[0].Tool != ToolVerify || l.Jobs[1].ID != job {
		t.Fatalf("%+v", l)
	}
	if r := do(f.s, ActionToolsStatus, ToolStatusArgs{Job: "0123456789abcdef"}); r.Error == nil || r.Error.Code != CodeNotFound {
		t.Fatal(r)
	}
	if r := do(f.s, ActionToolsStatus, ToolStatusArgs{Job: "../x"}); r.Error == nil || r.Error.Code != CodeInvalidArgs {
		t.Fatal(r)
	}
}

func TestToolsFailedAndTimeout(t *testing.T) {
	f := newToolFix(t, nil)
	f.x.code, f.x.err = 3, os.ErrInvalid
	f.x.lines = []string{"x Failed: something"}
	st := f.wait(t, f.run(t, ToolRunArgs{Tool: ToolVerify}, ""))
	if st.State != ToolFailed || st.ExitCode != 3 || !strings.Contains(st.Output, "Failed") {
		t.Fatalf("%+v", st)
	}
	g := newToolFix(t, func(c *Config) { c.ToolTimeout = 30 * time.Millisecond })
	g.x.block = make(chan struct{})
	if st := g.wait(t, g.run(t, ToolRunArgs{Tool: ToolVerify}, "")); st.State != ToolTimeout {
		t.Fatalf("%+v", st)
	}
}

func TestToolsCloseCancels(t *testing.T) {
	f := newToolFix(t, nil)
	f.x.block = make(chan struct{})
	job := f.run(t, ToolRunArgs{Tool: ToolVerify}, "")
	f.s.Close()
	if st := f.status(t, job, 0); st.State != ToolFailed {
		t.Fatalf("%+v", st)
	}
	f.run(t, ToolRunArgs{Tool: ToolVerify}, CodeBusy) // no new jobs after shutdown
}

func TestToolsOutputCap(t *testing.T) {
	f := newToolFix(t, nil)
	line := strings.Repeat("x", 99)
	for i := 0; i < 5000; i++ { // ~500 KiB
		f.x.lines = append(f.x.lines, line)
	}
	st := f.wait(t, f.run(t, ToolRunArgs{Tool: ToolVerify}, ""))
	if len(st.Output) > toolOutputCap*5/4 || len(st.Output) < toolOutputCap || st.NextOffset != 5000*100 {
		t.Fatalf("len %d next %d", len(st.Output), st.NextOffset)
	}
	if !strings.HasPrefix(st.Output, line) || st.Offset != st.NextOffset-int64(len(st.Output)) {
		t.Fatal("not cut at a line boundary")
	}
	// asking from the dropped start reports truncation
	job := st.ID
	if again := f.status(t, job, 0); !again.Truncated || again.Offset == 0 {
		t.Fatalf("%+v", again.Offset)
	}
}

func TestToolsSecretsMaskedAndSurfacedOnce(t *testing.T) {
	f := newToolFix(t, nil)
	os.WriteFile(f.creds, []byte("old_db_password=OLDOLDOLD\nother_secret=KEEPOUT\n"), 0o600)
	pw := "Sup3r-secret-pw"
	f.x.lines = []string{"creating admin with " + pw, "plain line"}
	// helper-side domain key: dots become underscores; "wp.example.com" -> wp_example_com
	a := ToolRunArgs{Tool: ToolWPInstall, Domain: "wp.example.com", Admin: &WPAdmin{User: "admin"}}
	f.x.after = func() {
		fh, _ := os.OpenFile(f.creds, os.O_APPEND|os.O_WRONLY, 0o600)
		defer fh.Close()
		fh.WriteString("wp_example_com_db_password=DBPASS1234\nwp_example_com_db_user=wpuser\nwp_example_com_db_name=wpdb\nwp_wp_example_com_admin_password=GENADMINPW1\nunrelated=NOPE\n")
	}
	st := f.wait(t, f.run(t, a, ""))
	got := map[string]string{}
	for _, s := range st.Secrets {
		got[s.Label] = s.Value
	}
	want := map[string]string{"Database name": "wpdb", "Database user": "wpuser", "Database password": "DBPASS1234", "WordPress admin password": "GENADMINPW1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("secrets %v", got)
	}
	if again := f.status(t, st.ID, 0); len(again.Secrets) != 0 {
		t.Fatalf("secrets handed out twice: %+v", again.Secrets)
	}
	if strings.Contains(st.Output, "OLDOLD") || strings.Contains(st.Output, "KEEPOUT") || strings.Contains(st.Output, "NOPE") {
		t.Fatal("other credentials leaked")
	}

	// password passed by the caller goes via env, never argv, and is masked in output
	g := newToolFix(t, nil)
	g.x.lines = []string{"creating admin with " + pw, "plain line"}
	st = g.wait(t, g.run(t, ToolRunArgs{Tool: ToolWPInstall, Domain: "wp.example.com",
		Admin: &WPAdmin{User: "admin", Email: "a@example.com", Password: pw, Title: "My Blog"}}, ""))
	for _, a := range g.x.argv {
		if strings.Contains(a, pw) || strings.Contains(a, "My Blog") {
			t.Fatalf("argv leaks: %v", g.x.argv)
		}
	}
	for _, e := range []string{"MEOW_WP_ADMIN_USER=admin", "MEOW_WP_ADMIN_EMAIL=a@example.com", "MEOW_WP_ADMIN_PASSWORD=" + pw, "MEOW_WP_TITLE=My Blog"} {
		if !slicesHas(g.x.env, e) {
			t.Errorf("env missing %s", e)
		}
	}
	if strings.Contains(st.Output, pw) || !strings.Contains(st.Output, "creating admin with "+strings.Repeat("*", len(pw))) {
		t.Fatalf("output %q", st.Output)
	}
	if len(st.Secrets) != 0 {
		t.Fatalf("caller-chosen password echoed back: %+v", st.Secrets)
	}
}

func TestToolsCredsIgnoredWhenUnsafeOrFailed(t *testing.T) {
	f := newToolFix(t, nil)
	f.x.after = func() {
		os.WriteFile(f.creds, []byte("pma_htpasswd_user=pma\npma_htpasswd_password=PMAPASS99\n"), 0o644)
	}
	if st := f.wait(t, f.run(t, ToolRunArgs{Tool: ToolPMAInstall}, "")); len(st.Secrets) != 0 {
		t.Fatalf("group/world readable file used: %+v", st.Secrets)
	}
	g := newToolFix(t, nil)
	g.x.after = func() {
		os.WriteFile(g.creds, []byte("pma_htpasswd_user=pma\npma_htpasswd_password=PMAPASS99\n"), 0o600)
	}
	st := g.wait(t, g.run(t, ToolRunArgs{Tool: ToolPMAInstall}, ""))
	if len(st.Secrets) != 2 {
		t.Fatalf("%+v", st.Secrets)
	}
	h := newToolFix(t, nil)
	h.x.code, h.x.err = 1, os.ErrInvalid
	h.x.after = func() { os.WriteFile(h.creds, []byte("pma_htpasswd_password=PMAPASS99\n"), 0o600) }
	if st := h.wait(t, h.run(t, ToolRunArgs{Tool: ToolPMAInstall}, "")); st.State != ToolFailed || len(st.Secrets) != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestOSExecutorRunTool(t *testing.T) {
	var lines []string
	code, err := OSExecutor{}.RunTool(context.Background(), []string{"PATH=/usr/bin:/bin", "FOO=bar"}, func(l string) { lines = append(lines, l) },
		"/bin/sh", "-c", `printf 'a\r50%%\rdone\nb\n'; echo "err $FOO $HOME" >&2; exit 3`)
	if code != 3 || err == nil {
		t.Fatalf("code %d err %v", code, err)
	}
	if want := []string{"a", "50%", "done", "b", "err bar "}; !reflect.DeepEqual(lines, want) {
		t.Fatalf("%q", lines)
	}
	// cancelling kills the whole process group, including grandchildren
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	code, err = OSExecutor{}.RunTool(ctx, []string{"PATH=/usr/bin:/bin"}, func(string) {}, "/bin/sh", "-c", "sleep 30 & sleep 30; wait")
	if err == nil || code == 0 || time.Since(start) > 10*time.Second {
		t.Fatalf("code %d err %v after %v", code, err, time.Since(start))
	}
}
