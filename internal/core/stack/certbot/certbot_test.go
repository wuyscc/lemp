package certbot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type fakeDistro struct {
	installed bool
	installFn func(ctx context.Context) error
	timer     string
}

func (f *fakeDistro) CertbotInstall(ctx context.Context) error {
	f.installed = true
	if f.installFn != nil {
		return f.installFn(ctx)
	}
	return nil
}

func (f *fakeDistro) CertbotTimer() string { return f.timer }

type fakeHTTP struct {
	resp map[string]string
}

func (f fakeHTTP) Do(req *http.Request) (*http.Response, error) {
	body, ok := f.resp[req.URL.String()]
	if !ok {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("")),
		}, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

type testEnv struct {
	root   string
	runner *sys.Fake
	out    *bytes.Buffer
	errOut *bytes.Buffer
	ui     *ui.UI
	distro *fakeDistro
	mgr    *Manager
}

func newTestEnv(t *testing.T, dryRun bool, envMap map[string]string) *testEnv {
	t.Helper()
	root := t.TempDir()
	r := sys.NewFake()
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	u := ui.New(ui.Options{
		Out:    out,
		Err:    errOut,
		DryRun: dryRun,
		Runner: r,
	})
	d := &fakeDistro{timer: "certbot.timer"}
	layout := nginx.At(root)
	if err := os.MkdirAll(layout.VhostDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if envMap == nil {
		envMap = map[string]string{}
	}
	p := &ui.Prompter{
		UI:     u,
		Getenv: func(k string) string { return envMap[k] },
	}
	mgr := &Manager{
		Runner:   r,
		UI:       u,
		Prompter: p,
		HTTP: fakeHTTP{resp: map[string]string{
			"https://api.ipify.org":  "1.2.3.4\n",
			"https://api6.ipify.org": "2001:db8::1\n",
		}},
		LookupHost: func(_ context.Context, host string) ([]string, error) {
			return []string{"1.2.3.4", "2001:db8::1"}, nil
		},
		LookPath: func(string) (string, error) { return "/usr/bin/certbot", nil },
		Distro:   d,
		Layout:   layout,
		State:    state.Store{Root: root},
		Svc:      svc.Manager{UI: u, Runner: r},
		Email:    "admin@example.com",
		Root:     root,
	}
	return &testEnv{root: root, runner: r, out: out, errOut: errOut, ui: u, distro: d, mgr: mgr}
}

func writeVhost(t *testing.T, layout nginx.Layout, domain string) {
	t.Helper()
	if err := os.WriteFile(layout.Vhost(domain), []byte("server {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSSLValidation(t *testing.T) {
	e := newTestEnv(t, false, nil)
	ctx := context.Background()

	if err := e.mgr.SSL(ctx, Options{Domain: "bad_domain"}); err == nil {
		t.Fatal("expected error for invalid domain")
	}
	if err := e.mgr.SSL(ctx, Options{Domain: "example.com"}); err == nil {
		t.Fatal("expected error when vhost is missing")
	}
}

func TestSSLSuccessAndHook(t *testing.T) {
	e := newTestEnv(t, false, map[string]string{"MEOW_SSL_EMAIL": "a@example.com"})
	writeVhost(t, e.mgr.Layout, "example.com")
	e.mgr.Email = ""
	e.mgr.Staging = true
	e.mgr.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	e.runner.On("certbot --nginx -d example.com -d www.example.com --redirect --non-interactive --agree-tos -m a@example.com --staging", sys.Result{}, nil)
	e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
	e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, nil)

	if err := e.mgr.SSL(context.Background(), Options{Domain: "Example.COM", WWW: new(true)}); err != nil {
		t.Fatalf("SSL failed: %v", err)
	}
	if !e.distro.installed {
		t.Fatal("expected CertbotInstall to be called when certbot is not on PATH")
	}
	hook := filepath.Join(e.root, defaultHookPath)
	b, err := os.ReadFile(hook)
	if err != nil {
		t.Fatalf("read hook: %v", err)
	}
	if string(b) != string(ReloadHook(hostlock.Path(e.root, "config"))) {
		t.Fatalf("hook content = %q", string(b))
	}
	st, err := os.Stat(hook)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("hook mode = %o, want 755", st.Mode().Perm())
	}
	if got := e.mgr.State.Get("acme_email"); got != "a@example.com" {
		t.Fatalf("state acme_email = %q, want a@example.com", got)
	}
}

func TestSSLDNSCheckMismatchAbortAndContinue(t *testing.T) {
	t.Run("abort on mismatch", func(t *testing.T) {
		e := newTestEnv(t, false, map[string]string{
			"MEOW_SSL_EMAIL":    "a@example.com",
			"MEOW_SSL_CONTINUE": "n",
		})
		writeVhost(t, e.mgr.Layout, "example.com")
		e.mgr.LookupHost = func(context.Context, string) ([]string, error) {
			return []string{"9.9.9.9"}, nil
		}
		err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"})
		if err == nil {
			t.Fatal("expected DNS mismatch abort error")
		}
		if len(e.runner.Calls()) != 0 {
			t.Fatalf("expected no commands run on abort, got %v", e.runner.Lines())
		}
	})

	t.Run("warn and continue when Yes=true", func(t *testing.T) {
		e := newTestEnv(t, false, map[string]string{
			"MEOW_SSL_EMAIL": "a@example.com",
		})
		writeVhost(t, e.mgr.Layout, "example.com")
		e.mgr.Yes = true
		e.mgr.LookupHost = func(context.Context, string) ([]string, error) {
			return nil, nil
		}
		e.runner.On("certbot --nginx -d example.com --redirect --non-interactive --agree-tos -m a@example.com", sys.Result{}, nil)
		e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
		e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, errors.New("disabled"))

		if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err != nil {
			t.Fatalf("expected continue with Yes=true, got: %v", err)
		}
		if !strings.Contains(e.errOut.String(), "does not resolve yet") {
			t.Fatalf("expected DNS warning in stderr, got %q", e.errOut.String())
		}
		if !strings.Contains(e.errOut.String(), "Could not enable certbot.timer") {
			t.Fatalf("expected timer warning in stderr, got %q", e.errOut.String())
		}
	})
}

