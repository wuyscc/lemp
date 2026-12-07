package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

func TestSecurityHarden(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "sshd":
			return sys.Result{Stdout: []byte("port 2222\n")}, nil
		case "dpkg-query":
			return sys.Result{Stdout: []byte("ii  ufw\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)
	h.LookPath = func(name string) (string, error) {
		if name == "fail2ban-client" {
			return "/usr/bin/fail2ban-client", nil
		}
		return "", errors.New("not found")
	}

	code, out, errb := runWith(h, "security", "harden")
	if code != 0 || errb != "" {
		t.Fatalf("security harden: code=%d out=%q err=%q", code, out, errb)
	}
	if !strings.Contains(out, "Security hardening complete") {
		t.Errorf("missing completion message in %q", out)
	}
	conf, err := os.ReadFile(filepath.Join(root, "etc/fail2ban/jail.d/99-meow.conf"))
	if err != nil {
		t.Fatalf("reading 99-meow.conf: %v", err)
	}
	if !strings.Contains(string(conf), "banaction = ufw") || !strings.Contains(string(conf), "port = 2222") {
		t.Errorf("unexpected 99-meow.conf:\n%s", string(conf))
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
