package helper

import (
	"context"
	"encoding/json"
	"errors"
	"meow/internal/panel/helper/rpc"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startServer serves s on a fresh socket. Socket paths are limited to ~104
// bytes on darwin, so use a short temp dir rather than t.TempDir.
func startServer(t *testing.T, s *Server) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	l, err := Listen(sock, -1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go s.Serve(l)
	return sock
}

func ctx5(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestListenSocketMode(t *testing.T) {
	s, _ := newTestServer(t)
	sock := startServer(t, s)
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o660 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestListenRefusesToRemoveNonSocket(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	os.WriteFile(p, []byte("keep"), 0o600)
	if _, err := Listen(p, -1); err == nil {
		t.Fatal("listened over a regular file")
	}
	if b, _ := os.ReadFile(p); string(b) != "keep" {
		t.Fatal("regular file clobbered")
	}
}

func TestListenCreatesParentDir(t *testing.T) {
	dir, err := os.MkdirTemp("", "lh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	parent := filepath.Join(dir, "nested")
	sock := filepath.Join(parent, "h.sock")
	l, err := Listen(sock, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fi, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.IsDir() {
		t.Fatalf("expected %s to be a directory", parent)
	}
}

func TestClientRoundTrip(t *testing.T) {
	s, fx := newTestServer(t)
	fx.out["systemctl show --property=ActiveState --value -- nginx"] = []byte("inactive\n")
	c := &rpc.Client{Socket: startServer(t, s)}

	var res rpc.SvcControlResult
	if err := c.Call(ctx5(t), rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "nginx", Op: "status"}, &res); err != nil {
		t.Fatal(err)
	}
	if res.State != "inactive" {
		t.Fatalf("state %q", res.State)
	}

	err := c.Call(ctx5(t), "rm.rf", nil, nil)
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeUnknownAction {
		t.Fatalf("got %v", err)
	}
}

func TestPeerCredRejection(t *testing.T) {
	fx := &fakeExec{}
	s, err := New(Config{AllowedUIDs: []uint32{uint32(os.Getuid()) + 1}, Units: []string{"nginx"}, Runner: fx})
	if err != nil {
		t.Fatal(err)
	}
	c := &rpc.Client{Socket: startServer(t, s)}
	err = c.Call(ctx5(t), rpc.ActionSvcControl, rpc.SvcControlArgs{Unit: "nginx", Op: "stop"}, nil)
	var he *rpc.Error
	if !errors.As(err, &he) || he.Code != rpc.CodeForbidden {
		t.Fatalf("got %v", err)
	}
	if len(fx.calls) != 0 {
		t.Fatal("action executed for unauthorized peer")
	}
}

func rawExchange(t *testing.T, sock string, payload []byte) rpc.Response {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	go conn.Write(payload) // server may stop reading early; ignore write errors
	var r rpc.Response
	if err := json.NewDecoder(conn).Decode(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMalformedAndOversizedRequests(t *testing.T) {
	s, fx := newTestServer(t)
	sock := startServer(t, s)
	wantCode(t, rawExchange(t, sock, []byte("{not json\n")), rpc.CodeBadRequest)
	wantCode(t, rawExchange(t, sock, []byte(`{"action":"svc.control","args":{},"sudo":true}`)), rpc.CodeBadRequest)

	big := `{"action":"fs.write_atomic","args":{"path":"/x","content":"` + strings.Repeat("a", rpc.MaxRequestBytes) + `"}}`
	wantCode(t, rawExchange(t, sock, []byte(big)), rpc.CodeBadRequest)
	if len(fx.calls) != 0 {
		t.Fatal(fx.calls)
	}
}

func TestSlowClientTimesOut(t *testing.T) {
	s, _ := newTestServer(t)
	s.ioTimeout = 100 * time.Millisecond
	sock := startServer(t, s)
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte(`{"action":`)) // never finish
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var r rpc.Response
	if err := json.NewDecoder(conn).Decode(&r); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r, rpc.CodeBadRequest)
}