func TestSSLDryRun(t *testing.T) {
	e := newTestEnv(t, true, nil)
	writeVhost(t, e.mgr.Layout, "example.com")
	e.mgr.Email = ""
	e.mgr.LookPath = func(string) (string, error) { return "", errors.New("missing") }

	if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err != nil {
		t.Fatalf("dry-run SSL failed: %v", err)
	}
	if e.distro.installed {
		t.Fatal("dry-run must not install certbot")
	}
	if len(e.runner.Calls()) != 0 {
		t.Fatalf("dry-run must not run commands, got %v", e.runner.Lines())
	}
	if _, err := os.Stat(filepath.Join(e.root, defaultHookPath)); !os.IsNotExist(err) {
		t.Fatal("dry-run must not write hook")
	}
	if e.mgr.State.Get("acme_email") != "" {
		t.Fatal("dry-run must not write state")
	}
}

func TestCheckDNSBeforeVhostExists(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		addresses                   []string
		lookupErr                   error
		wantProblem, wantUnverified string
	}{
		{name: "matched A and AAAA", addresses: []string{"1.2.3.4", "2001:db8::1"}},
		{name: "second A record differs", addresses: []string{"1.2.3.4", "1.2.3.5"}, wantProblem: "A record is 1.2.3.5"},
		{name: "AAAA differs", addresses: []string{"2001:db8::2"}, wantProblem: "AAAA record is 2001:db8::2"},
		{name: "missing DNS", lookupErr: &net.DNSError{IsNotFound: true}, wantProblem: "does not resolve yet"},
		{name: "resolver unavailable", lookupErr: context.DeadlineExceeded, wantUnverified: "DNS lookup failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, false, nil)
			e.mgr.LookupHost = func(context.Context, string) ([]string, error) { return tc.addresses, tc.lookupErr }
			got := e.mgr.CheckDNS(context.Background(), "panel.example.com")
			for _, check := range []struct {
				values []string
				want   string
			}{
				{got.Problems, tc.wantProblem}, {got.Unverified, tc.wantUnverified},
			} {
				actual := strings.Join(check.values, ", ")
				if (check.want == "" && actual != "") || !strings.Contains(actual, check.want) {
					t.Fatalf("DNS result %q, want %q", actual, check.want)
				}
			}
			if len(e.runner.Calls()) != 0 {
				t.Fatal("DNS preflight ran a host command")
			}
		})
	}
}

