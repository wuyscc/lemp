package stack

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"meow/internal/core/distro"
	"meow/internal/core/hostsecurity"
	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestDetectSSHPort(t *testing.T) {
	ctx := context.Background()

	t.Run("sshd -T", func(t *testing.T) {
		fake := sys.NewFake()
		fake.On("sshd -T", sys.Result{Stdout: []byte("addressfamily any\nport 2222\nlistenaddress 0.0.0.0\n")}, nil)
		if got := DetectSSHPort(t.TempDir(), ctx, fake); got != 2222 {
			t.Fatalf("got %d, want 2222", got)
		}
	})

	t.Run("sshd_config fallback", func(t *testing.T) {
		root := t.TempDir()
		cfg := filepath.Join(root, "etc/ssh/sshd_config")
		if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
			t.Fatal(err)
		}
		content := "# Port 9999\nListenAddress 0.0.0.0\nPort 2202 # custom\n"
		if err := os.WriteFile(cfg, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		fake := sys.NewFake()
		fake.On("sshd -T", sys.Result{}, errors.New("no sshd"))
		if got := DetectSSHPort(root, ctx, fake); got != 2202 {
			t.Fatalf("got %d, want 2202", got)
		}
	})

	t.Run("default 22", func(t *testing.T) {
		fake := sys.NewFake()
		fake.On("sshd -T", sys.Result{}, errors.New("no sshd"))
		if got := DetectSSHPort(t.TempDir(), ctx, fake); got != 22 {
			t.Fatalf("got %d, want 22", got)
		}
	})
}

func TestHardenSecurityDebian(t *testing.T) {
	root := t.TempDir()
	fake := sys.NewFake()
	fake.On("sshd -T", sys.Result{Stdout: []byte("port 2222\n")}, nil)
	fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil)
	fake.On("systemctl show -p ActiveState -p UnitFileState fail2ban.service", sys.Result{Stdout: []byte("ActiveState=inactive\nUnitFileState=disabled\n")}, nil)

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DebugDir: "/nonexistent-meow-test", Runner: fake})
	info := sys.OSInfo{ID: "ubuntu", Version: "24.04", Codename: "noble", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: fake, UI: u})
	if err != nil {
		t.Fatal(err)
	}

	stk := New(Options{
		Root:   root,
		Runner: fake,
		UI:     u,
		LookPath: func(name string) (string, error) {
			return "", errors.New("not found")
		},
	})
	stk.Info = info
	stk.Distro = d

	if err := stk.HardenSecurity(context.Background(), false); err != nil {
		t.Fatalf("HardenSecurity: %v", err)
	}

	confBytes, err := os.ReadFile(sys.NewRoot(root).Path(hostsecurity.Fail2banJailFile))
	if err != nil {
		t.Fatalf("reading jail conf: %v", err)
	}
	conf := string(confBytes)
	for _, want := range []string{
		"backend = systemd",
		"banaction = nftables-multiport",
		"[sshd]",
		"port = 2222",
		"[nginx-http-auth]",
		"[nginx-botsearch]",
		"[meow-nginx-bad-request]",
		"[meow-nginx-probe]",
		"/meow/*/logs/nginx/access.log",
		"bantime.increment = true",
		"filter = meow-nginx-bad-request",
		"logpath = /var/log/nginx/access.log",
		"enabled = true",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("jail conf missing %q:\n%s", want, conf)
		}
	}

	filterBytes, err := os.ReadFile(sys.NewRoot(root).Path(hostsecurity.Fail2banBadReqFilter))
	if err != nil {
		t.Fatalf("reading bad-request filter: %v", err)
	}
	if !strings.Contains(string(filterBytes), "(?:400|444)") {
		t.Errorf("unexpected bad-request filter:\n%s", string(filterBytes))
	}

	lines := strings.Join(fake.Lines(), "\n")
	for _, want := range []string{
		"apt-get -o DPkg::Lock::Timeout=300 install -y -qq nftables",
		"apt-get -o DPkg::Lock::Timeout=300 install -y -qq fail2ban",
		"nft -f -",
		"systemctl enable meow-nftables.service",
		"fail2ban-client -t",
		"systemctl restart fail2ban.service",
		"systemctl enable fail2ban.service",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("commands missing %q:\n%s", want, lines)
		}
	}
}

