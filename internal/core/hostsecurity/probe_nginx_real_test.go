package hostsecurity

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
)

func TestProbeMonitorRealNginx(t *testing.T) {
	if os.Getenv("MEOW_REAL_NGINX") != "1" {
		t.Skip("run with MEOW_REAL_NGINX=1 on an isolated Linux host")
	}
	const domain = "00-a.example.org"
	m := Manager{Root: t.TempDir()}
	layout := nginx.At(m.Root)
	paths, err := isolation.PathsFor(m.Root, domain)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{layout.VhostDir(), paths.NginxConf} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	entry := isolation.Entry{Domain: domain, ID: "0123abcd", User: "s_probe", UID: 1051, GID: 1052, State: isolation.StateActive}
	if err := isolation.RegistryAt(m.Root).Put(entry); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer upstream.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	var ipv6 string
	var ipv6Listen string
	if listener, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		ipv6 = listener.Addr().String()
		ipv6Listen = " listen " + ipv6 + ";\n"
		listener.Close()
	} else {
		t.Logf("IPv6 loopback unavailable: %v", err)
	}
	config := fmt.Sprintf("pid %s;\nerror_log stderr;\nevents {}\nhttp { include %s/*.conf; }\n", filepath.Join(m.Root, "nginx.pid"), layout.VhostDir())
	if err := os.WriteFile(layout.MainConf(), []byte(config), 0644); err != nil {
		t.Fatal(err)
	}
	vhost := fmt.Sprintf("# meow-lemp: type=static php=-\nserver {\n listen %s;\n%s server_name %s;\n include %s/*.conf;\n location / { proxy_pass %s; }\n location /.well-known/acme-challenge/ { return 200 'challenge'; }\n}\n", addr, ipv6Listen, domain, paths.NginxConf, upstream.URL)
	if err := os.WriteFile(layout.Vhost(domain), []byte(vhost), 0644); err != nil {
		t.Fatal(err)
	}
	var configChecks int
	m.Runner = sys.RunnerFunc(func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name == "nginx" {
			configChecks++
			cmd.Args = append(cmd.Args, "-c", layout.MainConf())
			return (sys.Exec{}).Run(ctx, cmd)
		}
		return sys.Result{}, nil
	})
	s := probeMonitorState{ProbeMonitorStatus: ProbeMonitorStatus{
		Config: ProbeMonitorConfig{Mode: "active"}, Blocks: []ProbeBlock{{Address: "127.0.0.1", Until: time.Now().Add(time.Hour)}, {Address: "::1", Until: time.Now().Add(time.Hour)}},
	}}
	if err := m.probes().applyProbeNginx(t.Context(), &s); err != nil {
		t.Fatal(err)
	}
	if err := m.probes().applyProbeNginx(t.Context(), &s); err != nil {
		t.Fatal(err)
	}
	if configChecks != 1 {
		t.Fatalf("unchanged configuration triggered a repeat nginx check: %d checks", configChecks)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "nginx", "-c", layout.MainConf(), "-g", "daemon off;")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var resp *http.Response
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		resp, err = client.Get("http://" + addr + "/")
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 403 || !strings.Contains(string(body), "Access blocked") ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || resp.Header.Get("Location") != "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected block response: %d %v %q (%v)", resp.StatusCode, resp.Header, body, err)
	}
	if ipv6 != "" {
		ipv6Response, err := client.Get("http://" + ipv6 + "/")
		if err != nil {
			t.Fatal(err)
		}
		page, err := io.ReadAll(ipv6Response.Body)
		ipv6Response.Body.Close()
		if err != nil || ipv6Response.StatusCode != 403 || !strings.Contains(string(page), "Access blocked") {
			t.Fatalf("IPv6 did not receive the block page: %d (%v)", ipv6Response.StatusCode, err)
		}
		t.Log("IPv6 received the static 403 page")
	}

	resp, err = client.Get("http://" + addr + "/.well-known/acme-challenge/check")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("ACME returned %d", resp.StatusCode)
	}
	other := &http.Client{Timeout: time.Second, Transport: &http.Transport{DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.2")}}).DialContext}}
	resp, err = other.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || strings.Contains(string(body), "Access blocked") {
		t.Fatalf("application error was replaced: %d %q", resp.StatusCode, body)
	}
}