func TestSSLReportsStateFailureAfterCertificateInstallation(t *testing.T) {
	e := newTestEnv(t, false, map[string]string{"MEOW_SSL_EMAIL": "a@example.com"})
	writeVhost(t, e.mgr.Layout, "example.com")
	if err := os.MkdirAll(e.mgr.State.File(), 0o755); err != nil {
		t.Fatal(err)
	}
	e.runner.On("certbot --nginx -d example.com --redirect --non-interactive --agree-tos -m a@example.com", sys.Result{}, nil)

	err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"})
	var setupErr *PostIssuanceError
	if !errors.As(err, &setupErr) || !strings.Contains(err.Error(), "saving ACME contact") {
		t.Fatalf("expected post-issuance ACME contact error, got %v", err)
	}
}

// lockProbe answers certbot by checking which locks are held while it runs.
type lockProbe struct {
	*sys.Fake
	root           string
	configBusy     bool
	siteBusy       bool
	ranCertbot     bool
	installedFirst bool
	distro         *fakeDistro
}

func (p *lockProbe) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if c.Name == "certbot" {
		p.ranCertbot = true
		p.installedFirst = p.distro.installed
		_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(p.root), hostlock.Options{})
		p.configBusy = errors.Is(err, hostlock.ErrBusy)
		if err == nil {
			release()
		}
		site := hostlock.Spec{Path: filepath.Join(p.root, "var/lib/lemp/site-locks/example.com"), Label: "the site", Rank: hostlock.RankSite}
		_, release, err = hostlock.Acquire(context.Background(), site, hostlock.Options{})
		p.siteBusy = errors.Is(err, hostlock.ErrBusy)
		if err == nil {
			release()
		}
	}
	return p.Fake.Run(ctx, c)
}

func TestSSLRunsCertbotUnderTheSiteAndConfigLocks(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeVhost(t, e.mgr.Layout, "example.com")
	e.mgr.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	probe := &lockProbe{Fake: e.runner, root: e.root, distro: e.distro}
	e.mgr.UI = ui.New(ui.Options{Out: e.out, Err: e.errOut, Runner: probe})
	e.mgr.Runner = probe

	if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com", Email: "a@example.com"}); err != nil {
		t.Fatalf("SSL: %v", err)
	}
	if !probe.ranCertbot || !probe.configBusy || !probe.siteBusy {
		t.Fatalf("certbot ran=%v with config held=%v and site held=%v", probe.ranCertbot, probe.configBusy, probe.siteBusy)
	}
	if !probe.installedFirst {
		t.Fatal("certbot was installed while the configuration lock was held")
	}
	_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(e.root), hostlock.Options{})
	if err != nil {
		t.Fatalf("config lock after SSL: %v", err)
	}
	release()
}

