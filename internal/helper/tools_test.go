package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"meow/internal/core/secrets"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

// toolRunnerFake fakes ToolRunner: it records the ToolRunArgs and Getenv values,
// writes lines to out, and can block.
type toolRunnerFake struct {
	mu    sync.Mutex
	calls []ToolRunArgs
	env   map[string]string
	lines []string
	err   error
	block chan struct{} // if set, wait for close or ctx
	after func()        // runs before returning (writes creds)
}

func (x *toolRunnerFake) run(ctx context.Context, a ToolRunArgs, getenv func(string) string, out io.Writer) error {
	x.mu.Lock()
	x.calls = append(x.calls, a)
	x.env = map[string]string{
		"MEOW_YES":               getenv("MEOW_YES"),
		"MEOW_REMOVE":            getenv("MEOW_REMOVE"),
		"MEOW_WP_ADMIN_USER":     getenv("MEOW_WP_ADMIN_USER"),
		"MEOW_WP_ADMIN_EMAIL":    getenv("MEOW_WP_ADMIN_EMAIL"),
		"MEOW_WP_ADMIN_PASSWORD": getenv("MEOW_WP_ADMIN_PASSWORD"),
		"MEOW_WP_TITLE":          getenv("MEOW_WP_TITLE"),
	}
	x.mu.Unlock()
	for _, l := range x.lines {
		fmt.Fprintln(out, l)
	}
	if x.block != nil {
		select {
		case <-x.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if x.after != nil {
		x.after()
	}
	return x.err
}

type toolFix struct {
	s     *Server
	x     *toolRunnerFake
	exec  *fakeExec
	nginx string
	store *secrets.Store
}

func newToolFix(t *testing.T, mod func(*Config)) *toolFix {
	t.Helper()
	base := t.TempDir()
	store := &secrets.Store{
		Path:   filepath.Join(base, "credentials.enc"),
		Sealer: &secrets.Sealer{Path: filepath.Join(base, "credentials.key")},
	}
	f := &toolFix{
		x:     &toolRunnerFake{},
		exec:  &fakeExec{out: map[string][]byte{}, fail: map[string]error{}},
		nginx: filepath.Join(base, "conf.d"),
		store: store,
	}
	os.MkdirAll(f.nginx, 0o755)
	cfg := Config{
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		NginxDir:    f.nginx,
		CredsStore:  store,
		PHP:         []state.PHP{{Ver: "8.3"}, {Ver: "8.2"}},
		DB:          state.DB{Engine: "mariadb", Service: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"},
		OwnedFile:   filepath.Join(base, "owned.json"),
		Exec:        f.exec,
		ToolRunner:  f.x.run,
		ToolTimeout: 5 * time.Second,
	}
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

func TestToolsDispatchAndEnv(t *testing.T) {
	cases := []struct {
		a     ToolRunArgs
		vhost bool
	}{
		{ToolRunArgs{Tool: ToolWPInstall, Domain: "wp.example.com", PHP: "8.2", PMA: true}, false},
		{ToolRunArgs{Tool: ToolLaravelNew, Domain: "app.example.com", DB: true}, false},
		{ToolRunArgs{Tool: ToolPMAInstall}, false},
		{ToolRunArgs{Tool: ToolPMARemove}, false},
		{ToolRunArgs{Tool: ToolPMAAttach, Domain: "a.example.com"}, true},
		{ToolRunArgs{Tool: ToolComposerInstall}, false},
		{ToolRunArgs{Tool: ToolPHPSet, PHP: "8.3", Settings: map[string]string{"upload_max_filesize": "128M", "display_errors": "Off", "date.timezone": "Europe/Berlin"}}, false},
		{ToolRunArgs{Tool: ToolPHPShow}, false},
		{ToolRunArgs{Tool: ToolTuneShow}, false},
		{ToolRunArgs{Tool: ToolStatus}, false},
		{ToolRunArgs{Tool: ToolVerify}, false},
		{ToolRunArgs{Tool: ToolVersions}, false},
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
		if len(f.x.calls) != 1 || !reflect.DeepEqual(f.x.calls[0], c.a) {
			t.Errorf("%s calls %+v want %+v", c.a.Tool, f.x.calls, c.a)
		}
		if f.x.env["MEOW_YES"] != "1" {
			t.Errorf("%s MEOW_YES=%q", c.a.Tool, f.x.env["MEOW_YES"])
		}
		if (c.a.Tool == ToolPMARemove) != (f.x.env["MEOW_REMOVE"] == "y") {
			t.Errorf("%s MEOW_REMOVE=%q", c.a.Tool, f.x.env["MEOW_REMOVE"])
		}
	}
}

func TestToolsDirectCoreExecution(t *testing.T) {
	root := t.TempDir()
	envDir := filepath.Join(root, "etc/lemp")
	if err := os.MkdirAll(envDir, 0o755); err != nil {
		t.Fatal(err)
	}
	envJSON := `{"os":"ubuntu","family":"debian","version":"24.04","web_user":"www-data","nginx_conf_dir":"/etc/nginx","sites_root":"/var/www","php":[{"ver":"8.3","ini_dir":"/etc/php/8.3/fpm/conf.d","pool_dir":"/etc/php/8.3/fpm/pool.d","sock_dir":"/run/php","fpm_service":"php8.3-fpm"}]}`
	if err := os.WriteFile(filepath.Join(envDir, "env.json"), []byte(envJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newToolFix(t, func(c *Config) {
		c.Root = root
		c.ToolRunner = nil // exercise real runCoreTool
		c.CoreRunner = &sys.Fake{}
	})
	st := f.wait(t, f.run(t, ToolRunArgs{Tool: ToolTuneShow}, ""))
	if st.State != ToolOK || st.ExitCode != 0 || !strings.Contains(st.Output, "PHP-FPM") {
		t.Fatalf("tune_show: %+v", st)
	}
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
	if len(f.x.calls) != 0 {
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
	// wp_install / laravel_new create the vhost: it must not exist yet
	f.run(t, ToolRunArgs{Tool: ToolWPInstall, Domain: "have.example.com"}, CodeConflict)
	f.run(t, ToolRunArgs{Tool: ToolLaravelNew, Domain: "have.example.com"}, CodeConflict)
	// pma_attach edits an existing vhost: it must exist
	f.run(t, ToolRunArgs{Tool: ToolPMAAttach, Domain: "none.example.com"}, CodeInvalidArgs)
	f.wait(t, f.run(t, ToolRunArgs{Tool: ToolPMAAttach, Domain: "have.example.com"}, ""))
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
	f.x.err = &sys.ExitError{Cmd: sys.Cmd{Name: "verify"}, Code: 3}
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
	_ = f.store.Set("old_db_password", "OLDOLDOLD")
	_ = f.store.Set("other_secret", "KEEPOUT")
	pw := "Sup3r-secret-pw"
	f.x.lines = []string{"creating admin with " + pw, "plain line"}
	a := ToolRunArgs{Tool: ToolWPInstall, Domain: "wp.example.com", Admin: &WPAdmin{User: "admin"}}
	f.x.after = func() {
		_ = f.store.Set("wp_example_com_db_password", "DBPASS1234")
		_ = f.store.Set("wp_example_com_db_user", "wpuser")
		_ = f.store.Set("wp_example_com_db_name", "wpdb")
		_ = f.store.Set("wp_wp_example_com_admin_password", "GENADMINPW1")
		_ = f.store.Set("unrelated", "NOPE")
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

	// password passed by the caller goes via Getenv, and is masked in output
	g := newToolFix(t, nil)
	g.x.lines = []string{"creating admin with " + pw, "plain line"}
	st = g.wait(t, g.run(t, ToolRunArgs{Tool: ToolWPInstall, Domain: "wp.example.com",
		Admin: &WPAdmin{User: "admin", Email: "a@example.com", Password: pw, Title: "My Blog"}}, ""))
	for k, v := range map[string]string{
		"MEOW_WP_ADMIN_USER":     "admin",
		"MEOW_WP_ADMIN_EMAIL":    "a@example.com",
		"MEOW_WP_ADMIN_PASSWORD": pw,
		"MEOW_WP_TITLE":          "My Blog",
	} {
		if g.x.env[k] != v {
			t.Errorf("env[%s]=%q want %q", k, g.x.env[k], v)
		}
	}
	if strings.Contains(st.Output, pw) || !strings.Contains(st.Output, "creating admin with "+strings.Repeat("*", len(pw))) {
		t.Fatalf("output %q", st.Output)
	}
	if len(st.Secrets) != 0 {
		t.Fatalf("caller-chosen password echoed back: %+v", st.Secrets)
	}
}

func TestToolsCredsIgnoredWhenUnchangedOrFailed(t *testing.T) {
	// Pre-existing unchanged credentials are not re-surfaced.
	f := newToolFix(t, nil)
	_ = f.store.Set("pma_htpasswd_user", "pma")
	_ = f.store.Set("pma_htpasswd_password", "PMAPASS99")
	if st := f.wait(t, f.run(t, ToolRunArgs{Tool: ToolPMAInstall}, "")); len(st.Secrets) != 0 {
		t.Fatalf("unchanged creds surfaced: %+v", st.Secrets)
	}

	// Newly written credentials are surfaced once.
	g := newToolFix(t, nil)
	g.x.after = func() {
		_ = g.store.Set("pma_htpasswd_user", "pma")
		_ = g.store.Set("pma_htpasswd_password", "PMAPASS99")
	}
	st := g.wait(t, g.run(t, ToolRunArgs{Tool: ToolPMAInstall}, ""))
	if len(st.Secrets) != 2 {
		t.Fatalf("%+v", st.Secrets)
	}

	// Failed job never surfaces credentials.
	h := newToolFix(t, nil)
	h.x.err = os.ErrInvalid
	h.x.after = func() { _ = h.store.Set("pma_htpasswd_password", "PMAPASS99") }
	if st := h.wait(t, h.run(t, ToolRunArgs{Tool: ToolPMAInstall}, "")); st.State != ToolFailed || len(st.Secrets) != 0 {
		t.Fatalf("%+v", st)
	}
}
