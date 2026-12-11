package helper

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/panel/helper/rpc"
)

// holdConfig takes root's configuration lock as op until the test ends or
// the returned release runs.
func holdConfig(t *testing.T, root, op string) func() {
	t.Helper()
	_, release, err := hostlock.Acquire(hostlock.WithOp(context.Background(), op), hostlock.Config(root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return release
}

// doWithin runs a request whose deadline leaves no time to wait for a lock.
func doWithin(s *Server, action string, args any) rpc.Response {
	raw, _ := json.Marshal(args)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.Handle(ctx, rpc.Request{Action: action, Args: raw})
}

// configHolder returns the op holding root's configuration lock, or "".
func configHolder(t *testing.T, root string) string {
	t.Helper()
	_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(root), hostlock.Options{})
	if err == nil {
		release()
		return ""
	}
	busy, ok := errors.AsType[*hostlock.BusyError](err)
	if !ok || busy.Holder == nil {
		t.Fatalf("probing the config lock: %v", err)
	}
	return busy.Holder.Op
}

func wantBusyNaming(t *testing.T, r rpc.Response, op string) {
	t.Helper()
	wantCode(t, r, rpc.CodeBusy)
	if !strings.Contains(r.Error.Message, `"`+op+`"`) {
		t.Fatalf("busy message %q does not name %q", r.Error.Message, op)
	}
}

func TestPanelReloadsAndTestsWaitForTheConfigLock(t *testing.T) {
	s, fx := newTestServer(t)
	release := holdConfig(t, s.cfg.Root, "meow site add other.com")

	for _, c := range []struct {
		action string
		args   any
	}{
		{rpc.ActionNginxTestReload, nil},
		{rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "nginx", Op: "reload"}},
		{rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "php8.3-fpm", Op: "restart"}},
		{rpc.ActionSvcTest, rpc.SvcTestArgs{Unit: "nginx"}},
	} {
		wantBusyNaming(t, doWithin(s, c.action, c.args), "meow site add other.com")
	}
	if len(fx.calls) != 0 {
		t.Fatalf("ran commands without the config lock: %v", fx.calls)
	}

	// Units and ops that do not load the configuration do not wait.
	wantCode(t, doWithin(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "mariadb", Op: "restart"}), "")
	wantCode(t, doWithin(s, rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "nginx", Op: "status"}), "")

	release()
	var holder string
	fx.on = func(c call) ([]byte, error, bool) {
		if c[0] == "nginx" {
			holder = configHolder(t, s.cfg.Root)
		}
		return nil, nil, false
	}
	wantCode(t, do(s, rpc.ActionNginxTestReload, nil), "")
	if want := "panel: " + rpc.ActionNginxTestReload; holder != want {
		t.Fatalf("nginx -t ran with the config lock held by %q, want %q", holder, want)
	}
	if configHolder(t, s.cfg.Root) != "" {
		t.Fatal("config lock still held after the request")
	}
}

func TestPanelTransactionsTakeTheConfigLock(t *testing.T) {
	f := newSiteFix(t)
	if !f.s.txn().Locking() || !f.s.isolationHost().Txn.Locking() || !f.s.siteManager(f.s.cfg.PHP).Txn.Locking() {
		t.Fatal("helper transactions do not take the config lock")
	}

	release := holdConfig(t, f.s.cfg.Root, "meow php set 8.3")
	vhost := rpc.VhostArgs{Domain: "example.com"}
	wantBusyNaming(t, doWithin(f.s, rpc.ActionNginxWriteVhost, vhost), "meow php set 8.3")
	release()

	var holder string
	f.fx.on = func(c call) ([]byte, error, bool) {
		if len(c) == 2 && c[0] == "nginx" && c[1] == "-t" {
			holder = configHolder(t, f.s.cfg.Root)
		}
		return nil, nil, false
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, vhost), "")
	if want := "panel: " + rpc.ActionNginxWriteVhost + " example.com"; holder != want {
		t.Fatalf("nginx -t ran with the config lock held by %q, want %q", holder, want)
	}
}

func TestRPCConfigWait(t *testing.T) {
	within := func(d time.Duration) time.Duration {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return rpcConfigWait(ctx)
	}
	if got := rpcConfigWait(context.Background()); got != 20*time.Second {
		t.Fatalf("no deadline: %v, want 20s", got)
	}
	if got := within(time.Minute); got != 20*time.Second {
		t.Fatalf("60s deadline: %v, want 20s", got)
	}
	if got := within(10 * time.Second); got <= 4*time.Second || got > 5*time.Second {
		t.Fatalf("10s deadline: %v, want just under 5s", got)
	}
	if got := within(2 * time.Second); got != 0 {
		t.Fatalf("2s deadline: %v, want 0", got)
	}
}