func TestHardenSecurityRHELAndExistingFail2ban(t *testing.T) {
	root := t.TempDir()
	fake := sys.NewFake()
	fake.On("sshd -T", sys.Result{Stdout: []byte("port 22\n")}, nil)
	fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil)
	fake.On("systemctl show -p ActiveState -p UnitFileState fail2ban.service", sys.Result{Stdout: []byte("ActiveState=active\nUnitFileState=enabled\n")}, nil)

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DebugDir: "/nonexistent-meow-test", Runner: fake})
	info := sys.OSInfo{ID: "rocky", Version: "9", Major: 9, Family: "rhel", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: fake, UI: u})
	if err != nil {
		t.Fatal(err)
	}

	stk := New(Options{
		Root:   root,
		Runner: fake,
		UI:     u,
		LookPath: func(name string) (string, error) {
			if name == "fail2ban-client" {
				return "/usr/bin/fail2ban-client", nil
			}
			return "", errors.New("not found")
		},
	})
	stk.Info = info
	stk.Distro = d

	if err := stk.HardenSecurity(context.Background(), false); err != nil {
		t.Fatalf("HardenSecurity: %v", err)
	}

	confBytes, err := os.ReadFile(sys.NewRoot(root).Path(hostsecurity.Fail2banJailFile))
	if err != nil {
		t.Fatalf("reading jail conf: %v", err)
	}
	conf := string(confBytes)
	if !strings.Contains(conf, "banaction = nftables-multiport") || !strings.Contains(conf, "backend = systemd") {
		t.Errorf("unexpected rhel jail conf:\n%s", conf)
	}
	if strings.Contains(strings.Join(fake.Lines(), "\n"), "dnf -q install -y fail2ban") {
		t.Errorf("should not install fail2ban when fail2ban-client exists")
	}
}

func TestHardenSecurityRollbackOnTestFailure(t *testing.T) {
	root := t.TempDir()
	confPath := sys.NewRoot(root).Path(hostsecurity.Fail2banJailFile)
	if err := os.MkdirAll(filepath.Dir(confPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(confPath, []byte("# Managed by meow\n# previous\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := sys.NewFake()
	fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil)
	fake.On("systemctl show -p ActiveState -p UnitFileState fail2ban.service", sys.Result{Stdout: []byte("ActiveState=active\nUnitFileState=enabled\n")}, nil)
	fake.On("fail2ban-client -t", sys.Result{Stderr: []byte("bad config")}, errors.New("exit 1"))

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DebugDir: "/nonexistent-meow-test", Runner: fake})
	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: fake, UI: u})
	if err != nil {
		t.Fatal(err)
	}

	stk := New(Options{
		Root:   root,
		Runner: fake,
		UI:     u,
		LookPath: func(string) (string, error) {
			return "/usr/bin/fail2ban-client", nil
		},
	})
	stk.Info = info
	stk.Distro = d

	err = stk.HardenSecurity(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "fail2ban-client") {
		t.Fatalf("expected fail2ban-client -t error, got %v", err)
	}

	got, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "# Managed by meow\n# previous\n" {
		t.Fatalf("rollback failed, got %q", string(got))
	}
}

func TestHardenSecurityRollbackRemovesNewFileOnTestFailure(t *testing.T) {
	root := t.TempDir()
	confPath := sys.NewRoot(root).Path(hostsecurity.Fail2banJailFile)

	fake := sys.NewFake()
	fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil)
	fake.On("systemctl show -p ActiveState -p UnitFileState fail2ban.service", sys.Result{Stdout: []byte("ActiveState=inactive\nUnitFileState=disabled\n")}, nil)
	fake.On("fail2ban-client -t", sys.Result{Stderr: []byte("bad config")}, errors.New("exit 1"))

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DebugDir: "/nonexistent-meow-test", Runner: fake})
	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: fake, UI: u})
	if err != nil {
		t.Fatal(err)
	}

	stk := New(Options{
		Root:   root,
		Runner: fake,
		UI:     u,
		LookPath: func(string) (string, error) {
			return "/usr/bin/fail2ban-client", nil
		},
	})
	stk.Info = info
	stk.Distro = d

	err = stk.HardenSecurity(context.Background(), false)
	if err == nil || !strings.Contains(err.Error(), "fail2ban-client") {
		t.Fatalf("expected fail2ban-client -t error, got %v", err)
	}
	if _, err := os.Stat(confPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed on rollback, stat err=%v", confPath, err)
	}
	filterPath := sys.NewRoot(root).Path(hostsecurity.Fail2banBadReqFilter)
	if _, err := os.Stat(filterPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed on rollback, stat err=%v", filterPath, err)
	}
}

