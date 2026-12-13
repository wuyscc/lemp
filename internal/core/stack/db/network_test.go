package db

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
	"meow/internal/core/txn"
)

func TestRenderNetworkPerEngine(t *testing.T) {
	cases := []struct {
		engine string
		remote bool
		want   string
	}{
		{"mariadb", false, "[mysqld]\nbind-address = 127.0.0.1\n"},
		{"mariadb", true, "[mysqld]\nbind-address = 0.0.0.0\n"},
		{"mysql", false, "[mysqld]\nbind-address = 127.0.0.1\nmysqlx = OFF\n"},
		{"mysql", true, "[mysqld]\nbind-address = 0.0.0.0\nmysqlx = OFF\n"},
	}
	for _, c := range cases {
		got, err := RenderNetwork(c.engine, c.remote)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(got, networkHeader) || !strings.HasSuffix(got, c.want) {
			t.Errorf("%s remote=%v:\n%s", c.engine, c.remote, got)
		}
		if c.engine == "mariadb" && strings.Contains(got, "mysqlx") {
			t.Errorf("mariadb must not get mysqlx (unknown option stops the server):\n%s", got)
		}
	}
	if _, err := RenderNetwork("postgres", false); err == nil {
		t.Error("unknown engine rendered")
	}
}

func TestNetworkFileSortsLastInTheTuningDir(t *testing.T) {
	for _, c := range []struct{ family, engine, want string }{
		{"debian", "mariadb", "/etc/mysql/mariadb.conf.d/99-lemp-network.cnf"},
		{"debian", "mysql", "/etc/mysql/mysql.conf.d/zz-lemp-network.cnf"},
		{"rhel", "mariadb", "/etc/my.cnf.d/zz-lemp-network.cnf"},
		{"rhel", "mysql", "/etc/my.cnf.d/zz-lemp-network.cnf"},
	} {
		if got := NetworkFile(c.family, c.engine); got != c.want {
			t.Errorf("%s/%s = %s, want %s", c.family, c.engine, got, c.want)
		}
	}
}

func TestReadNetwork(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "net.cnf")
	if s, err := ReadNetwork(p); err != nil || s != NetworkUnset {
		t.Fatalf("missing = %v %v", s, err)
	}
	for _, c := range []struct {
		engine string
		remote bool
		want   NetworkSetting
	}{{"mysql", false, NetworkLocal}, {"mysql", true, NetworkRemote}, {"mariadb", false, NetworkLocal}, {"mariadb", true, NetworkRemote}} {
		body, _ := RenderNetwork(c.engine, c.remote)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if s, err := ReadNetwork(p); err != nil || s != c.want {
			t.Errorf("%s %v = %v %v", c.engine, c.remote, s, err)
		}
	}
	if err := os.WriteFile(p, []byte("[mysqld]\nbind-address = 10.0.0.5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, _ := ReadNetwork(p); s != NetworkCustom {
		t.Errorf("hand-edited = %v", s)
	}
}

func TestNetworkStatusPublic(t *testing.T) {
	for _, c := range []struct {
		n    NetworkStatus
		want bool
	}{
		{NetworkStatus{BindAddress: "127.0.0.1"}, false},
		{NetworkStatus{BindAddress: "::1"}, false},
		{NetworkStatus{BindAddress: "127.0.0.1,::1"}, false},
		{NetworkStatus{BindAddress: "*"}, true},  // MySQL default
		{NetworkStatus{BindAddress: ""}, true},   // MariaDB unset
		{NetworkStatus{BindAddress: "::"}, true}, // all IPv6 (and IPv4)
		{NetworkStatus{BindAddress: "0.0.0.0"}, true},
		{NetworkStatus{BindAddress: "10.0.0.5"}, true},
		{NetworkStatus{BindAddress: "*", SkipNetworking: true}, false},
		{NetworkStatus{BindAddress: "127.0.0.1", XPlugin: true, XBindAddress: "*"}, true},
		{NetworkStatus{BindAddress: "127.0.0.1", XPlugin: true, XBindAddress: "127.0.0.1"}, false},
	} {
		if got := c.n.Public(); got != c.want {
			t.Errorf("%+v: Public = %v", c.n, got)
		}
	}
}

// netRunner answers the db client's network queries from bind/x and counts
// service restarts.
type netRunner struct {
	bind     func() string // current @@bind_address
	xActive  func() bool
	queryErr error
	calls    []string
}

func (r *netRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	var in string
	if c.Stdin != nil {
		b, _ := io.ReadAll(c.Stdin)
		in = string(b)
	}
	r.calls = append(r.calls, c.Name+" "+strings.TrimSpace(in))
	if r.queryErr != nil {
		return sys.Result{Stderr: []byte("ERROR 2002 (HY000): cannot connect")}, r.queryErr
	}
	switch {
	case strings.Contains(in, "@@bind_address"):
		return sys.Result{Stdout: []byte(r.bind() + "\t3306\t0\n")}, nil
	case strings.Contains(in, "PLUGIN_STATUS"):
		if r.xActive != nil && r.xActive() {
			return sys.Result{Stdout: []byte("ACTIVE\n")}, nil
		}
		return sys.Result{Stdout: []byte("NONE\n")}, nil
	case strings.Contains(in, "mysqlx_bind_address"):
		return sys.Result{Stdout: []byte("*\t33060\n")}, nil
	}
	return sys.Result{}, nil
}

