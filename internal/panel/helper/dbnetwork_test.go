package helper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

// netHelper is a helper with a MariaDB server whose bind address follows
// the network option file at each restart. restartFails(n) fails the n-th
// restart.
type netHelper struct {
	s        *Server
	fx       *fakeExec
	path     string
	live     string
	restarts int
}

func newNetHelper(t *testing.T, restartFails func(n int) bool, ufw string) *netHelper {
	t.Helper()
	root := t.TempDir()
	h := &netHelper{live: "*"}
	fx := &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	fx.on = func(c call) ([]byte, error, bool) {
		switch {
		case c[0] == "systemctl" && len(c) == 4 && c[1] == "restart":
			h.restarts++
			if restartFails != nil && restartFails(h.restarts) {
				return []byte("Job for mariadb.service failed"), errors.New("exit status 1"), true
			}
			h.live = bindIn(h.path)
			return nil, nil, true
		case c[0] == "mariadb":
			return []byte(h.live + "\t3306\t0\n"), nil, true
		case c[0] == "ufw":
			if ufw == "" {
				return nil, exec.ErrNotFound, true
			}
			return []byte(ufw), nil, true
		case c[0] == "firewall-cmd":
			return nil, exec.ErrNotFound, true
		}
		return nil, nil, false
	}
	s, err := New(Config{
		Root: root, AllowedUIDs: []uint32{uint32(os.Getuid())}, Runner: fx,
		Units: []string{"nginx", "mariadb"}, DB: mariadbDB,
		DBNetworkFile: db.NetworkFile("debian", "mariadb"),
		OwnedFile:     filepath.Join(root, "owned.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.s, h.fx, h.path = s, fx, filepath.Join(root, db.NetworkFile("debian", "mariadb"))
	return h
}

// bindIn is the bind address a server restarted now would use.
func bindIn(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "*"
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "bind-address = "); ok {
			return v
		}
	}
	return "*"
}

func netInfo(t *testing.T, r rpc.Response) rpc.DBNetworkInfo {
	t.Helper()
	wantCode(t, r, "")
	var info rpc.DBNetworkInfo
	if err := json.Unmarshal(r.Data, &info); err != nil {
		t.Fatal(err)
	}
	return info
}

func TestDBNetworkGetReportsFileServerAndFirewall(t *testing.T) {
	h := newNetHelper(t, nil, "Status: active\n\nTo                         Action      From\n--                         ------      ----\n22/tcp                     ALLOW       Anywhere\n3306/tcp                   ALLOW       Anywhere\n")
	info := netInfo(t, do(h.s, rpc.ActionDBNetworkGet, struct{}{}))
	if info.Setting != "unset" || info.Engine != "mariadb" || info.File != "/etc/mysql/mariadb.conf.d/99-lemp-network.cnf" {
		t.Fatalf("%+v", info)
	}
	if info.Live == nil || info.Live.BindAddress != "*" || info.Live.Port != 3306 || !info.Live.Public {
		t.Fatalf("live %+v", info.Live)
	}
	if !info.Firewall.Active || info.Firewall.Backend != "ufw" || !info.Firewall.PortRule {
		t.Fatalf("firewall %+v", info.Firewall)
	}
	if h.restarts != 0 {
		t.Fatal("a read restarted the server")
	}
}

func TestDBNetworkGetWithTheServerDown(t *testing.T) {
	h := newNetHelper(t, nil, "")
	prev := h.fx.on
	h.fx.on = func(c call) ([]byte, error, bool) {
		if c[0] == "mariadb" {
			return []byte("ERROR 2002 (HY000)"), errors.New("exit status 1"), true
		}
		return prev(c)
	}
	info := netInfo(t, do(h.s, rpc.ActionDBNetworkGet, struct{}{}))
	if info.Live != nil || info.Firewall.Active {
		t.Fatalf("%+v", info)
	}
}

func TestDBNetworkSetOnAndOff(t *testing.T) {
	h := newNetHelper(t, nil, "")
	info := netInfo(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": true}))
	if info.Setting != "remote" || info.Live == nil || info.Live.BindAddress != "0.0.0.0" || !info.Live.Public || h.restarts != 1 {
		t.Fatalf("on: %+v live=%+v restarts=%d", info, info.Live, h.restarts)
	}
	info = netInfo(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": false}))
	if info.Setting != "local" || info.Live.BindAddress != "127.0.0.1" || info.Live.Public || h.restarts != 2 {
		t.Fatalf("off: %+v live=%+v restarts=%d", info, info.Live, h.restarts)
	}
	for _, c := range h.fx.calls {
		if c[0] == "systemctl" && c[1] == "restart" && strings.Join(c, " ") != "systemctl restart -- mariadb" {
			t.Fatalf("restart argv %v", c)
		}
	}
}

func TestDBNetworkSetRollsBackWhenTheRestartFails(t *testing.T) {
	h := newNetHelper(t, func(n int) bool { return n == 1 }, "")
	local, _ := db.RenderNetwork("mariadb", false)
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path, []byte(local), 0o644); err != nil {
		t.Fatal(err)
	}
	h.live = "127.0.0.1"
	wantCode(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": true}), rpc.CodeDBNetworkNotTaken)
	if h.restarts != 2 {
		t.Fatalf("restarts = %d, want 2 (the change, then the rollback)", h.restarts)
	}
	if b, _ := os.ReadFile(h.path); string(b) != local {
		t.Fatalf("file not restored:\n%s", b)
	}
	if h.live != "127.0.0.1" {
		t.Fatalf("server left on %q", h.live)
	}
}

func TestDBNetworkSetRemovesANewFileWhenTheServerIgnoresIt(t *testing.T) {
	h := newNetHelper(t, nil, "")
	prev := h.fx.on
	h.fx.on = func(c call) ([]byte, error, bool) {
		out, err, ok := prev(c)
		if c[0] == "systemctl" {
			h.live = "*" // another option file overrides bind-address
		}
		return out, err, ok
	}
	wantCode(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": false}), rpc.CodeDBNetworkNotTaken)
	if _, err := os.Stat(h.path); !os.IsNotExist(err) {
		t.Fatalf("new file left behind: %v", err)
	}
}

func TestDBNetworkSetLeavesAHandEditedFile(t *testing.T) {
	h := newNetHelper(t, nil, "")
	edited := "[mysqld]\nbind-address = 10.0.0.5\n"
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": false}), rpc.CodeDBNetworkEdited)
	if b, _ := os.ReadFile(h.path); string(b) != edited || h.restarts != 0 {
		t.Fatalf("touched: %s restarts=%d", b, h.restarts)
	}
	if info := netInfo(t, do(h.s, rpc.ActionDBNetworkGet, struct{}{})); info.Setting != "custom" {
		t.Fatalf("setting %q", info.Setting)
	}
}

func TestDBNetworkSetValidates(t *testing.T) {
	h := newNetHelper(t, nil, "")
	r := do(h.s, rpc.ActionDBNetworkSet, map[string]any{})
	wantCode(t, r, rpc.CodeInvalidArgs)
	if r.Error.Field != "remote" {
		t.Fatalf("field %q", r.Error.Field)
	}
	wantCode(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": true, "bind": "1.2.3.4"}), rpc.CodeInvalidArgs)
	if h.restarts != 0 {
		t.Fatal("restarted on invalid args")
	}
	s, _ := newTestServer(t) // no database engine
	wantCode(t, do(s, rpc.ActionDBNetworkSet, map[string]any{"remote": true}), rpc.CodeInvalidArgs)
	wantCode(t, do(s, rpc.ActionDBNetworkGet, struct{}{}), rpc.CodeInvalidArgs)
}

func TestDBNetworkSetRefusesELWithoutTheIncludeDir(t *testing.T) {
	root := t.TempDir()
	fx := &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	s, err := New(Config{Root: root, AllowedUIDs: []uint32{uint32(os.Getuid())}, Runner: fx,
		Units: []string{"mysqld"}, DB: mysqlRHEL, DBNetworkFile: db.NetworkFile("rhel", "mysql"),
		OwnedFile: filepath.Join(root, "owned.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/my.cnf"), []byte("[mysqld]\ndatadir=/var/lib/mysql\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, do(s, rpc.ActionDBNetworkSet, map[string]any{"remote": false}), rpc.CodeExecFailed)
	for _, c := range fx.calls {
		if c[0] == "systemctl" {
			t.Fatalf("restarted: %v", c)
		}
	}
}

func TestConfigForSetsTheNetworkFile(t *testing.T) {
	e := &state.Env{Family: "rhel", DB: state.DB{Engine: "mysql", Service: "mysqld"}}
	if got := ConfigFor(e).DBNetworkFile; got != "/etc/my.cnf.d/zz-lemp-network.cnf" {
		t.Fatalf("got %q", got)
	}
	if got := ConfigFor(&state.Env{Family: "debian"}).DBNetworkFile; got != "" {
		t.Fatalf("no engine: %q", got)
	}
}

func TestDBNetworkSetSucceedsWhenTheStateReadAfterwardFails(t *testing.T) {
	h := newNetHelper(t, nil, "")
	prev := h.fx.on
	queries := 0
	h.fx.on = func(c call) ([]byte, error, bool) {
		if c[0] == "mariadb" {
			queries++
			if queries > 1 { // the check after the restart passed; the read for the reply fails
				return []byte("ERROR 2013 (HY000)"), errors.New("exit status 1"), true
			}
		}
		return prev(c)
	}
	info := netInfo(t, do(h.s, rpc.ActionDBNetworkSet, map[string]any{"remote": true}))
	if info.Setting != "remote" || info.Live != nil || h.restarts != 1 {
		t.Fatalf("%+v restarts=%d", info, h.restarts)
	}
	if b, _ := os.ReadFile(h.path); bindIn(h.path) != "0.0.0.0" {
		t.Fatalf("file:\n%s", b)
	}
}

func TestDBNetworkAppliedLeavesUnreadablePartsUnknown(t *testing.T) {
	h := newNetHelper(t, nil, "Status: active\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the firewall probe now fails (the fake client ignores ctx)
	info := h.s.dbNetworkApplied(ctx, false)
	if info.Setting != "local" || info.Firewall != nil {
		t.Fatalf("%+v", info)
	}
}