func TestHardenSecurityDryRun(t *testing.T) {
	root := t.TempDir()
	fake := sys.NewFake()

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DryRun: true, DebugDir: "/nonexistent-meow-test", Runner: fake})
	info := sys.OSInfo{ID: "ubuntu", Version: "24.04", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: fake, UI: u})
	if err != nil {
		t.Fatal(err)
	}

	stk := New(Options{
		Root:   root,
		Runner: fake,
		UI:     u,
		DryRun: true,
		LookPath: func(string) (string, error) {
			return "", errors.New("not found")
		},
	})
	stk.Info = info
	stk.Distro = d

	if err := stk.HardenSecurity(context.Background(), true); err != nil {
		t.Fatalf("dry-run HardenSecurity: %v", err)
	}
	if _, err := os.Stat(sys.NewRoot(root).Path(hostsecurity.Fail2banJailFile)); !os.IsNotExist(err) {
		t.Fatalf("dry-run should not write %s", hostsecurity.Fail2banJailFile)
	}
	if !strings.Contains(out.String(), "[dry-run]") {
		t.Fatalf("expected [dry-run] output, got %q", out.String())
	}
}

func TestFail2banBadReqFilterMatchesScannerLogs(t *testing.T) {
	files := hostsecurity.Fail2banFiles("nftables-multiport", "systemd", 22)
	filter := files[hostsecurity.Fail2banBadReqFilter] + files[hostsecurity.Fail2banProbeFilter]
	var patterns []*regexp.Regexp
	for _, line := range strings.Split(filter, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "failregex =")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") || strings.HasPrefix(line, "ignoreregex") {
			continue
		}
		reStr := strings.ReplaceAll(line, "<HOST>", `(?:\d{1,3}\.){3}\d{1,3}`)
		re, err := regexp.Compile(reStr)
		if err != nil {
			t.Fatalf("compiling %q: %v", reStr, err)
		}
		patterns = append(patterns, re)
	}
	matches := func(line string) bool {
		for _, re := range patterns {
			if re.MatchString(line) {
				return true
			}
		}
		return false
	}

	shouldBan := []string{
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"198.51.100.2","method":"GET","uri":"/.env?x=y","status":301,"bytes":0}`,
		`{"time":"2026-12-14T13:53:09+00:00","host":"","remote_addr":"192.0.2.8","x_forwarded_for":"","method":"","uri":"","status":400,"bytes":0}`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /boaform/admin/login.asp HTTP/1.1" 301 162 "-" "-" "-"`,
		`77.91.71.32 - - [14/Dec/2026:10:13:24 +0700] "\x16\x03\x01\x00\xF2\x01\x00\x00\xEE\x03\x03T\xC5\x902\xE8ci0" 400 150 "-" "-" "-"`,
		`77.91.71.32 - - [14/Dec/2026:10:13:24 +0700] "GET /admin/ HTTP/1.1" 444 0 "-" "Mozilla/5.0" "-"`,
		`77.91.71.32 - - [14/Dec/2026:10:13:24 +0700] "GET /?src=connect HTTP/1.1" 444 0 "-" "Mozilla/5.0" "-"`,
		`102.220.163.169 - - [14/Dec/2026:10:19:15 +0700] "GET /.env HTTP/1.1" 404 153 "-" "Mozilla/5.0" "-"`,
		`102.220.163.169 - - [14/Dec/2026:10:19:15 +0700] "GET /.git/config HTTP/1.1" 403 146 "-" "curl/8.0" "-"`,
	}
	for _, line := range shouldBan {
		if !matches(line) {
			t.Errorf("expected bad-request filter to match: %s", line)
		}
	}

	shouldAllow := []string{
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"","method":"POST","uri":"/graphql","status":301,"bytes":0}`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /.gitignore HTTP/1.1" 404 162 "-" "-" "-"`,
		`203.0.113.10 - - [14/Dec/2026:10:13:24 +0700] "GET / HTTP/1.1" 200 1234 "-" "Mozilla/5.0" "-"`,
		`203.0.113.10 - - [14/Dec/2026:10:13:24 +0700] "GET /favicon.ico HTTP/1.1" 404 150 "-" "Mozilla/5.0" "-"`,
		`203.0.113.10 - - [14/Dec/2026:10:13:24 +0700] "GET /.well-known/acme-challenge/abc HTTP/1.1" 200 87 "-" "Let's Encrypt" "-"`,
	}
	for _, line := range shouldAllow {
		if matches(line) {
			t.Errorf("expected bad-request filter NOT to match: %s", line)
		}
	}
}