func TestSSLWaitsForTheConfigLockAndNamesItsHolder(t *testing.T) {
	e := newTestEnv(t, false, nil)
	writeVhost(t, e.mgr.Layout, "example.com")
	_, release, err := hostlock.Acquire(hostlock.WithOp(context.Background(), "meow site add other.com"), hostlock.Config(e.root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	old := configWait
	configWait = 100 * time.Millisecond
	t.Cleanup(func() { configWait = old })

	err = e.mgr.SSL(context.Background(), Options{Domain: "example.com", Email: "a@example.com"})
	if !errors.Is(err, hostlock.ErrBusy) || !strings.Contains(err.Error(), `"meow site add other.com"`) {
		t.Fatalf("SSL error = %v, want busy naming the holder", err)
	}
	for _, c := range e.runner.Lines() {
		if strings.HasPrefix(c, "certbot") {
			t.Fatalf("certbot ran without the lock: %v", e.runner.Lines())
		}
	}
}

// runHook runs the reload hook with PATH limited to stubs that log their argv.
// flock is the body of the flock stub ("" for none) and systemctl the exit
// status of the systemctl stub. It returns the log and the hook's exit status.
func runHook(t *testing.T, lock, flock string, systemctl int) (string, int) {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "log")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("systemctl", `echo "systemctl $*" >>`+shellQuote(logPath)+"\nexit "+strconv.Itoa(systemctl)+"\n")
	if flock != "" {
		stub("flock", `echo "flock $*" >>`+shellQuote(logPath)+"\n"+flock)
	}
	hook := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hook, ReloadHook(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", hook)
	cmd.Env = []string{"PATH=" + dir}
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("hook: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(logPath)
	return string(b), code
}

// lockDir returns a config lock path whose directory exists.
func lockDir(t *testing.T) string {
	t.Helper()
	lock := hostlock.Path(t.TempDir(), "config")
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatal(err)
	}
	return lock
}

// flockRuns is a flock stub that drops "-E 75 -w 120 <lock>" and runs the command.
const flockRuns = "shift 5\nexec \"$@\"\n"

func TestReloadHookReloadsUnderTheConfigLock(t *testing.T) {
	lock := lockDir(t)
	got, code := runHook(t, lock, flockRuns, 0)
	want := "flock -E 75 -w 120 " + lock + " systemctl reload nginx\nsystemctl reload nginx\n"
	if got != want || code != 0 {
		t.Fatalf("hook ran (exit %d):\n%s\nwant:\n%s", code, got, want)
	}
}

func TestReloadHookFailedReloadUnderTheLockDoesNotRetryUnlocked(t *testing.T) {
	lock := lockDir(t)
	got, code := runHook(t, lock, flockRuns, 1)
	want := "flock -E 75 -w 120 " + lock + " systemctl reload nginx\nsystemctl reload nginx\n"
	if got != want || code != 1 {
		t.Fatalf("hook ran (exit %d, want 1):\n%s\nwant:\n%s", code, got, want)
	}
}

func TestReloadHookReloadsAnywayWhenTheLockTimesOut(t *testing.T) {
	lock := lockDir(t)
	got, code := runHook(t, lock, "exit 75\n", 0)
	want := "flock -E 75 -w 120 " + lock + " systemctl reload nginx\nsystemctl reload nginx\n"
	if got != want || code != 0 {
		t.Fatalf("hook ran (exit %d):\n%s\nwant:\n%s", code, got, want)
	}
}

func TestReloadHookWithoutFlockOrLockDirStillReloads(t *testing.T) {
	lock := hostlock.Path(t.TempDir(), "config") // its directory does not exist
	if got, code := runHook(t, lock, "exit 75\n", 0); got != "systemctl reload nginx\n" || code != 0 {
		t.Fatalf("without the lock dir the hook ran %q (exit %d)", got, code)
	}
	if got, code := runHook(t, lockDir(t), "", 0); got != "systemctl reload nginx\n" || code != 0 {
		t.Fatalf("without flock the hook ran %q (exit %d)", got, code)
	}
}

func TestSSLKeepsWWWWhenItsDNSLookupFails(t *testing.T) {
	e := newTestEnv(t, false, map[string]string{"MEOW_SSL_EMAIL": "a@example.com"})
	vhost := "server {\n    server_name example.com www.example.com;\n}\n"
	if err := os.WriteFile(e.mgr.Layout.Vhost("example.com"), []byte(vhost), 0o644); err != nil {
		t.Fatal(err)
	}
	e.mgr.LookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "www.example.com" {
			return nil, &net.DNSError{Err: "i/o timeout", Name: host, IsTimeout: true}
		}
		return []string{"1.2.3.4"}, nil
	}
	cmd := "certbot --nginx -d example.com -d www.example.com --redirect --non-interactive --agree-tos -m a@example.com"
	e.runner.On(cmd, sys.Result{}, nil)
	e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
	e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, nil)
	if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err != nil {
		t.Fatalf("SSL failed: %v", err)
	}
	if !slices.Contains(e.runner.Lines(), cmd) {
		t.Fatalf("certbot run %v, want %q", e.runner.Lines(), cmd)
	}
}

