package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/hostlock"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

func run(args ...string) (int, string, string) {
	return runWith(Host{}, args...)
}

func runWith(h Host, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := RunWith(args, &out, &errb, h)
	return code, out.String(), errb.String()
}

type fakeRunner struct {
	calls []sys.Cmd
	fn    func(c sys.Cmd) (sys.Result, error)
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	f.calls = append(f.calls, c)
	if f.fn != nil {
		return f.fn(c)
	}
	return sys.Result{}, nil
}

func testHost(root string, envMap map[string]string, tty bool, r sys.Runner) Host {
	return TestEnvOptions{
		Root:   root,
		Env:    envMap,
		TTY:    tty,
		NumCPU: 2,
		Runner: r,
	}.Host()
}

func setupInstalledRoot(t *testing.T, root string) {
	t.Helper()
	etcOS := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(etcOS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(etcOS, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stateFile := filepath.Join(root, "etc/meow-lemp/state")
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, []byte("installed=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	envFile := filepath.Join(root, "etc/lemp/env.json")
	if err := os.MkdirAll(filepath.Dir(envFile), 0o755); err != nil {
		t.Fatal(err)
	}
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"web_user":       "nginx",
		"php": []map[string]any{{
			"ver":         "8.3",
			"fpm_service": "php8.3-fpm",
			"ini_dir":     filepath.Join(root, "etc/php/8.3/fpm/conf.d"),
		}},
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVersion(t *testing.T) {
	for _, a := range []string{"version", "--version"} {
		code, out, _ := run(a)
		if code != 0 || out != "meow "+buildinfo.Version+"\n" {
			t.Errorf("%s: code=%d out=%q", a, code, out)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		code, out, _ := run(args...)
		if code != 0 || !strings.Contains(out, "Usage:") {
			t.Errorf("%v: code=%d out=%q", args, code, out)
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	code, out, errs := run("bogus")
	if code != 1 || out != "" || !strings.Contains(errs, "Usage:") {
		t.Errorf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestErrorPrefixColour(t *testing.T) {
	const plain = "meow: unknown command \"bogus\" for \"meow\"\n"
	const coloured = "\x1b[1;31mmeow:\x1b[0m unknown command \"bogus\" for \"meow\"\n"
	for _, tc := range []struct {
		name     string
		terminal bool
		env      map[string]string
		want     string
	}{
		{name: "terminal", terminal: true, env: map[string]string{"TERM": "xterm-256color"}, want: coloured},
		{name: "not a terminal", env: map[string]string{"TERM": "xterm-256color"}, want: plain},
		{name: "NO_COLOR", terminal: true, env: map[string]string{"TERM": "xterm-256color", "NO_COLOR": "1"}, want: plain},
		{name: "dumb terminal", terminal: true, env: map[string]string{"TERM": "dumb"}, want: plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := testHost(t.TempDir(), tc.env, false, nil)
			h.StderrIsTerminal = func(io.Writer) bool { return tc.terminal }
			code, _, errs := runWith(h, "bogus")
			if code != 1 || !strings.HasPrefix(errs, tc.want) {
				t.Errorf("code=%d err=%q, want prefix %q", code, errs, tc.want)
			}
		})
	}
}

func TestHelpListsGroupsAndCommands(t *testing.T) {
	_, out, _ := run("help")
	for _, want := range []string{
		"Setup", "Sites", "Apps", "Databases", "Info",
		"install", "tune", "php", "site", "pma", "composer",
		"wp", "laravel", "ssl", "panel", "db", "secret",
		"versions", "update", "verify", "status", "version",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("help is missing %q:\n%s", want, out)
		}
	}
}

func TestVersionRejectsArgs(t *testing.T) {
	if code, _, _ := run("version", "extra"); code != 1 {
		t.Errorf("code=%d, want 1", code)
	}
}

func TestNoStubsRemain(t *testing.T) {
	var out, errb bytes.Buffer
	root := NewRoot(&out, &errb)
	for _, c := range root.Commands() {
		if c.Run == nil && c.RunE == nil && !c.HasSubCommands() {
			t.Errorf("command %q has neither Run/RunE nor subcommands", c.Name())
		}
	}
	// Ensure previously stubbed commands no longer return "not yet implemented".
	h := Host{Geteuid: func() int { return 1000 }}
	for _, args := range [][]string{
		{"install"}, {"tune"}, {"php", "show"}, {"site", "list"},
		{"pma", "install"}, {"composer", "install"}, {"wp", "install", "x.com"},
		{"laravel", "new", "x.com"}, {"ssl", "x.com"}, {"panel", "remove"},
		{"versions"}, {"update"}, {"verify"}, {"status"}, {"secret", "list"},
	} {
		_, _, errs := runWith(h, args...)
		if strings.Contains(errs, "not yet implemented") {
			t.Errorf("%v still reports not yet implemented: %q", args, errs)
		}
	}
}

func TestRootCheck(t *testing.T) {
	h := Host{Geteuid: func() int { return 1000 }}

	// Allowed non-root
	for _, args := range [][]string{{"version"}, {"--version"}, {"help"}, {"-h"}, {"--help"}} {
		code, _, errs := runWith(h, args...)
		if code != 0 {
			t.Errorf("non-root %v failed: code=%d err=%q", args, code, errs)
		}
	}

	// Denied non-root
	for _, args := range [][]string{{}, {"status"}, {"install"}, {"tune"}, {"site", "list"}, {"secret", "list"}} {
		code, _, errs := runWith(h, args...)
		if code != 1 || !strings.Contains(errs, "root") {
			t.Errorf("non-root %v: code=%d err=%q, want root error", args, code, errs)
		}
	}
}

func TestFlagOverEnvPrecedence(t *testing.T) {
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("domain", "", "")
	getenv := func(k string) string {
		if k == "MEOW_PANEL_DOMAIN" {
			return "env.example.com"
		}
		return ""
	}

	// Default when neither flag nor env is set
	if got := flagOrEnv(cmd, "domain", "MEOW_PANEL_DOMAIN", "def.example.com", func(string) string { return "" }); got != "def.example.com" {
		t.Errorf("default: got %q", got)
	}
	// Env overrides default
	if got := flagOrEnv(cmd, "domain", "MEOW_PANEL_DOMAIN", "def.example.com", getenv); got != "env.example.com" {
		t.Errorf("env: got %q", got)
	}
	// Explicit flag overrides env
	if err := cmd.Flags().Set("domain", "flag.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := flagOrEnv(cmd, "domain", "MEOW_PANEL_DOMAIN", "def.example.com", getenv); got != "flag.example.com" {
		t.Errorf("flag: got %q", got)
	}
}

func TestPHPSetHasNoDryRun(t *testing.T) {
	var out, errb bytes.Buffer
	root := NewRoot(&out, &errb)
	phpCmd, _, err := root.Find([]string{"php", "set"})
	if err != nil {
		t.Fatalf("find php set: %v", err)
	}
	if phpCmd.Flags().Lookup("dry-run") != nil {
		t.Fatal("php set must not offer --dry-run")
	}
	code, _, errs := run("php", "set", "--dry-run", "memory_limit=256M")
	if code != 1 || !strings.Contains(errs, "unknown flag: --dry-run") {
		t.Errorf("code=%d err=%q, want unknown flag --dry-run", code, errs)
	}
}

func TestTuneShowAndShowOnlyEnv(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	meminfo := filepath.Join(root, "proc/meminfo")
	if err := os.MkdirAll(filepath.Dir(meminfo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
				return sys.Result{}, errors.New("inactive")
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, map[string]string{"MEOW_ROLE": "shared"}, false, fr)

	assertReadOnly := func(calls []sys.Cmd) {
		t.Helper()
		for _, c := range calls {
			if c.Name == "uname" || (c.Name == "systemctl" && len(c.Args) == 1 && c.Args[0] == "--version") {
				continue
			}
			t.Errorf("tune --show ran unexpected command %q %v", c.Name, c.Args)
		}
	}

	code, out, errs := runWith(h, "tune", "--show")
	if code != 0 {
		t.Fatalf("tune --show failed: code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, "buffer pool") || !strings.Contains(out, "PHP-FPM") {
		t.Errorf("tune --show output unexpected:\n%s", out)
	}
	assertReadOnly(fr.calls)

	// MEOW_SHOW_ONLY=1 without --show flag
	fr.calls = nil
	h = testHost(root, map[string]string{"MEOW_ROLE": "web", "MEOW_SHOW_ONLY": "1"}, false, fr)
	code, out, errs = runWith(h, "tune")
	if code != 0 {
		t.Fatalf("tune with MEOW_SHOW_ONLY=1 failed: code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, "PHP-FPM") || !strings.Contains(out, "worker_connections") {
		t.Errorf("tune MEOW_SHOW_ONLY=1 output unexpected:\n%s", out)
	}
	assertReadOnly(fr.calls)
}

func TestSecretListShowExportAndLegacyImport(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "root/.meow-lemp/credentials")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("db_pass=s3cr3t\npma_htpasswd_password=pma123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Non-TTY: list and show work, export refuses.
	h := testHost(root, map[string]string{}, false, nil)
	code, out, errs := runWith(h, "secret", "list")
	if code != 0 || out != "db_pass\npma_htpasswd_password\n" {
		t.Fatalf("secret list: code=%d out=%q err=%q", code, out, errs)
	}

	code, out, errs = runWith(h, "secret", "show", "db_pass")
	if code != 0 || out != "s3cr3t\n" {
		t.Fatalf("secret show: code=%d out=%q err=%q", code, out, errs)
	}

	code, out, errs = runWith(h, "secret", "export")
	if code != 1 || out != "" || !strings.Contains(errs, "non-TTY") {
		t.Fatalf("secret export non-TTY: code=%d out=%q err=%q", code, out, errs)
	}

	// TTY: export succeeds.
	h = testHost(root, map[string]string{}, true, nil)
	code, out, errs = runWith(h, "secret", "export")
	if code != 0 || !strings.Contains(out, "db_pass=s3cr3t\n") || !strings.Contains(out, "pma_htpasswd_password=pma123\n") {
		t.Fatalf("secret export TTY: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestBareMeowWelcomeVsStatus(t *testing.T) {
	// 1. Not installed -> welcome prompt (non-TTY prints Next: meow install)
	root := t.TempDir()
	h := testHost(root, map[string]string{}, false, nil)
	code, out, errs := runWith(h)
	if code != 0 || !strings.Contains(out, "Next: meow install") {
		t.Fatalf("bare meow welcome (non-TTY): code=%d out=%q err=%q", code, out, errs)
	}

	// Welcome prompt with MEOW_START_INSTALL=n
	h = testHost(root, map[string]string{"MEOW_START_INSTALL": "n"}, true, nil)
	code, out, errs = runWith(h)
	if code != 0 || !strings.Contains(out, "Run 'meow install' when you are ready") {
		t.Fatalf("bare meow welcome (decline): code=%d out=%q err=%q", code, out, errs)
	}

	// 2. Installed -> status
	setupInstalledRoot(t, root)
	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && c.Args[0] == "is-active" {
				return sys.Result{Stdout: []byte("active\n")}, nil
			}
			return sys.Result{}, nil
		},
	}
	h = testHost(root, map[string]string{}, false, fr)
	code, out, errs = runWith(h)
	if code != 0 {
		t.Fatalf("bare meow status: code=%d out=%q err=%q", code, out, errs)
	}
	if !strings.Contains(out, "ubuntu 24.04") || !strings.Contains(out, "nginx") {
		t.Errorf("bare meow status output unexpected:\n%s", out)
	}
}

func TestInstallEnvJSONPoolDirAndSockDirAreDirs(t *testing.T) {
	root := t.TempDir()
	etcOS := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(etcOS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(etcOS, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meminfo := filepath.Join(root, "proc/meminfo")
	if err := os.MkdirAll(filepath.Dir(meminfo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	phpCache := filepath.Join(root, "var/cache/meow-lemp/php.ubuntu24.rows")
	if err := os.MkdirAll(filepath.Dir(phpCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(phpCache, []byte("8.3|false|2027-12-31|2023-11-23|y\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
				return sys.Result{}, errors.New("inactive")
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, map[string]string{
		"MEOW_DB_ENGINE":   "none",
		"MEOW_PHP_VERSION": "8.3",
		"MEOW_ALLOW_EOL":   "1",
		"MEOW_YES":         "1",
	}, false, fr)

	var captured *cliEnv
	h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
	h.onOpen = func(e *cliEnv) { captured = e }

	code, _, errs := runWith(h, "install", "--dry-run")
	if code != 0 {
		t.Fatalf("meow install --dry-run failed: code=%d err=%q", code, errs)
	}
	if captured == nil || captured.stack.Env == nil {
		t.Fatal("expected captured cliEnv.stack.Env to be populated")
	}
	env := captured.stack.Env
	if len(env.PHP) != 1 {
		t.Fatalf("expected 1 PHP entry, got %d", len(env.PHP))
	}
	php := env.PHP[0]
	if strings.HasSuffix(php.PoolDir, ".conf") {
		t.Errorf("PoolDir should be a directory, got file path %q", php.PoolDir)
	}
	if strings.HasSuffix(php.SockDir, ".sock") {
		t.Errorf("SockDir should be a directory, got socket path %q", php.SockDir)
	}
	if !strings.HasSuffix(php.PoolDir, "pool.d") {
		t.Errorf("PoolDir = %q, want .../pool.d", php.PoolDir)
	}
	if !strings.HasSuffix(php.SockDir, "/run/php") {
		t.Errorf("SockDir = %q, want .../run/php", php.SockDir)
	}
}

func TestUpdateAndVerifyHonorMeowBaseURL(t *testing.T) {
	root := t.TempDir()
	binPath := filepath.Join(root, "usr/local/bin/meow")
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatal(err)
	}
	binBytes := []byte("meow-test-binary")
	if err := os.WriteFile(binPath, binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "meow", Mode: 0o755, Size: int64(len(binBytes))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binBytes); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	tgzBytes := buf.Bytes()
	sum := sha256.Sum256(tgzBytes)
	sumHex := hex.EncodeToString(sum[:])

	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		switch {
		case strings.HasSuffix(r.URL.Path, ".tar.gz.sha256"):
			_, _ = w.Write([]byte(sumHex + "  meowlemp-cli-linux-" + runtime.GOARCH + ".tar.gz\n"))
		case strings.HasSuffix(r.URL.Path, ".tar.gz"):
			_, _ = w.Write(tgzBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := testHost(root, map[string]string{
		"MEOW_BASE_URL":  srv.URL,
		"MEOW_PANEL_URL": "http://127.0.0.1:1/wrong",
	}, false, &fakeRunner{})

	code, _, errs := runWith(h, "update", "--check")
	if code != 0 {
		t.Fatalf("update --check failed: code=%d err=%q", code, errs)
	}
	code, _, errs = runWith(h, "verify")
	if code != 0 {
		t.Fatalf("verify failed: code=%d err=%q", code, errs)
	}
	if len(requested) < 2 {
		t.Fatalf("expected requests to MEOW_BASE_URL for both update and verify, got %v", requested)
	}
}

func TestNewCLIEnvNormalizesHostRoot(t *testing.T) {
	h := Host{
		Geteuid: func() int { return 1000 },
		Getenv:  func(string) string { return "" },
	}

	var out bytes.Buffer
	e, err := newCLIEnvWithHost(NewRootWith(&out, &out, h), h)
	if err != nil {
		t.Fatalf("newCLIEnvWithHost: %v", err)
	}
	if e.root != "/" {
		t.Fatalf("e.root = %q, want %q", e.root, "/")
	}
	if e.creds.Path != "/root/.meow-lemp/credentials.enc" {
		t.Fatalf("e.creds.Path = %q, want %q", e.creds.Path, "/root/.meow-lemp/credentials.enc")
	}
}

func TestIsUTF8Locale(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"nil", nil, false},
		{"empty", map[string]string{}, false},
		{"lang utf8", map[string]string{"LANG": "en_US.UTF-8"}, true},
		{"lang utf8 no dash", map[string]string{"LANG": "C.utf8"}, true},
		{"lc_ctype overrides lang", map[string]string{"LC_CTYPE": "C", "LANG": "en_US.UTF-8"}, false},
		{"lc_all overrides all", map[string]string{"LC_ALL": "POSIX", "LC_CTYPE": "en_US.UTF-8", "LANG": "en_US.UTF-8"}, false},
		{"lc_all utf8", map[string]string{"LC_ALL": "en_GB.UTF-8", "LANG": "C"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var getenv func(string) string
			if tc.env != nil {
				getenv = func(k string) string { return tc.env[k] }
			}
			if got := isUTF8Locale(getenv); got != tc.want {
				t.Errorf("isUTF8Locale() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewCLIEnvColourAndUnicode(t *testing.T) {
	cases := []struct {
		name        string
		tty         bool
		env         map[string]string
		wantColour  bool
		wantUnicode bool
	}{
		{"non-tty ignores utf8", false, map[string]string{"LANG": "en_US.UTF-8"}, false, false},
		{"tty utf8 colour", true, map[string]string{"LANG": "en_US.UTF-8"}, true, true},
		{"tty NO_COLOR disables colour", true, map[string]string{"LANG": "en_US.UTF-8", "NO_COLOR": "1"}, false, true},
		{"tty C locale disables unicode", true, map[string]string{"LANG": "C"}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			root := t.TempDir()
			h := Host{
				Root:   root,
				Getenv: func(k string) string { return tc.env[k] },
				IsTTY:  func(io.Writer) bool { return tc.tty },
			}
			e, err := newCLIEnvWithHost(NewRootWith(&out, &out, h), h)
			if err != nil {
				t.Fatalf("newCLIEnvWithHost: %v", err)
			}
			e.ui.Info("hi")
			got := out.String()
			hasEsc := strings.Contains(got, "\033[")
			hasUni := strings.Contains(got, "›")
			if hasEsc != tc.wantColour {
				t.Errorf("colour=%v, want %v (out=%q)", hasEsc, tc.wantColour, got)
			}
			if hasUni != tc.wantUnicode {
				t.Errorf("unicode=%v, want %v (out=%q)", hasUni, tc.wantUnicode, got)
			}
		})
	}
}

func TestBareMeowRuntimeErrorNoUsage(t *testing.T) {
	h := Host{Geteuid: func() int { return 1000 }}

	code, _, errs := runWith(h)
	if code != 1 {
		t.Fatalf("bare meow non-root: code=%d, want 1", code)
	}
	if strings.Contains(errs, "Usage:") {
		t.Errorf("bare meow runtime error should not print usage, got:\n%s", errs)
	}

	code, _, errs = runWith(h, "--no-such-flag")
	if code != 1 || !strings.Contains(errs, "Usage:") {
		t.Errorf("bad root flag: code=%d err=%q, want usage", code, errs)
	}
}

func TestInstallPlanSummaryDurationAndNoExtras(t *testing.T) {
	root := t.TempDir()
	etcOS := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(etcOS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(etcOS, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meminfo := filepath.Join(root, "proc/meminfo")
	if err := os.MkdirAll(filepath.Dir(meminfo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	phpCache := filepath.Join(root, "var/cache/meow-lemp/php.ubuntu24.rows")
	if err := os.MkdirAll(filepath.Dir(phpCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(phpCache, []byte("8.3|false|2027-12-31|2023-11-23|y\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
				return sys.Result{}, errors.New("inactive")
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, map[string]string{
		"MEOW_DB_ENGINE":   "none",
		"MEOW_PHP_VERSION": "8.3",
		"MEOW_ALLOW_EOL":   "1",
		"MEOW_YES":         "1",
	}, false, fr)
	h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }

	code, out, errs := runWith(h, "install", "--dry-run")
	if code != 0 {
		t.Fatalf("install --dry-run failed: code=%d err=%q", code, errs)
	}
	planIdx := strings.Index(out, "Review installation")
	phpIdx := strings.Index(out, "PHP versions: 8.3")
	step1Idx := strings.Index(out, "Preparing the system")
	if planIdx < 0 || phpIdx <= planIdx || step1Idx <= phpIdx {
		t.Errorf("expected the review and PHP selection before Preparing the system:\n%s", out)
	}
	if !strings.Contains(out, "[1/10] Checking the server") || !strings.Contains(out, "[10/10] Finalizing the core stack") {
		t.Errorf("expected numbered milestones in output:\n%s", out)
	}
	if !strings.Contains(out, "No optional apps selected") {
		t.Errorf("expected 'No optional apps selected' in output:\n%s", out)
	}
	if !strings.Contains(out, "Duration") {
		t.Errorf("expected 'Duration' in summary:\n%s", out)
	}
	if strings.Contains(out, "meow site add example.com --db") || !strings.Contains(out, "Install preview complete") {
		t.Errorf("preview should show a database-free next step and preview status:\n%s", out)
	}
}

func TestInstallMainlineAndExtraPHP(t *testing.T) {
	root := t.TempDir()
	etcOS := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(etcOS), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(etcOS, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meminfo := filepath.Join(root, "proc/meminfo")
	if err := os.MkdirAll(filepath.Dir(meminfo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meminfo, []byte("MemTotal:        2097152 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	phpCache := filepath.Join(root, "var/cache/meow-lemp/php.ubuntu24.rows")
	if err := os.MkdirAll(filepath.Dir(phpCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(phpCache, []byte("8.4|false|2028-12-31|2024-11-21|y\n8.3|false|2027-12-31|2023-11-23|y\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{
		fn: func(c sys.Cmd) (sys.Result, error) {
			if c.Name == "systemctl" && len(c.Args) > 0 && (c.Args[0] == "is-active" || c.Args[0] == "is-enabled") {
				return sys.Result{}, errors.New("inactive")
			}
			return sys.Result{}, nil
		},
	}
	h := testHost(root, map[string]string{
		"MEOW_NGINX_TRACK": "mainline",
		"MEOW_DB_ENGINE":   "none",
		"MEOW_PHP_VERSION": "8.3",
		"MEOW_PHP_EXTRA":   "8.4",
		"MEOW_ALLOW_EOL":   "1",
		"MEOW_YES":         "1",
	}, false, fr)

	var captured *cliEnv
	h.LookPath = func(string) (string, error) { return "/usr/bin/jq", nil }
	h.onOpen = func(e *cliEnv) { captured = e }

	code, out, errs := runWith(h, "install", "--dry-run")
	if code != 0 {
		t.Fatalf("install --dry-run failed: code=%d err=%q", code, errs)
	}
	if !strings.Contains(out, "nginx: mainline") || !strings.Contains(out, "PHP versions: 8.3, 8.4") {
		t.Errorf("expected mainline + multi-PHP plan in output:\n%s", out)
	}
	for _, heading := range []string{"PHP 8.3 (1 of 2)", "PHP 8.4 (2 of 2)"} {
		if strings.Count(out, heading) != 1 || !strings.Contains(out, "\n"+heading+"\n") {
			t.Errorf("expected a single PHP heading %q in output:\n%s", heading, out)
		}
	}
	if captured == nil || captured.stack.Env == nil || len(captured.stack.Env.PHP) != 2 {
		t.Fatalf("expected 2 PHP entries in Env, got %+v", captured)
	}
	if captured.stack.Env.PHP[0].Ver != "8.3" || captured.stack.Env.PHP[1].Ver != "8.4" {
		t.Errorf("unexpected PHP versions: %+v", captured.stack.Env.PHP)
	}
}

// TestCommandShortHelp keeps every one-line description in the same style:
// present, no "a | b" subcommand lists and no trailing period.
func TestCommandShortHelp(t *testing.T) {
	root := NewRootWith(io.Discard, io.Discard, Host{})
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Name() == "help" && cmd.Parent() == root {
			return
		}
		short := cmd.Short
		switch {
		case short == "":
			t.Errorf("%s: Short is empty", cmd.CommandPath())
		case strings.Contains(short, " | "):
			t.Errorf("%s: Short lists subcommands: %q", cmd.CommandPath(), short)
		case strings.HasSuffix(short, "."):
			t.Errorf("%s: Short ends with a period: %q", cmd.CommandPath(), short)
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	root.InitDefaultHelpCmd()
	walk(root)
}

// Lock holder records name the command and a domain argument, never other
// arguments or flags, which can hold secrets.
func TestCommandOpNamesOnlyTheCommandAndADomain(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"site", "add", "example.com", "--password", "x"}, "meow site add example.com"},
		{[]string{"site", "add", "--password", "x", "example.com"}, "meow site add example.com"},
		{[]string{"site", "add", "not a domain", "--password", "x"}, "meow site add"},
		{[]string{"site", "add", "hunter2", "example.com"}, "meow site add"},
		{[]string{"site"}, "meow site"},
	} {
		var got string
		root := &cobra.Command{Use: "meow"}
		site := &cobra.Command{Use: "site", Run: func(cmd *cobra.Command, args []string) { got = commandOp(cmd, args) }}
		add := &cobra.Command{Use: "add", Run: func(cmd *cobra.Command, args []string) { got = commandOp(cmd, args) }}
		add.Flags().String("password", "", "")
		site.AddCommand(add)
		root.AddCommand(site)
		root.SetArgs(tc.args)
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("commandOp(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// Every invocation records its op before running, so the locks it takes name it.
func TestRootSetsTheProcessOp(t *testing.T) {
	t.Cleanup(func() { hostlock.SetProcessOp("") })
	h := Host{Geteuid: func() int { return 1000 }}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"site", "add", "example.com", "--db-user", "secretuser"}, "meow site add example.com"},
		{[]string{"site", "add", "Not_A_Domain", "--db-user", "secretuser"}, "meow site add"},
	} {
		runWith(h, tc.args...)
		path := filepath.Join(t.TempDir(), "probe.lock")
		_, release, err := hostlock.Acquire(context.Background(), hostlock.Spec{Path: path, Label: "probe", Rank: hostlock.RankLeaf}, hostlock.Options{})
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		release()
		var holder hostlock.Holder
		if err != nil || json.Unmarshal(body, &holder) != nil || holder.Op != tc.want {
			t.Errorf("%q recorded holder %s (%v), want op %q", tc.args, body, err, tc.want)
		}
	}
}

func TestUpdateFailsWhileAnInstallRunsButCheckWorks(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	asset := "meowlemp-cli-linux-" + runtime.GOARCH + ".tar.gz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/"+asset+".sha256" {
			_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  " + asset + "\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	_, release, err := state.Store{Root: root}.LockInstall(hostlock.WithOp(context.Background(), "meow install"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	h := testHost(root, map[string]string{"MEOW_BASE_URL": srv.URL, "MEOW_EDITION": "cli"}, false, &fakeRunner{})
	code, out, errs := runWith(h, "update")
	if code == 0 || !strings.Contains(errs, `an install is in progress (this process as "meow install" (pid `) ||
		!strings.Contains(errs, "run meow update after it finishes") {
		t.Fatalf("update during an install exited %d\n%s\n%s", code, out, errs)
	}
	if code, out, errs := runWith(h, "update", "--check"); code != 0 {
		t.Fatalf("update --check during an install exited %d\n%s\n%s", code, out, errs)
	}
}