// fileBind is what a server restarted now would bind: the file's value, or
// the engine default "*".
func fileBind(p string) string {
	b, err := os.ReadFile(p)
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

func TestApplyNetworkWritesRestartsAndVerifies(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mysql.conf.d", "zz-lemp-network.cnf")
	live := "*"
	r := &netRunner{bind: func() string { return live }}
	restarts := 0
	srv := Server{Engine: "mysql", Runner: r}
	err := srv.ApplyNetwork(context.Background(), NetworkChange{
		Path: p, Remote: false, Txn: txn.New(r, nil, nil, nil),
		Restart: func(context.Context) error { restarts++; live = fileBind(p); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if restarts != 1 || live != "127.0.0.1" {
		t.Fatalf("restarts=%d live=%q", restarts, live)
	}
	if s, _ := ReadNetwork(p); s != NetworkLocal {
		t.Fatalf("file = %v", s)
	}
}

func TestApplyNetworkRollsBackWhenTheServerDoesNotTakeIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		restart func(p string, live *string, n int) error
		x       bool
	}{
		// another option file overrides bind-address: the server comes back
		// with the old value
		{name: "override", restart: func(_ string, live *string, _ int) error { *live = "*"; return nil }},
		// the server does not start with the new file
		{name: "restart fails", restart: func(p string, live *string, n int) error {
			if n == 1 {
				return errors.New("exit status 1")
			}
			*live = fileBind(p)
			return nil
		}},
		// the X Plugin stays on
		{name: "x plugin", x: true, restart: func(p string, live *string, _ int) error { *live = fileBind(p); return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "zz-lemp-network.cnf")
			old := "# hand written\n[mysqld]\nbind-address = 10.0.0.5\n"
			if err := os.WriteFile(p, []byte(old), 0o640); err != nil {
				t.Fatal(err)
			}
			live := "10.0.0.5"
			r := &netRunner{bind: func() string { return live }, xActive: func() bool { return tc.x }}
			n := 0
			var rollbackDeadline time.Time
			srv := Server{Engine: "mysql", Runner: r}
			ctx, cancel := context.WithCancel(context.Background())
			err := srv.ApplyNetwork(ctx, NetworkChange{
				Path: p, Remote: true, Txn: txn.New(r, nil, nil, nil),
				Restart: func(rctx context.Context) error {
					n++
					if n == 2 {
						if rctx.Err() != nil {
							t.Error("the rollback restart got a cancelled context")
						}
						rollbackDeadline, _ = rctx.Deadline()
					} else {
						cancel() // the request goes away after the first restart
					}
					return tc.restart(p, &live, n)
				},
			})
			if !NetworkNotTaken(err) {
				t.Fatalf("err = %v", err)
			}
			if n != 2 {
				t.Fatalf("restarts = %d, want 2 (apply, then rollback)", n)
			}
			b, _ := os.ReadFile(p)
			if string(b) != old {
				t.Fatalf("file not restored:\n%s", b)
			}
			if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o640 {
				t.Fatalf("restored file mode %v (%v), want 0640", st.Mode().Perm(), err)
			}
			if rollbackDeadline.IsZero() || time.Until(rollbackDeadline) > RollbackRestartTimeout {
				t.Fatalf("rollback restart is unbounded (deadline %v)", rollbackDeadline)
			}
			if !strings.Contains(err.Error(), "previous setting was restored") {
				t.Fatalf("message: %v", err)
			}
		})
	}
}

func TestApplyNetworkRemovesANewFileOnRollback(t *testing.T) {
	p := filepath.Join(t.TempDir(), "99-lemp-network.cnf")
	r := &netRunner{queryErr: errors.New("exit status 1")}
	srv := Server{Engine: "mariadb", Runner: r}
	err := srv.ApplyNetwork(context.Background(), NetworkChange{
		Path: p, Txn: txn.New(r, nil, nil, nil), Restart: func(context.Context) error { return nil },
	})
	if !NetworkNotTaken(err) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("new file left behind: %v", err)
	}
}

func TestNetworkReadsMySQLXPlugin(t *testing.T) {
	r := &netRunner{bind: func() string { return "*" }, xActive: func() bool { return true }}
	n, err := Server{Engine: "mysql", Runner: r}.Network(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n.BindAddress != "*" || n.Port != 3306 || !n.XPlugin || n.XBindAddress != "*" || n.XPort != 33060 || !n.Public() {
		t.Fatalf("%+v", n)
	}
	r2 := &netRunner{bind: func() string { return "127.0.0.1" }}
	n, err = Server{Engine: "mariadb", Runner: r2}.Network(context.Background())
	if err != nil || n.XPlugin || n.Public() || len(r2.calls) != 1 {
		t.Fatalf("mariadb: %+v %v calls=%v", n, err, r2.calls)
	}
}