func probeLogFixtures() (matches, misses []string) {
	return []string{
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /.aws/credentials HTTP/1.1" 404 162 "-" "-" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "HEAD /.env.production?check=1 HTTP/2.0" 308 162 "-" "-" "-"`,
		`2001:db8::8 - - [14/Dec/2026:13:53:10 +0000] "GET /.git/config HTTP/1.1" 403 162 "-" "-" "-"`,
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"2001:db8::9","x_forwarded_for":"198.51.100.42","method":"GET","uri":"/.ssh/","status":403,"bytes":0}`,
		`{"time":"2026-12-14T13:53:10+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"","method":"GET","uri":"/.vscode/sftp.json?check=1","status":404,"bytes":0}`,
	}, []string{
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET / HTTP/1.1" 308 162 "-" "scanner" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /.well-known/acme-challenge/a HTTP/1.1" 404 162 "-" "-" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /.awsome HTTP/1.1" 404 162 "-" "-" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /status?next=/.env HTTP/1.1" 403 162 "-" "-" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /public/.git/config HTTP/1.1" 404 162 "-" "-" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "OPTIONS /.env HTTP/1.1" 403 162 "-" "-" "-"`,
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"198.51.100.42","method":"GET","uri":"/.env","status":200,"bytes":50}`,
		`{"time":"2026-12-14T13:53:10+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"","method":"GET","uri":"/.vscode/sftp.json/other","status":404,"bytes":0}`,
	}
}

func TestFail2banProbeFilterMatchesOnlyCuratedRequests(t *testing.T) {
	files := hostsecurity.Fail2banFiles("nftables-multiport", "systemd", 22)
	t.Run("default", func(t *testing.T) {
		positive, negative := probeLogFixtures()
		checkProbeMatches(t, files[hostsecurity.Fail2banProbeFilter], positive, negative)
	})
	t.Run("additional configuration paths", func(t *testing.T) {
		positive, negative := extendedProbeLogFixtures()
		checkProbeMatches(t, files[hostsecurity.ExtendedProbeFilter], positive, negative)
	})
	jail := files[hostsecurity.Fail2banJailFile]
	if !strings.Contains(jail, "[meow-nginx-config-probe]\nenabled = false\n") {
		t.Fatal("additional probe jail must be disabled by default")
	}
}

