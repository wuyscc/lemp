package isolation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const jailFile = "etc/fail2ban/jail.d/meow-isolation.local"

const wantJail = `# Managed by meow-lemp
[nginx-http-auth]
logpath = /var/log/nginx/*error.log
          /meow/*/logs/nginx/error.log

[nginx-botsearch]
logpath = /var/log/nginx/*error.log
          /meow/*/logs/nginx/error.log
`

func TestEnableTellsFail2banAboutSiteLogs(t *testing.T) {
	h, _ := newTestHost(t, stockConf)
	if err := os.MkdirAll(filepath.Join(h.Root, "etc/fail2ban"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.Enable(ctx); err != nil {
		t.Fatal(err)
	}
	// The log paths carry the test root, as every host path does.
	want := strings.ReplaceAll(wantJail, "/meow/", Home(h.Root)+"/")
	if got := read(t, h, jailFile); got != want {
		t.Errorf("jail = %q, want %q", got, want)
	}
	if err := h.Disable(ctx); err != nil {
		t.Fatal(err)
	}
	if got := read(t, h, jailFile); got != "<absent>" {
		t.Errorf("jail left after disable: %q", got)
	}
}

func TestJailPathsOfARealHost(t *testing.T) {
	if got := string(fail2banJail("")); got != wantJail {
		t.Errorf("jail = %q, want %q", got, wantJail)
	}
}

func TestEnableWithoutFail2ban(t *testing.T) {
	h, _ := newTestHost(t, stockConf)
	if err := h.Enable(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.Root, "etc/fail2ban")); !os.IsNotExist(err) {
		t.Errorf("/etc/fail2ban was created: %v", err)
	}
}

func TestFailedEnableWritesNoJail(t *testing.T) {
	h, r := newTestHost(t, stockConf)
	if err := os.MkdirAll(filepath.Join(h.Root, "etc/fail2ban/jail.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	fail(r, "nginx -t")
	if err := h.Enable(context.Background()); err == nil {
		t.Fatal("Enable succeeded")
	}
	if got := read(t, h, jailFile); got != "<absent>" {
		t.Errorf("jail = %q", got)
	}
}
