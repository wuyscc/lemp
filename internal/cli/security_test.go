package cli

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/sys"
)

func TestSecurityHarden(t *testing.T) {
	for _, extraArgs := range [][]string{nil, {"--firewall", "auto"}} {
		root := t.TempDir()
		writeOSRelease(t, root)

		r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
			switch c.String() {
			case "uname -m":
				return sys.Result{Stdout: []byte("x86_64\n")}, nil
			case "nft -j list ruleset":
				return sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil
			case "sshd -T":
				return sys.Result{Stdout: []byte("port 2222\n")}, nil
			case "systemctl is-active ssh.service":
				return sys.Result{Stdout: []byte("active\n")}, nil
			case "ss -H -lntp sport = :2222":
				return sys.Result{Stdout: []byte(`LISTEN users:(("sshd",pid=55,fd=3))`)}, nil
			}
			return sys.Result{}, nil
		}}
		h := testHost(root, nil, false, r)
		h.LookPath = func(name string) (string, error) {
			if name == "fail2ban-client" || name == "nft" {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}

		args := append([]string{"security", "harden"}, extraArgs...)
		code, out, errb := runWith(h, args...)
		if code != 0 {
			t.Fatalf("security harden (%v): code=%d out=%q err=%q", extraArgs, code, out, errb)
		}
		if !strings.Contains(out, "Firewall trial active until") {
			t.Errorf("missing trial message in %q", out)
		}
		if !strings.Contains(errb, "port 2222") || !strings.Contains(errb, "console recovery access") {
			t.Errorf("expected lockout warning with SSH port 2222 in %q", errb)
		}
	}
}

func TestSecurityHardenDryRun(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	code, out, errb := runWith(h, "security", "harden", "--dry-run")
	if code != 0 || errb != "" {
		t.Fatalf("security harden --dry-run: code=%d out=%q err=%q", code, out, errb)
	}
	if !strings.Contains(out, "[dry-run]") {
		t.Errorf("expected [dry-run] in output, got %q", out)
	}
	if _, err := os.Stat(filepath.Join(root, "etc/fail2ban/jail.d/99-meow.conf")); !os.IsNotExist(err) {
		t.Errorf("dry-run should not write 99-meow.conf")
	}
}

func TestSecurityHardenNativePackagesAndCancel(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)
	nftInstalled := false
	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.String() {
		case "uname -m":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "nft --version":
			if !nftInstalled {
				return sys.Result{}, errors.New("nft is not installed")
			}
		case "nft -j list ruleset":
			return sys.Result{Stdout: []byte(`{"nftables":[{"metainfo":{}}]}`)}, nil
		case "sshd -T":
			return sys.Result{Stdout: []byte("port 22\n")}, nil
		case "systemctl is-active ssh.service":
			return sys.Result{Stdout: []byte("active\n")}, nil
		case "ss -H -lntp sport = :22":
			return sys.Result{Stdout: []byte(`LISTEN users:(("sshd",pid=55,fd=3))`)}, nil
		}
		if c.Name == "apt-get" && strings.Contains(c.String(), " nftables") {
			nftInstalled = true
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)
	h.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	code, _, errb := runWith(h, "security", "harden", "--firewall", "nftables", "--allow-tcp", "0")
	if code == 0 || !strings.Contains(errb, "TCP ports must be between") || nftInstalled {
		t.Fatalf("invalid native harden: code=%d err=%q nft installed=%v", code, errb, nftInstalled)
	}
	code, out, errb := runWith(h, "security", "harden", "--firewall", "nftables", "--allow-tcp", "8443")
	id := regexp.MustCompile(`sudo meow security cancel ([a-f0-9]{24})`).FindStringSubmatch(out)
	if code != 0 || len(id) != 2 || !nftInstalled {
		t.Fatalf("staged native harden: code=%d out=%q err=%q nft installed=%v", code, out, errb, nftInstalled)
	}
	if !strings.Contains(errb, "port 22") || !strings.Contains(errb, "console recovery access") {
		t.Errorf("expected lockout warning in native harden stderr %q", errb)
	}
	code, _, errb = runWith(h, "security", "cancel", id[1])
	if code != 0 {
		t.Fatalf("cancel native harden: code=%d err=%q", code, errb)
	}
	if _, err := os.Stat(sys.NewRoot(root).Path(hostsecurity.Fail2banJailFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancel left a managed Fail2ban jail: %v", err)
	}
	for _, cmd := range r.calls {
		if cmd.Name == "fail2ban-client" || cmd.String() == "systemctl restart fail2ban.service" || cmd.String() == "systemctl enable fail2ban.service" {
			t.Fatalf("unconfirmed trial changed Fail2ban runtime: %s", cmd.String())
		}
	}
}
