package distro

import (
	"context"
	"testing"

	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

var _ txn.Host = Host{}

func TestHostForwards(t *testing.T) {
	e := newEnv(t, "debian", "bookworm")
	u := ui.New(ui.Options{Runner: e.f, DebugDir: "/nonexistent-meow-test"})
	h := Host{D: e.d, S: svc.Manager{UI: u, Runner: e.f}}
	ctx := context.Background()
	if h.PHPFPMBin("8.3") != "/usr/sbin/php-fpm8.3" || h.PHPFPMService("8.3") != "php8.3-fpm" {
		t.Fatal("php")
	}
	if err := h.NginxFixLabels(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Reload(ctx, "nginx"); err != nil {
		t.Fatal(err)
	}
	if err := h.Restart(ctx, "nginx"); err != nil {
		t.Fatal(err)
	}
	eqLines(t, e.f.Lines(), []string{"systemctl reload nginx", "systemctl restart nginx"})
	_ = sys.Cmd{}
}
