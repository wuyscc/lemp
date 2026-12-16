package helper

// Real-nginx checks of the vhost template, the snippet library and the file
// editor. They run only with MEOW_REAL_NGINX=1 and an nginx on PATH, drive
// the helper actions with the real `nginx -t` and WRITE under /etc/nginx and
// /var/www, so run them only in a throwaway container: tests/real/run.sh
// does that (official nginx image, nginx.org's layout, nginx running as PID 1).
// `go test ./...` skips them.

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/panel/certtest"
	"meow/internal/panel/helper/rpc"
)

// realNginxExec runs commands for real, except that a container has no
// systemd: `systemctl reload -- nginx` becomes `nginx -s reload`.
type realNginxExec struct{ sys.Exec }

func (e realNginxExec) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if c.Name == "systemctl" && strings.Join(c.Args, " ") == "reload -- nginx" {
		c.Name, c.Args = "nginx", []string{"-s", "reload"}
	}
	return e.Exec.Run(ctx, c)
}

func realNginxServer(t *testing.T) *Server {
	t.Helper()
	if os.Getenv("MEOW_REAL_NGINX") != "1" {
		t.Skip("set MEOW_REAL_NGINX=1 (in a throwaway container) to run against a real nginx")
	}
	if _, err := exec.LookPath("nginx"); err != nil {
		t.Skip("nginx not on PATH")
	}
	for _, d := range []string{"/etc/nginx/conf.d/snippets", "/etc/nginx/lemp-htpasswd", "/etc/nginx/lemp-certs", "/var/www", "/var/lib/lemp/sessions", "/var/log/nginx"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("/etc/nginx/conf.d/snippets/meow-php.conf",
		[]byte("# managed by meow\nclient_max_body_size 64M;\nfastcgi_read_timeout 300s;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{
		AllowedUIDs: []uint32{0}, Units: []string{"nginx"}, Roots: []string{"/var/www"},
		NginxDir: "/etc/nginx/conf.d", HtpasswdDir: "/etc/nginx/lemp-htpasswd", CertDir: "/etc/nginx/lemp-certs",
		WebUser: "nginx", WebUID: 0, WebGID: 0,
		PHP:    []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3", PoolDir: t.TempDir(), IniDir: t.TempDir(), SockDir: "/run/php"}},
		Runner: realNginxExec{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func liveNginxOK(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("nginx", "-t").CombinedOutput(); err != nil {
		t.Fatalf("live nginx -t fails: %s", out)
	}
}

// serve sends one request to the local nginx for host and retries for a few
// seconds until ready accepts the answer (a reload swaps workers
// asynchronously).
func serve(t *testing.T, method, host string, ready func(*http.Response) bool) *http.Response {
	t.Helper()
	var last *http.Response
	for i := 0; i < 30; i++ {
		req, _ := http.NewRequest(method, "http://127.0.0.1/", nil)
		req.Host = host
		req.Header.Set("Origin", "https://app.example.org")
		req.Header.Set("Access-Control-Request-Method", "GET")
		r, err := http.DefaultClient.Do(req)
		if err == nil {
			r.Body.Close()
			last = r
			if ready(r) {
				return r
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if last == nil {
		t.Fatalf("%s %s: no answer", method, host)
	}
	t.Fatalf("%s %s: unexpected answer %d %v", method, host, last.StatusCode, last.Header)
	return nil
}

func wantNginxFail(t *testing.T, r rpc.Response, want ...string) {
	t.Helper()
	wantCode(t, r, rpc.CodeNginxTestFailed)
	if strings.Contains(r.Error.Message, "meow-nginx-stage") {
		t.Fatalf("staging dir leaked: %q", r.Error.Message)
	}
	for _, w := range want {
		if !strings.Contains(r.Error.Message, w) {
			t.Fatalf("message %q lacks %q", r.Error.Message, w)
		}
	}
	t.Logf("nginx said: %s", r.Error.Message)
}

func TestRealNginxSnippetsAndVhost(t *testing.T) {
	s := realNginxServer(t)
	const d = "example.com"
	var all []string
	// Every catalogue snippet, custom values first and then the defaults:
	// preview (staged under a throwaway server block) and apply (live nginx -t
	// and reload).
	for _, sn := range snippets.Catalogue() {
		all = append(all, sn.Name)
		def := map[string]string{}
		if sn.Name == "reverse-proxy" {
			def["upstream"] = "http://127.0.0.1:3000"
		}
		variants := []map[string]string{def}
		if v := snippetVars[sn.Name]; v != nil {
			variants = []map[string]string{v, def}
		}
		for _, vars := range variants {
			a := rpc.NginxSnippetArgs{Domain: d, Name: sn.Name, Vars: vars}
			r := do(s, rpc.ActionNginxSnippetPreview, a)
			wantCode(t, r, "")
			if out := decode[rpc.NginxSnippetResult](t, r).Output; !strings.Contains(out, "test is successful") {
				t.Fatalf("%s preview output %q", sn.Name, out)
			}
			wantCode(t, do(s, rpc.ActionNginxSnippetApply, a), "")
		}
		if _, err := os.Stat("/etc/nginx/conf.d/" + snippetTestFile); err == nil {
			t.Fatal("throwaway test vhost left in the live tree")
		}
	}
	liveNginxOK(t)

	// A PHP vhost rendered by the helper template that includes all ten
	// (rate-limit's http part at the top), with redirects and basic auth.
	va := rpc.VhostArgs{Domain: d, PHP: "8.3", Root: "public", Snippets: all,
		Redirects: []rpc.Redirect{{From: "/old", To: "/new", Code: 301}, {From: "/blog", To: "https://blog.example.org/a?b=1&c=2", Code: 302}},
		BasicAuth: &rpc.BasicAuth{User: "admin", Hash: testHash}}
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, va), "")
	conf := readOr("/etc/nginx/conf.d/"+d+".conf", "")
	if !strings.Contains(conf, "include /etc/nginx/conf.d/snippets/"+d+"--rate-limit.http.conf;") {
		t.Fatalf("vhost lacks the http include:\n%s", conf)
	}
	liveNginxOK(t)

	// A preview and a re-apply with new values while the vhost includes the
	// snippet (no throwaway block); a second site's rate-limit zone coexists.
	for _, a := range []rpc.NginxSnippetArgs{
		{Domain: d, Name: "rate-limit", Vars: map[string]string{"rate": "5", "per": "m"}},
		{Domain: d, Name: "cors", Vars: map[string]string{"origin": "https://app.example.org"}},
	} {
		wantCode(t, do(s, rpc.ActionNginxSnippetPreview, a), "")
		wantCode(t, do(s, rpc.ActionNginxSnippetApply, a), "")
	}
	// The running nginx answers a CORS preflight with the preflight headers
	// and a plain request without them (waiting for the reload that applied
	// the specific origin).
	newOrigin := func(r *http.Response) bool {
		return r.Header.Get("Access-Control-Allow-Origin") == "https://app.example.org"
	}
	pre := serve(t, http.MethodOptions, d, newOrigin)
	if pre.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status %d", pre.StatusCode)
	}
	if pre.Header.Get("Access-Control-Allow-Methods") != "GET,HEAD,OPTIONS" || pre.Header.Get("Access-Control-Max-Age") != "600" ||
		pre.Header.Get("Access-Control-Allow-Origin") != "https://app.example.org" || pre.Header.Get("Vary") != "Origin" {
		t.Fatalf("preflight headers %v", pre.Header)
	}
	get := serve(t, http.MethodGet, d, newOrigin)
	if get.Header.Get("Access-Control-Allow-Methods") != "" || get.Header.Get("Access-Control-Max-Age") != "" {
		t.Fatalf("preflight headers on a plain request: %v", get.Header)
	}
	if get.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("security headers missing: %v", get.Header)
	}

	wantCode(t, do(s, rpc.ActionNginxSnippetApply, rpc.NginxSnippetArgs{Domain: "other-site.example.org", Name: "rate-limit"}), "")
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "other-site.example.org", Snippets: []string{"rate-limit"}}), "")
	liveNginxOK(t)

	// SSL: upload a certificate through cert.upload (live nginx -t and
	// reload), then the HTTPS variant of the template with every snippet.
	k := certtest.RSAKey(2048)
	_, inter := certtest.NewCA("Real")
	leaf := inter.Leaf(k, []string{d}, time.Now().Add(-time.Hour), time.Now().AddDate(0, 0, 30))
	keyPEM := encKey(t, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(k.(*rsa.PrivateKey)), nil)
	wantCode(t, do(s, rpc.ActionCertUpload, rpc.CertUploadArgs{Domain: d, Cert: certtest.PEM(leaf, inter.Cert), Key: keyPEM}), "")
	va.SSL = true
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, va), "")
	if conf := readOr("/etc/nginx/conf.d/"+d+".conf", ""); !strings.Contains(conf, "listen 443 ssl;") {
		t.Fatalf("not an HTTPS vhost:\n%s", conf)
	}
	liveNginxOK(t)
	e, paths, _ := s.registeredSite(d)
	ssl, err := s.renderVhost(rpc.VhostArgs{Domain: d, PHP: "8.3", Root: "public", Snippets: all}, d, site.Vhost{}, "/etc/nginx/lemp-certs/"+d, &s.cfg.PHP[0], e, paths)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.stage(t.Context(), map[string]string{d + ".conf": ssl}); err != nil || !strings.Contains(out, "successful") {
		t.Fatalf("ssl vhost: %v %q", err, out)
	}

	// Removing a snippet the vhost still includes fails nginx -t and rolls back.
	gz := "/etc/nginx/conf.d/snippets/" + d + "--gzip.conf"
	before := readOr(gz, "")
	wantNginxFail(t, do(s, rpc.ActionNginxSnippetRemove, rpc.NginxSnippetArgs{Domain: d, Name: "gzip"}), gz)
	if readOr(gz, "") != before || before == "" {
		t.Fatal("snippet file not restored after the failed remove")
	}
	// The panel's order: vhost without the snippets first, then the files.
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: d, PHP: "8.3", Root: "public"}), "")
	for _, n := range all {
		wantCode(t, do(s, rpc.ActionNginxSnippetRemove, rpc.NginxSnippetArgs{Domain: d, Name: n}), "")
	}
	if left, _ := filepath.Glob("/etc/nginx/conf.d/snippets/" + d + "--*"); len(left) != 0 {
		t.Fatalf("snippet files left: %v", left)
	}
	liveNginxOK(t)
}

