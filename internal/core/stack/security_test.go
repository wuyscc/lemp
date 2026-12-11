package stack

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/distro"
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
	fake.On(`dpkg-query -W -f=${db:Status-Abbrev} ${Package}\n ufw`, sys.Result{Stdout: []byte("ii  ufw\n")}, nil)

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

	confBytes, err := os.ReadFile(filepath.Join(root, fail2banJailRel))
	if err != nil {
		t.Fatalf("reading jail conf: %v", err)
	}
	conf := string(confBytes)
	for _, want := range []string{
		"backend = systemd",
		"banaction = ufw",
		"[sshd]",
		"port = 2222",
		"[nginx-http-auth]",
		"[nginx-botsearch]",
		"enabled = true",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("jail conf missing %q:\n%s", want, conf)
		}
	}

	lines := strings.Join(fake.Lines(), "\n")
	for _, want := range []string{
		"ufw allow 2222/tcp",
		"ufw allow 80,443/tcp",
		"ufw --force enable",
		"apt-get -o DPkg::Lock::Timeout=300 install -y -qq fail2ban",
		"fail2ban-client -t",
		"systemctl enable --now fail2ban",
		"systemctl restart fail2ban",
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
	fake.On("rpm -qa firewalld", sys.Result{Stdout: []byte("firewalld-1.3.4\n")}, nil)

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

	confBytes, err := os.ReadFile(filepath.Join(root, fail2banJailRel))
	if err != nil {
		t.Fatalf("reading jail conf: %v", err)
	}
	conf := string(confBytes)
	if !strings.Contains(conf, "banaction = firewallcmd-rich-rules") || !strings.Contains(conf, "backend = systemd") {
		t.Errorf("unexpected rhel jail conf:\n%s", conf)
	}
	if strings.Contains(strings.Join(fake.Lines(), "\n"), "dnf -q install -y fail2ban") {
		t.Errorf("should not install fail2ban when fail2ban-client exists")
	}
}

func TestHardenSecurityRollbackOnTestFailure(t *testing.T) {
	root := t.TempDir()
	confPath := filepath.Join(root, fail2banJailRel)
	if err := os.MkdirAll(filepath.Dir(confPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(confPath, []byte("# previous\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := sys.NewFake()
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
	if err == nil || !strings.Contains(err.Error(), "fail2ban-client -t failed") {
		t.Fatalf("expected fail2ban-client -t error, got %v", err)
	}

	got, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "# previous\n" {
		t.Fatalf("rollback failed, got %q", string(got))
	}
}

func TestHardenSecurityRollbackRemovesNewFileOnTestFailure(t *testing.T) {
	root := t.TempDir()
	confPath := filepath.Join(root, fail2banJailRel)

	fake := sys.NewFake()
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
	if err == nil || !strings.Contains(err.Error(), "fail2ban-client -t failed") {
		t.Fatalf("expected fail2ban-client -t error, got %v", err)
	}
	if _, err := os.Stat(confPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed on rollback, stat err=%v", confPath, err)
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
	if _, err := os.Stat(filepath.Join(root, fail2banJailRel)); !os.IsNotExist(err) {
		t.Fatalf("dry-run should not write %s", fail2banJailRel)
	}
	if !strings.Contains(out.String(), "[dry-run]") {
		t.Fatalf("expected [dry-run] output, got %q", out.String())
	}
}