func TestSSLIncludesWWWWhenTheSiteNamesItAndItResolves(t *testing.T) {
	const vhostWithWWW = "server {\n    server_name example.com www.example.com;\n}\n"
	for _, tc := range []struct {
		name     string
		vhost    string
		resolves bool
		www      *bool
		want     string
	}{
		{"auto, named and resolves", vhostWithWWW, true, nil, " -d www.example.com"},
		{"auto, named but no record", vhostWithWWW, false, nil, ""},
		{"auto, not named", "server {\n    server_name example.com;\n}\n", true, nil, ""},
		{"--www=false", vhostWithWWW, true, new(false), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t, false, map[string]string{"MEOW_SSL_EMAIL": "a@example.com"})
			if err := os.WriteFile(e.mgr.Layout.Vhost("example.com"), []byte(tc.vhost), 0o644); err != nil {
				t.Fatal(err)
			}
			e.mgr.LookupHost = func(_ context.Context, host string) ([]string, error) {
				if host == "www.example.com" && !tc.resolves {
					return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
				}
				return []string{"1.2.3.4"}, nil
			}
			cmd := "certbot --nginx -d example.com" + tc.want + " --redirect --non-interactive --agree-tos -m a@example.com"
			e.runner.On(cmd, sys.Result{}, nil)
			e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
			e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, nil)
			if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com", WWW: tc.www}); err != nil {
				t.Fatalf("SSL failed: %v", err)
			}
			if !slices.Contains(e.runner.Lines(), cmd) {
				t.Fatalf("certbot run %v, want %q", e.runner.Lines(), cmd)
			}
			if warned := strings.Contains(e.errOut.String()+e.out.String(), "www.example.com does not resolve"); warned != (tc.name == "auto, named but no record") {
				t.Fatalf("warning shown %v: %s%s", warned, e.out, e.errOut)
			}
		})
	}
}

func TestSSLSavedEmailRequiresConfirmation(t *testing.T) {
	setup := func(t *testing.T) *testEnv {
		t.Helper()
		e := newTestEnv(t, false, nil)
		e.mgr.Email = ""
		writeVhost(t, e.mgr.Layout, "example.com")
		if err := e.mgr.State.Set("acme_email", "saved@example.com"); err != nil {
			t.Fatal(err)
		}
		return e
	}

	t.Run("non-interactive without --yes does not silently reuse", func(t *testing.T) {
		e := setup(t)
		e.mgr.Prompter = nil
		e.mgr.Yes = false
		if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err == nil {
			t.Fatal("expected error when no email or confirmation is given")
		}
		if len(e.runner.Calls()) != 0 {
			t.Fatalf("expected no commands run, got %v", e.runner.Lines())
		}
	})

	t.Run("unattended with --yes reuses saved email", func(t *testing.T) {
		e := setup(t)
		e.mgr.Prompter = nil
		e.mgr.Yes = true
		cmd := "certbot --nginx -d example.com --redirect --non-interactive --agree-tos -m saved@example.com"
		e.runner.On(cmd, sys.Result{}, nil)
		e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
		e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, nil)
		if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err != nil {
			t.Fatalf("SSL with Yes=true failed: %v", err)
		}
	})

	t.Run("interactive accepts saved email on Enter", func(t *testing.T) {
		e := setup(t)
		e.mgr.Prompter = &ui.Prompter{UI: e.ui, In: strings.NewReader("\n"), Getenv: func(string) string { return "" }}
		cmd := "certbot --nginx -d example.com --redirect --non-interactive --agree-tos -m saved@example.com"
		e.runner.On(cmd, sys.Result{}, nil)
		e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
		e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, nil)
		if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err != nil {
			t.Fatalf("interactive SSL failed: %v", err)
		}
		if !strings.Contains(e.out.String(), "[saved@example.com]") {
			t.Fatalf("prompt did not show saved email default: %q", e.out.String())
		}
	})

	t.Run("interactive overrides saved email", func(t *testing.T) {
		e := setup(t)
		e.mgr.Prompter = &ui.Prompter{UI: e.ui, In: strings.NewReader("other@example.com\n"), Getenv: func(string) string { return "" }}
		cmd := "certbot --nginx -d example.com --redirect --non-interactive --agree-tos -m other@example.com"
		e.runner.On(cmd, sys.Result{}, nil)
		e.runner.On("systemctl enable --now certbot.timer", sys.Result{}, nil)
		e.runner.On("systemctl is-enabled --quiet certbot.timer", sys.Result{}, nil)
		if err := e.mgr.SSL(context.Background(), Options{Domain: "example.com"}); err != nil {
			t.Fatalf("interactive override SSL failed: %v", err)
		}
	})
}