func TestRealNginxFileEditor(t *testing.T) {
	s := realNginxServer(t)
	const d = "edit.example.com"
	name := d + ".conf"
	live := "/etc/nginx/conf.d/" + name
	wantCode(t, do(s, rpc.ActionNginxSnippetApply, rpc.NginxSnippetArgs{Domain: d, Name: "gzip"}), "")
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: d, Snippets: []string{"gzip"}}), "")
	orig := readOr(live, "")

	// test and save of a broken vhost: 422-class error with nginx's text
	// about the real path; nothing written.
	broken := strings.Replace(orig, "    root ", "    bogus_directive on;\n    root ", 1)
	for _, act := range []string{rpc.ActionNginxFileTest, rpc.ActionNginxFileSave} {
		wantNginxFail(t, do(s, act, rpc.NginxFileSaveArgs{Name: name, Content: broken}),
			`unknown directive "bogus_directive" in `+live)
		if readOr(live, "") != orig {
			t.Fatalf("%s changed the live file", act)
		}
	}
	// A broken snippet the vhost includes is caught through the include.
	sn := "snippets/" + d + "--gzip.conf"
	wantNginxFail(t, do(s, rpc.ActionNginxFileTest, rpc.NginxFileSaveArgs{Name: sn, Content: "gzip maybe;\n"}),
		"/etc/nginx/conf.d/"+sn)

	// A valid edit saves, reloads, and marks the file user-edited.
	edited := strings.Replace(orig, "    root ", "    add_header X-Edited 1;\n    root ", 1)
	r := do(s, rpc.ActionNginxFileTest, rpc.NginxFileSaveArgs{Name: name, Content: edited})
	wantCode(t, r, "")
	wantCode(t, do(s, rpc.ActionNginxFileSave, rpc.NginxFileSaveArgs{Name: name, Content: edited}), "")
	if got := readOr(live, ""); stateOf(got) != "user-edited" || !strings.Contains(got, "X-Edited") {
		t.Fatalf("saved file state %q:\n%s", stateOf(got), got)
	}
	liveNginxOK(t)
	// The panel now refuses to overwrite it; reset re-renders the template.
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: d, Snippets: []string{"gzip"}}), rpc.CodeConflict)
	wantCode(t, do(s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: d, Snippets: []string{"gzip"}, ResetEdited: true}), "")
	if got := readOr(live, ""); stateOf(got) != "managed" || strings.Contains(got, "X-Edited") {
		t.Fatalf("reset file state %q", stateOf(got))
	}
	// A broken snippet no vhost includes is not loaded by nginx, so nginx -t
	// cannot see it: the editor accepts it (documented limitation).
	wantCode(t, do(s, rpc.ActionNginxFileTest, rpc.NginxFileSaveArgs{Name: "snippets/loose.conf", Content: "not nginx {"}), "")

	wantCode(t, do(s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: d}), "")
	wantCode(t, do(s, rpc.ActionNginxSnippetRemove, rpc.NginxSnippetArgs{Domain: d, Name: "gzip"}), "")
	liveNginxOK(t)
}