func extendedProbeLogFixtures() (positive, negative []string) {
	return []string{
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /.config/sftp.json HTTP/1.1" 404 162 "-" "-" "-"`,
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"2001:db8::8","x_forwarded_for":"192.0.2.99","method":"HEAD","uri":"/assets/js/config.codekit3?v=1","status":308,"bytes":0}`,
	}, []string{
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /config.json HTTP/1.1" 404 162 "-" "Nuclei" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "GET /sftp.json/docs HTTP/1.1" 404 162 "-" "-" "-"`,
		`192.0.2.8 - - [14/Dec/2026:13:53:09 +0000] "POST /sftp.json HTTP/1.1" 404 162 "-" "-" "-"`,
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"192.0.2.99","method":"GET","uri":"/config.codekit3","status":200,"bytes":50}`,
		`{"time":"2026-12-14T13:53:09+00:00","host":"example.org","remote_addr":"192.0.2.8","x_forwarded_for":"","method":"GET","uri":"/status?next=/config.codekit3","status":403,"bytes":0}`,
	}
}

func checkProbeMatches(t *testing.T, filter string, positives, negatives []string) {
	t.Helper()
	lines := strings.Split(filter, "\n")
	var patterns []*regexp.Regexp
	for _, line := range lines {
		re, ok := strings.CutPrefix(strings.TrimSpace(line), "failregex = ")
		if !ok {
			re = strings.TrimSpace(line)
			if !strings.HasPrefix(re, "^") {
				continue
			}
		}
		patterns = append(patterns, regexp.MustCompile(strings.ReplaceAll(re, "<HOST>", `[0-9A-Fa-f:.]+`)))
	}
	if len(patterns) != 2 {
		t.Fatalf("want one pattern per log format, got %d", len(patterns))
	}
	match := func(line string) bool {
		for _, re := range patterns {
			if re.MatchString(line) {
				return true
			}
		}
		return false
	}
	for _, line := range positives {
		if !match(line) {
			t.Errorf("probe filter missed %s", line)
		}
	}
	for _, line := range negatives {
		if match(line) {
			t.Errorf("probe filter matched %s", line)
		}
	}
}

func TestRealFail2banProbeFilter(t *testing.T) {
	if os.Getenv("MEOW_REAL_FAIL2BAN") != "1" {
		t.Skip("set MEOW_REAL_FAIL2BAN=1 with fail2ban-regex installed")
	}
	binary, err := exec.LookPath("fail2ban-regex")
	if err != nil {
		t.Fatal(err)
	}
	files := hostsecurity.Fail2banFiles("nftables-multiport", "systemd", 22)
	t.Run("default", func(t *testing.T) {
		positive, negative := probeLogFixtures()
		checkRealProbeMatches(t, binary, files[hostsecurity.Fail2banProbeFilter], positive, negative)
	})
	t.Run("additional configuration paths", func(t *testing.T) {
		positive, negative := extendedProbeLogFixtures()
		checkRealProbeMatches(t, binary, files[hostsecurity.ExtendedProbeFilter], positive, negative)
	})
}

func checkRealProbeMatches(t *testing.T, binary, filter string, positive, negative []string) {
	t.Helper()
	dir := t.TempDir()
	logPath, filterPath := filepath.Join(dir, "access.log"), filepath.Join(dir, "probe.conf")
	for path, content := range map[string]string{
		logPath:    strings.Join(append(positive, negative...), "\n") + "\n",
		filterPath: filter,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), binary, "--usedns=no", "--print-all-matched", "--print-no-missed", logPath, filterPath)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fail2ban-regex: %v\n%s", err, out)
	}
	for _, line := range positive {
		if !strings.Contains(string(out), "|  "+line) {
			t.Errorf("expected a match for %s\n%s", line, out)
		}
	}
	for _, line := range negative {
		if strings.Contains(string(out), "|  "+line) {
			t.Errorf("unexpected match for %s\n%s", line, out)
		}
	}
}

func TestHardenSecurityRestrictsUnsetMySQLToLocal(t *testing.T) {
	root := t.TempDir()
	f := sys.NewFake()
	f.On("sshd -T", sys.Result{Stdout: []byte("port 22\n")}, nil)
	f.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil)
	f.On("systemctl show -p ActiveState -p UnitFileState fail2ban.service", sys.Result{Stdout: []byte("ActiveState=inactive\nUnitFileState=disabled\n")}, nil)
	f.On("mysql --batch --skip-column-names --default-character-set=utf8mb4", sys.Result{Stdout: []byte("127.0.0.1\t3306\t0\n")}, nil)
	fake := mysqlNetFake{Fake: f}

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, DebugDir: "/nonexistent-meow-test", Runner: fake})
	info := sys.OSInfo{ID: "ubuntu", Version: "24.04", Codename: "noble", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: fake, UI: u})
	if err != nil {
		t.Fatal(err)
	}

	st := state.Store{Root: root}
	if err := st.WriteEnv(state.EnvInput{
		Family:    "debian",
		OSID:      "ubuntu",
		OSVersion: "24.04",
		NginxDir:  "/etc/nginx",
		WebUser:   "nginx",
		DBEngine:  "mysql",
		DBService: "mysql",
	}); err != nil {
		t.Fatal(err)
	}

	stk := New(Options{
		Root:   root,
		Runner: fake,
		UI:     u,
		State:  st,
		LookPath: func(string) (string, error) {
			return "/usr/bin/fail2ban-client", nil
		},
	})
	stk.Info = info
	stk.Distro = d

	if err := stk.HardenSecurity(context.Background(), false); err != nil {
		t.Fatalf("HardenSecurity: %v", err)
	}

	netPath := filepath.Join(root, db.NetworkFile("debian", "mysql"))
	got, err := db.ReadNetwork(netPath)
	if err != nil || got != db.NetworkLocal {
		t.Fatalf("db network = (%v, %v), want %v", got, err, db.NetworkLocal)
	}
	b, _ := os.ReadFile(netPath)
	if !strings.Contains(string(b), "mysqlx = OFF") {
		t.Fatalf("expected mysqlx = OFF in %s:\n%s", netPath, string(b))
	}
}