func TestRealNginxCustomSitePorts(t *testing.T) {
	s := realNginxServer(t)
	const host = "ports.example.com"
	const challenge = "/.well-known/acme-challenge/meow-test"
	certDir := filepath.Join(s.cfg.CertDir, host)
	docRoot := "/var/www/" + host
	challengePath := filepath.Join("/var/lib/meow-lemp/acme", challenge)
	for _, dir := range []string{certDir, docRoot, filepath.Dir(challengePath)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	chain, key := certtest.Pair(host)
	for path, content := range map[string]string{
		filepath.Join(certDir, "fullchain.pem"): chain,
		filepath.Join(certDir, "privkey.pem"):   key,
		filepath.Join(docRoot, "index.html"):    "custom TLS listener",
		challengePath:                           "ACME token",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(path) })
	}

	args := rpc.VhostArgs{Domain: host, HTTPPort: 18080, HTTPSPort: 18443, SSL: true}
	if err := s.serving().checkSiteListeners(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	conf, err := site.Serving{
		Entry: isolation.Entry{Domain: host}, Paths: isolation.Paths{NginxLogs: "/var/log/nginx"}, Type: "static",
		Names: host, HTTPPort: args.HTTPPort, HTTPSPort: args.HTTPSPort, CertDir: certDir, DocRoot: docRoot,
	}.Vhost()
	if err != nil {
		t.Fatal(err)
	}
	// The production log format is defined by the installer, outside this template.
	conf = strings.ReplaceAll(conf, "access_log /var/log/nginx/access.log meow_json buffer=32k flush=5s;", "access_log off;")
	name := host + ".conf"
	if err := (helperTxn{s: s}).transactAfterReload(t.Context(), []txn.Step{s.put(s.cfg.NginxDir, name, conf, 0o644, -1)}, s.serving().verifySitePorts(args), "nginx"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(filepath.Join(s.cfg.NginxDir, name)); err != nil {
			t.Error(err)
		}
	})
	certPool := x509.NewCertPool()
	certPool.AppendCertsFromPEM([]byte(chain))
	client := &http.Client{
		Transport: &http.Transport{ForceAttemptHTTP2: true, DisableKeepAlives: true, TLSClientConfig: &tls.Config{
			ServerName: host, RootCAs: certPool, MinVersion: tls.VersionTLS12,
		}},
		Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	check := func(url string, expectedStatus, expectedProtocol int, location, body string) {
		t.Helper()
		var last string
		for i := 0; i < 30; i++ {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = host
			res, err := client.Do(req)
			if err != nil {
				last = err.Error()
			} else {
				raw, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err == nil && res.StatusCode == expectedStatus && res.ProtoMajor == expectedProtocol &&
					res.Header.Get("Location") == location && strings.Contains(string(raw), body) {
					return
				}
				last = res.Proto + " " + res.Status + " " + res.Header.Get("Location") + " " + string(raw)
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Errorf("%s returned %s", url, last)
	}
	check("http://127.0.0.1"+challenge, 200, 1, "", "ACME token")
	check("http://127.0.0.1/", 404, 1, "", "")
	check("http://127.0.0.1:18080/?q=1", 301, 1, "https://"+host+":18443/?q=1", "")
	check("https://127.0.0.1:18443/", 200, 2, "", "custom TLS listener")

	// Another site can share the HTTP listener but cannot use it for TLS.
	if err := s.serving().checkSiteListeners(t.Context(), rpc.VhostArgs{Domain: "other.example.com", HTTPPort: 18080}); err != nil {
		t.Errorf("same protocol should share the port: %v", err)
	}
	if err := s.serving().checkSiteListeners(t.Context(), rpc.VhostArgs{Domain: "other.example.com", HTTPSPort: 18080, SSL: true}); err == nil {
		t.Error("mixed protocols on the same port were accepted")
	}
}
